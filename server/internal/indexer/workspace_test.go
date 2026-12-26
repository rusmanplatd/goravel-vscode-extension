package indexer

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFindWorkspace_GoWorkAndReplace(t *testing.T) {
	root := t.TempDir()
	mustWrite := func(rel, content string) {
		t.Helper()
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	mustWrite("go.work", "go 1.24\n\nuse (\n\t./svc-a\n\t./common\n)\n")
	mustWrite("svc-a/go.mod", "module example.com/svc-a\n\ngo 1.24\n\nreplace example.com/extra => ../extra-lib\n")
	mustWrite("common/go.mod", "module example.com/common\n\ngo 1.24\n")
	mustWrite("common/packages/kernel/schema.go", "package kernel\n")
	mustWrite("extra-lib/pkg/schema.go", "package pkg\n")

	// Root should be detected as a go.work root
	dirs, ok := IsGoWorkRoot(root)
	if !ok {
		t.Fatal("expected IsGoWorkRoot(root) == true")
	}
	if len(dirs) != 2 {
		t.Fatalf("expected 2 workspace module dirs, got %d (%v)", len(dirs), dirs)
	}

	// Resolving from inside svc-a should discover common via go.work and extra-lib via replace
	ws := FindWorkspace(filepath.Join(root, "svc-a"))
	if ws.WorkRoot != root {
		t.Fatalf("expected WorkRoot=%q, got %q", root, ws.WorkRoot)
	}
	gotKernel, ok := ws.ResolveImport("example.com/common/packages/kernel")
	if !ok || gotKernel != filepath.Join(root, "common", "packages", "kernel") {
		t.Errorf("ResolveImport(common/packages/kernel) = (%q, %v)", gotKernel, ok)
	}
	gotExtra, ok := ws.ResolveImport("example.com/extra/pkg")
	if !ok || gotExtra != filepath.Join(root, "extra-lib", "pkg") {
		t.Errorf("ResolveImport(extra/pkg) = (%q, %v)", gotExtra, ok)
	}
	if _, ok := ws.ResolveImport("github.com/nonexistent/pkg"); ok {
		t.Error("expected unknown external import to return ok=false")
	}
}

func TestFindWorkspace_StandaloneModule(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "app", "models"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/solo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := IsGoWorkRoot(root); ok {
		t.Error("standalone module without go.work must not be treated as go.work root")
	}
	ws := FindWorkspace(root)
	got, ok := ws.ResolveImport("example.com/solo/app/models")
	if !ok || got != filepath.Join(root, "app", "models") {
		t.Errorf("ResolveImport(solo/app/models) = (%q, %v)", got, ok)
	}
}

func TestIndexMigrations_FollowsLocalWorkspaceImportsAndIsolatesSiblings(t *testing.T) {
	root := t.TempDir()
	mustWrite := func(rel, content string) {
		t.Helper()
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	mustWrite("go.work", "go 1.24\n\nuse (\n\t./bank-a\n\t./wallet-b\n\t./common\n)\n")
	mustWrite("common/go.mod", "module example.com/common\n")
	mustWrite("common/packages/banking-kernel/schema.go", `package bankingkernel

func CommercialBankSchemaUpSQL() string {
	return `+"`"+`
CREATE TABLE IF NOT EXISTS accounts (
	id UUID PRIMARY KEY,
	account_number TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS journal_entries (
	id UUID PRIMARY KEY,
	bank_ref TEXT NOT NULL
);
`+"`"+`
}

func CommercialBankSchemaDownSQL() string {
	return `+"`"+`
ALTER TABLE accounts DROP COLUMN IF EXISTS account_number;
DROP TABLE IF EXISTS accounts;
`+"`"+`
}
`)
	mustWrite("common/packages/ewallet-kernel/schema.go", `package ewalletkernel

func EWalletSchemaUpSQL() string {
	return `+"`"+`
CREATE TABLE IF NOT EXISTS wallet_accounts (
	id UUID PRIMARY KEY,
	phone TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS journal_entries (
	id UUID PRIMARY KEY,
	wallet_ref TEXT NOT NULL
);
`+"`"+`
}
`)
	mustWrite("common/packages/interbank/schema.go", `package interbank

import _ "example.com/common/packages/banking-kernel"

func InterbankSchemaUpSQL() string {
	return `+"`"+`
CREATE TABLE IF NOT EXISTS interbank_payments (
	id UUID PRIMARY KEY,
	amount_minor BIGINT NOT NULL
);
`+"`"+`
}
`)

	mustWrite("bank-a/go.mod", "module example.com/bank-a\n")
	mustWrite("bank-a/database/migrations/20260101_init.go", `package migrations

import bankingkernel "example.com/common/packages/banking-kernel"

func (m *M1) Up() error {
	return facades.Schema().Sql(bankingkernel.CommercialBankSchemaUpSQL())
}
`)

	mustWrite("wallet-b/go.mod", "module example.com/wallet-b\n")
	mustWrite("wallet-b/database/migrations/20260101_init.go", `package migrations

import ewalletkernel "example.com/common/packages/ewallet-kernel"

func (m *M1) Up() error {
	return facades.Schema().Sql(ewalletkernel.EWalletSchemaUpSQL())
}
`)

	// bank-a sees accounts + bank_ref, NOT wallet_accounts or wallet_ref; DownSQL did not drop account_number
	bankCat := Build(filepath.Join(root, "bank-a"))
	if bankCat.Table("accounts") == nil || bankCat.Table("accounts").Column("account_number") == nil {
		t.Fatalf("bank-a expected accounts.account_number, got tables %v", bankCat.TableNames())
	}
	if bankCat.Table("wallet_accounts") != nil {
		t.Errorf("bank-a must not include ewallet-kernel table wallet_accounts")
	}
	if je := bankCat.Table("journal_entries"); je == nil || je.Column("bank_ref") == nil || je.Column("wallet_ref") != nil {
		t.Errorf("bank-a journal_entries should have bank_ref only")
	}

	// Library per-package catalog isolation
	ws := FindWorkspace(filepath.Join(root, "common"))
	interbankCat := ws.BuildForPackage(filepath.Join(root, "common", "packages", "interbank"), nil)
	if interbankCat.Table("interbank_payments") == nil || interbankCat.Table("accounts") == nil {
		t.Errorf("interbank package should see both interbank_payments and imported accounts, got %v", interbankCat.TableNames())
	}
	if interbankCat.Table("wallet_accounts") != nil {
		t.Errorf("interbank package must not see wallet_accounts")
	}
	ewalletCat := ws.BuildForPackage(filepath.Join(root, "common", "packages", "ewallet-kernel"), nil)
	if je := ewalletCat.Table("journal_entries"); je == nil || je.Column("wallet_ref") == nil || je.Column("bank_ref") != nil {
		t.Errorf("ewallet-kernel journal_entries should have wallet_ref only")
	}
}

func TestBuildForPackage_ResolvesConsumerModuleMigrations(t *testing.T) {
	root := t.TempDir()
	mustWrite := func(rel, content string) {
		t.Helper()
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	mustWrite("go.work", "go 1.24\n\nuse (\n\t./central-bank\n\t./ewallet\n\t./common\n)\n")
	mustWrite("common/go.mod", "module example.com/common\n")
	mustWrite("common/packages/cbk/schema_ext.go", `package cbk
func ExtUpSQL() string {
	return `+"`"+`
CREATE TABLE macro_evals (
	id UUID PRIMARY KEY
);
`+"`"+`
}
`)
	mustWrite("central-bank/go.mod", "module example.com/central-bank\n")
	mustWrite("central-bank/database/migrations/20260101_base.go", `package migrations
func Up() error {
	return facades.Schema().Sql(`+"`"+`
CREATE TABLE participant_banks (
	id UUID PRIMARY KEY,
	code TEXT NOT NULL
);
`+"`"+`)
}
`)
	mustWrite("central-bank/database/migrations/20260102_ext.go", `package migrations
import "example.com/common/packages/cbk"
func Up() error {
	return facades.Schema().Sql(cbk.ExtUpSQL())
}
`)
	mustWrite("ewallet/go.mod", "module example.com/ewallet\n")
	mustWrite("ewallet/database/migrations/20260101_wallet.go", `package migrations
func Up() error {
	return facades.Schema().Sql(`+"`"+`
CREATE TABLE wallet_only (
	id UUID PRIMARY KEY
);
`+"`"+`)
}
`)

	ws := FindWorkspace(filepath.Join(root, "common"))
	cbkCat := ws.BuildForPackage(filepath.Join(root, "common", "packages", "cbk"), nil)
	if cbkCat.Table("macro_evals") == nil {
		t.Errorf("cbk should include its own macro_evals table")
	}
	if cbkCat.Table("participant_banks") == nil {
		t.Errorf("cbk should discover consumer central-bank table participant_banks, got %v", cbkCat.TableNames())
	}
	if cbkCat.Table("wallet_only") != nil {
		t.Errorf("cbk must not include unrelated ewallet table wallet_only")
	}
}

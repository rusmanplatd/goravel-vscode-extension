package rawsql

import (
	"strings"
	"testing"

	"github.com/rusmanplatd/goravel-lsp/internal/indexer"
)

const fixture = "../../testdata/project"

func analyze(t *testing.T, body string) []string {
	t.Helper()
	cat := indexer.Build(fixture)
	src := "package repositories\n\nimport \"github.com/rusmanplatd/basegoravel/app/facades\"\n\nfunc f() {\n" + body + "\n}\n"
	fi := Extract("/proj/app/repositories/a.go", []byte(src), cat)
	var out []string
	for _, d := range Analyze(fi, cat) {
		out = append(out, d.Message)
	}
	return out
}

func contains(msgs []string, sub string) bool {
	for _, m := range msgs {
		if strings.Contains(strings.ToLower(m), strings.ToLower(sub)) {
			return true
		}
	}
	return false
}

// ---------- positive ----------

func TestRawSQL_Positive_ValidSelectNoDiagnostics(t *testing.T) {
	cases := map[string]string{
		"simple select":  "q := `SELECT id, name FROM geo_app.ref_geo_cities WHERE deleted_at IS NULL`\n_ = q",
		"aliased select": "q := `SELECT ct.id, ct.name FROM geo_app.ref_geo_cities ct WHERE ct.code = 'X'`\n_ = q",
		"join":           "q := `SELECT ct.name, p.name FROM geo_app.ref_geo_cities ct JOIN geo_app.ref_geo_provinces p ON ct.province_id = p.id`\n_ = q",
		"non sql string": `msg := "hello world"` + "\n_ = msg",
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			if msgs := analyze(t, body); len(msgs) != 0 {
				t.Errorf("expected none, got %v", msgs)
			}
		})
	}
}

func TestRawSQL_Positive_ExtractFindsSQLDocs(t *testing.T) {
	cat := indexer.Build(fixture)
	src := "package x\n\nfunc f() {\n\tq := `SELECT id FROM geo_app.ref_geo_cities`\n\t_ = q\n}\n"
	fi := Extract("/x/a.go", []byte(src), cat)
	if len(fi.Docs) == 0 {
		t.Fatal("expected at least one SQL doc")
	}
}

func TestRawSQL_Positive_ParseSelectList(t *testing.T) {
	cols, star := ParseSelectList("SELECT id, name AS n, ct.code FROM t")
	if star || len(cols) != 3 {
		t.Fatalf("want 3 cols no star, got %d star=%v", len(cols), star)
	}
	_, star = ParseSelectList("SELECT * FROM t")
	if !star {
		t.Error("expected star for '*'")
	}
}

func TestRawSQL_Positive_Pascal(t *testing.T) {
	if got := Pascal("province_id"); got != "ProvinceId" && got != "ProvinceID" {
		t.Errorf("unexpected Pascal result %q", got)
	}
}

// ---------- negative ----------

func TestRawSQL_Negative_UnknownColumn(t *testing.T) {
	msgs := analyze(t, "q := `SELECT id, ghost FROM geo_app.ref_geo_cities`\n_ = q")
	if !contains(msgs, "ghost") {
		t.Errorf("expected unknown column diagnostic, got %v", msgs)
	}
}

func TestRawSQL_Negative_UnknownColumnInWhere(t *testing.T) {
	msgs := analyze(t, "q := `SELECT id FROM geo_app.ref_geo_cities WHERE nope = 1`\n_ = q")
	if !contains(msgs, "nope") {
		t.Errorf("expected unknown column diagnostic, got %v", msgs)
	}
}

func TestRawSQL_Negative_UnknownTable(t *testing.T) {
	msgs := analyze(t, "q := `SELECT id FROM geo_app.no_such_table`\n_ = q")
	if !contains(msgs, "no_such_table") {
		t.Errorf("expected unknown table diagnostic, got %v", msgs)
	}
}

func TestRawSQL_Negative_PlaceholderArgMismatch(t *testing.T) {
	msgs := analyze(t, "facades.DB().Statement(`DELETE FROM geo_app.ref_geo_cities WHERE name = $1 AND code = $2`, \"a\")")
	if !contains(msgs, "2 placeholder(s) but 1 argument(s)") {
		t.Errorf("expected placeholder mismatch diagnostic, got %v", msgs)
	}
}

func TestRawSQL_Positive_PlaceholderArgMatch(t *testing.T) {
	msgs := analyze(t, "facades.DB().Statement(`DELETE FROM geo_app.ref_geo_cities WHERE name = $1 AND code = $2`, \"a\", \"b\")")
	if contains(msgs, "placeholder") {
		t.Errorf("unexpected placeholder diagnostic: %v", msgs)
	}
}

func TestRawSQL_Negative_NonSQLStringsIgnored(t *testing.T) {
	msgs := analyze(t, `s := "select a thing from the menu"`+"\n_ = s")
	if len(msgs) != 0 {
		t.Errorf("prose must not be treated as SQL, got %v", msgs)
	}
}

func TestRawSQL_Negative_BrokenGoDoesNotPanic(t *testing.T) {
	cat := indexer.Build(fixture)
	for _, src := range []string{"", "package", "package x\nfunc f() { q := `SELECT"} {
		fi := Extract("/x/a.go", []byte(src), cat)
		if fi != nil {
			_ = Analyze(fi, cat)
		}
	}
}

func TestRawSQL_Negative_ParseSelectListEmpty(t *testing.T) {
	cols, star := ParseSelectList("")
	if star || len(cols) != 0 {
		t.Errorf("empty select list should be empty, got %d star=%v", len(cols), star)
	}
}

func makePGCatalog() *indexer.Catalog {
	cat := indexer.NewCatalog()
	cat.Tables["pg_merchants"] = &indexer.Table{
		Name: "pg_merchants",
		Columns: []*indexer.Column{
			{Name: "id", SQLType: "UUID"},
			{Name: "status", SQLType: "TEXT"},
			{Name: "payout_schedule", SQLType: "TEXT"},
		},
	}
	cat.Tables["pg_payment_links"] = &indexer.Table{
		Name: "pg_payment_links",
		Columns: []*indexer.Column{
			{Name: "id", SQLType: "UUID"},
			{Name: "active", SQLType: "BOOLEAN"},
		},
	}
	return cat
}

func TestRawSQL_CatalogFirstPGPrefixTable(t *testing.T) {
	cat := makePGCatalog()
	// Unqualified bad column on cataloged pg_merchants MUST be caught
	src := "package p\nfunc f() {\n\t_ = `SELECT id, nonexistent_col FROM pg_merchants WHERE status = 'active'`\n}\n"
	fi := Extract("a.go", []byte(src), cat)
	ds := Analyze(fi, cat)
	found := false
	for _, d := range ds {
		if strings.Contains(d.Message, "nonexistent_col") {
			found = true
		}
	}
	if !found {
		t.Errorf("expected error for nonexistent_col on pg_merchants, got %+v", ds)
	}

	// Genuine Postgres system catalog pg_stat_activity (not in catalog) must NOT error
	sysSrc := "package p\nfunc f() {\n\t_ = `SELECT pid FROM pg_stat_activity WHERE state = 'active'`\n}\n"
	fi2 := Extract("b.go", []byte(sysSrc), cat)
	if ds2 := Analyze(fi2, cat); len(ds2) != 0 {
		t.Errorf("expected no errors for pg_stat_activity, got %+v", ds2)
	}
}

func TestRawSQL_ForUpdateOfAlias(t *testing.T) {
	cat := makePGCatalog()
	src := "package p\nfunc f() {\n\t_ = `SELECT m.id FROM pg_merchants m WHERE m.id = $1 FOR UPDATE OF m`\n}\n"
	fi := Extract("a.go", []byte(src), cat)
	if ds := Analyze(fi, cat); len(ds) != 0 {
		t.Errorf("FOR UPDATE OF alias should not produce diagnostics, got %+v", ds)
	}
}

func TestRawSQL_FragmentDoesNotInheritUnrelatedSiblingTableForUnqualifiedCols(t *testing.T) {
	cat := makePGCatalog()
	src := `package p
func f() {
	_ = loadCheckoutSession("WHERE idempotency_key = $1", "k1")
	_ = "SELECT EXISTS(SELECT 1 FROM pg_payment_links WHERE id = $1)"
}
`
	fi := Extract("a.go", []byte(src), cat)
	if ds := Analyze(fi, cat); len(ds) != 0 {
		t.Errorf("fragment passed to helper should not inherit pg_payment_links, got %+v", ds)
	}
}

func TestRawSQL_DMLColumnValidation(t *testing.T) {
	cat := makePGCatalog()

	t.Run("INSERT unknown column", func(t *testing.T) {
		src := "package p\nfunc f() {\n\t_ = `INSERT INTO pg_merchants (id, bad_col) VALUES ($1, $2)`\n}\n"
		ds := Analyze(Extract("a.go", []byte(src), cat), cat)
		if len(ds) != 1 || ds[0].Severity != 1 || !strings.Contains(ds[0].Message, "bad_col") {
			t.Errorf("expected sev 1 error for bad_col, got %+v", ds)
		}
	})

	t.Run("INSERT column vs VALUES count mismatch", func(t *testing.T) {
		src := "package p\nfunc f() {\n\t_ = `INSERT INTO pg_merchants (id, status, payout_schedule) VALUES ($1, $2)`\n}\n"
		ds := Analyze(Extract("a.go", []byte(src), cat), cat)
		if len(ds) != 1 || ds[0].Severity != 1 || !strings.Contains(ds[0].Message, "3 column(s) but VALUES tuple has 2 value(s)") {
			t.Errorf("expected sev 1 arity mismatch error, got %+v", ds)
		}
	})

	t.Run("UPDATE SET and RETURNING unknown columns", func(t *testing.T) {
		src := "package p\nfunc f() {\n\t_ = `UPDATE pg_merchants SET bad_set = $1 WHERE id = $2 RETURNING also_bad`\n}\n"
		ds := Analyze(Extract("a.go", []byte(src), cat), cat)
		var msgs []string
		for _, d := range ds {
			if d.Severity != 1 {
				t.Errorf("expected sev 1, got %+v", d)
			}
			msgs = append(msgs, d.Message)
		}
		if !contains(msgs, "bad_set") || !contains(msgs, "also_bad") {
			t.Errorf("expected errors for bad_set and also_bad, got %v", msgs)
		}
	})

	t.Run("Valid INSERT ON CONFLICT DO UPDATE SET with EXCLUDED", func(t *testing.T) {
		src := "package p\nfunc f() {\n\t_ = `INSERT INTO pg_merchants (id, status) VALUES ($1, $2) ON CONFLICT (id) DO UPDATE SET status = EXCLUDED.status RETURNING id`\n}\n"
		if ds := Analyze(Extract("a.go", []byte(src), cat), cat); len(ds) != 0 {
			t.Errorf("valid upsert should produce no diagnostics, got %+v", ds)
		}
	})
}

func TestRawSQL_BroadReceiversAndPlaceholders(t *testing.T) {
	cat := makePGCatalog()

	t.Run("tx.ExecContext placeholder mismatch is sev 1", func(t *testing.T) {
		src := `package p
func f(ctx any, tx any) {
	_, _ = tx.ExecContext(ctx, "UPDATE pg_merchants SET status = $1 WHERE id = $2", "active")
}
`
		ds := Analyze(Extract("a.go", []byte(src), cat), cat)
		if len(ds) != 1 || ds[0].Severity != 1 || !strings.Contains(ds[0].Message, "2 placeholder(s) but 1 argument(s)") {
			t.Errorf("expected sev 1 placeholder mismatch, got %+v", ds)
		}
	})

	t.Run("s.db.WithContext(ctx).Select matching placeholders", func(t *testing.T) {
		src := `package p
func f(ctx any, s any) {
	var ids []string
	_ = s.db.WithContext(ctx).Select(&ids, "SELECT id FROM pg_merchants WHERE status = $1 AND payout_schedule = $2", "active", "t1")
}
`
		if ds := Analyze(Extract("a.go", []byte(src), cat), cat); len(ds) != 0 {
			t.Errorf("expected 0 diagnostics for matching Select args, got %+v", ds)
		}
	})

	t.Run("opaque spread args skipped", func(t *testing.T) {
		src := `package p
func f(ctx any, tx any, args []any) {
	_, _ = tx.ExecContext(ctx, "UPDATE pg_merchants SET status = $1 WHERE id = $2", args...)
}
`
		if ds := Analyze(Extract("a.go", []byte(src), cat), cat); len(ds) != 0 {
			t.Errorf("expected 0 diagnostics for opaque spread args, got %+v", ds)
		}
	})
}

func TestRawSQL_InlineScanStructValidation(t *testing.T) {
	cat := makePGCatalog()

	t.Run("inline struct missing field emits sev 2 warning", func(t *testing.T) {
		src := `package p
func f(tx any, id string) {
	var row struct {
		ID string ` + "`db:\"id\"`" + `
	}
	_ = tx.Select(&row, "SELECT id, status FROM pg_merchants WHERE id = $1", id)
}
`
		ds := Analyze(Extract("a.go", []byte(src), cat), cat)
		if len(ds) != 1 || ds[0].Severity != 2 || !strings.Contains(ds[0].Message, "status") {
			t.Errorf("expected sev 2 warning for missing status field, got %+v", ds)
		}
	})

	t.Run("inline struct matching all selected columns is clean", func(t *testing.T) {
		src := `package p
func f(tx any, id string) {
	var rows []struct {
		ID     string ` + "`db:\"id\"`" + `
		Status string ` + "`db:\"status\"`" + `
	}
	_ = tx.Select(&rows, "SELECT id, status FROM pg_merchants WHERE id = $1", id)
}
`
		if ds := Analyze(Extract("a.go", []byte(src), cat), cat); len(ds) != 0 {
			t.Errorf("expected 0 diagnostics when inline struct matches, got %+v", ds)
		}
	})

	t.Run("inline struct embedding model struct expands fields", func(t *testing.T) {
		cat.Structs["MerchantBase"] = &indexer.StructInfo{
			Name: "MerchantBase",
			Fields: []indexer.StructField{
				{Col: "id", GoName: "ID", GoType: "string"},
				{Col: "status", GoName: "Status", GoType: "string"},
			},
		}
		src := `package p
func f(tx any, id string) {
	var row struct {
		models.MerchantBase
		PayoutSchedule string ` + "`db:\"payout_schedule\"`" + `
	}
	_ = tx.Select(&row, "SELECT id, status, payout_schedule FROM pg_merchants WHERE id = $1", id)
}
`
		if ds := Analyze(Extract("a.go", []byte(src), cat), cat); len(ds) != 0 {
			t.Errorf("expected 0 diagnostics when embedded struct covers fields, got %+v", ds)
		}
	})
}

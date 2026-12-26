# sql-schema-discovery Specification

## Purpose

Defines how `goravel-lsp` discovers database tables, columns, and relations across single-module Goravel projects, multi-module Go workspaces (`go.work`), and shared Go library packages without leaking schemas between sibling services.

## Requirements

### Requirement: Multi-clause ALTER TABLE parsing
The schema indexer SHALL parse every comma-separated `ADD COLUMN`, `DROP COLUMN`, and `RENAME COLUMN` action within a single `ALTER TABLE` statement in migration SQL, including `IF NOT EXISTS` and `IF EXISTS` clauses.

#### Scenario: Multiple ADD COLUMN clauses in one ALTER TABLE
- **WHEN** a migration contains an `ALTER TABLE pg_merchants` statement with three comma-separated `ADD COLUMN IF NOT EXISTS` clauses
- **THEN** all three columns SHALL be added to the `pg_merchants` table in the catalog

#### Scenario: Mixed ADD, DROP, and RENAME clauses in one ALTER TABLE
- **WHEN** a migration contains an `ALTER TABLE` statement with comma-separated `ADD COLUMN`, `DROP COLUMN`, and `RENAME COLUMN` actions
- **THEN** the catalog SHALL apply each column addition, removal, and rename to the target table

#### Scenario: Down migration clauses are ignored
- **WHEN** a migration file defines a `Down() error` method containing `ALTER TABLE ... DROP COLUMN`
- **THEN** the indexer SHALL ignore `ALTER TABLE` actions inside `Down()` so columns added in `Up()` remain in the catalog

### Requirement: Cross-module migration import resolution
When indexing a Go module's migrations, the schema indexer SHALL resolve Go imports from `database/migrations*` that point to local modules declared in `go.work` or `go.mod` `replace` directives, and index `CREATE TABLE`, `ALTER TABLE`, and model definitions from those imported packages.

#### Scenario: Service migration delegates DDL to a shared workspace package
- **WHEN** `bank-bca/database/migrations/` imports `github.com/rusmanplatd/bank-simulator/common/packages/banking-kernel` (resolved via `go.work`) and calls `facades.Schema().Sql(bankingkernel.CommercialBankSchemaUpSQL())`
- **THEN** the catalog for `bank-bca` SHALL include all tables and columns defined in `banking-kernel`'s DDL and models

#### Scenario: Sibling service schemas remain isolated
- **WHEN** `bank-bca` imports `banking-kernel` and `dana` imports `ewallet-kernel` in the same `go.work` workspace
- **THEN** indexing `bank-bca` SHALL NOT include tables defined exclusively in `ewallet-kernel` or `dana`

### Requirement: Library module per-package schema discovery
When checking a Go module that has no `database/migrations*` directory, the schema indexer SHALL discover `CREATE TABLE`, `ALTER TABLE`, and model definitions per Go package (combining the package's own files and its transitive local workspace imports) so library modules can be validated without merging unrelated kernels.

#### Scenario: Package queries tables from itself and an imported kernel
- **WHEN** `backend-common-code/packages/interbank` defines `interbank_payments` and imports `backend-common-code/packages/banking-kernel` (which defines `accounts`)
- **THEN** SQL queries in `interbank` SHALL be validated against a catalog containing both `interbank_payments` and `accounts`

#### Scenario: Independent kernels do not collide
- **WHEN** `banking-kernel` and `ewallet-kernel` both define a `journal_entries` table with different columns inside the same library module
- **THEN** SQL queries in `banking-kernel` SHALL be validated against `banking-kernel`'s `journal_entries` definition rather than `ewallet-kernel`'s

### Requirement: Go workspace root multi-module scanning
When `goravel-lsp --check-sql` is invoked on a directory containing a `go.work` file and no root `database/migrations` or `app/models`, the CLI SHALL iterate each local workspace module listed in `go.work` and check each module with its own isolated schema catalog.

#### Scenario: Root scan of a multi-module workspace
- **WHEN** `goravel-lsp --check-sql` is run at the root of a `go.work` repository containing multiple service and library modules
- **THEN** the checker SHALL analyze each workspace module with its own isolated catalog, report diagnostics with file paths and line/column positions, and return exit code 1 if any module has issues (or 0 if all are clean)

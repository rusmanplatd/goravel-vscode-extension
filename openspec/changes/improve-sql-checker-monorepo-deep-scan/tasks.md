# Tasks

## 1. Multi-Clause ALTER TABLE & Schema Discovery

- [x] 1.1 Replace single-clause `ALTER TABLE` regexes in `server/internal/indexer/migrations.go` with a statement-level top-level-comma splitter supporting multiple `ADD COLUMN`, `DROP COLUMN`, and `RENAME COLUMN` clauses (including `IF [NOT] EXISTS` and nested `CHECK (...)` expressions), while skipping `Down()` functions; verify with unit tests in `server/internal/indexer/catalog_test.go` via `go test ./internal/indexer/...`
- [x] 1.2 Add `server/internal/indexer/workspace.go` to locate `go.work` and parse `use` directives plus `go.mod` `module`/`replace` paths into a `modulePath -> dir` map, with unit tests covering `go.work`, `replace`, and standalone modules; verify with `go test ./internal/indexer/...`
- [x] 1.3 Extend `indexMigrations` in `server/internal/indexer/migrations.go` (and `indexModels` in `models.go`) to follow Go imports from `database/migrations*` into local workspace packages (and their `models/` subdirectories and transitive local imports, skipping `*Down*` DDL functions) with a parsed-package cache; verify with unit tests simulating delegated migrations (`facades.Schema().Sql(pkg.SchemaUpSQL())`) via `go test ./internal/indexer/...`
- [x] 1.4 Add per-package catalog builder for library modules lacking `database/migrations*` (indexing each package's own DDL/models plus its transitive local imports) so distinct kernels do not collide; verify with unit tests in `server/internal/indexer/` via `go test ./internal/indexer/...`
- [x] 1.5 Update `CheckWithOptions` in `server/internal/lsp/check.go` to detect `go.work` root workspaces (with no root `database/migrations` or `app/models`) and iterate each workspace module with its own isolated catalog (using per-package catalogs for library modules), preserving `text` and `github-actions` output formats; verify with tests in `server/internal/lsp/check_test.go` via `go test ./internal/lsp/...`

## 2. SQL Analyzer Accuracy & Blind-Spot Fixes

- [x] 2.1 Update `CheckWithCatalog` and `buildLocalBodyScope` in `server/internal/rawsql/analyze.go` and `syntax.go` to check `cat.Table(tbl) != nil` before `isSystemTable(tbl)` so `pg_*` application tables in the catalog receive unqualified column checks while unknown `pg_catalog.*`/`pg_stat_*` tables remain skipped; verify with unit tests in `server/internal/rawsql/analyze_test.go` via `go test ./internal/rawsql/...`
- [x] 2.2 Add `of` (and PostgreSQL row-locking clause words) to `sqlNonColumnWords` in `server/internal/rawsql/syntax.go` so `FOR UPDATE OF <alias>` and `FOR SHARE OF <alias>` do not produce false column errors; verify with unit tests in `server/internal/rawsql/analyze_test.go` via `go test ./internal/rawsql/...`
- [x] 2.3 Tighten `BuildScope` in `server/internal/rawsql/analyze.go` so standalone clause fragments passed to helper calls do not inherit tables from unrelated standalone SQL statements in the same Go function; verify with unit tests in `server/internal/rawsql/analyze_test.go` via `go test ./internal/rawsql/...`

## 3. Deeper SQL Checking (DML, Receivers, Placeholders, Inline Structs)

- [x] 3.1 Add DML column validation in `server/internal/rawsql/syntax.go` for `INSERT INTO <table> (<cols>) VALUES (...)` (column existence + column-vs-value tuple arity), `UPDATE <table> SET <col> = ...`, `ON CONFLICT (<cols>) DO UPDATE SET <col> = ...` (supporting `EXCLUDED.<col>`), and `RETURNING <cols>` at severity 1 (error); verify with unit tests in `server/internal/rawsql/analyze_test.go` via `go test ./internal/rawsql/...`
- [x] 3.2 Broaden `QueryCall` detection in `server/internal/rawsql/query.go` to recognize Goravel `contracts/database/db` (`DB`/`Tx` and `.WithContext(...)`) and standard `database/sql` (`Query`, `QueryContext`, `QueryRow`, `QueryRowContext`, `Exec`, `ExecContext`), upgrading non-opaque placeholder-to-argument count mismatches to severity 1 (error) in `diagnostics.go`; verify with unit tests in `server/internal/rawsql/analyze_test.go` via `go test ./internal/rawsql/...`
- [x] 3.3 Support inline anonymous scan structs (`var row struct { ... \`db:"..."\` }`, `[]struct { ... }`) and package-local named structs in `server/internal/rawsql/query.go` and `diagnostics.go` for `Select(&dest, ...)` and `.Raw(...).Scan(&dest)` (severity 2 warning for missing field, severity 3 info for nullable-to-scalar); verify with unit tests in `server/internal/rawsql/analyze_test.go` via `go test ./internal/rawsql/...`

## 4. Integration Verification & Binary Rebuild

- [x] 4.1 Run the full Go test suite (`cd server && go test ./...`), rebuild `bin/goravel-lsp`, and run `./bin/goravel-lsp --check-sql /var/www/html/rpd/bank-simulator` (both at root and per module) to verify all previous false positives are eliminated, `backend-common-code` and `payment-gateway` `pg_*` tables are actively checked, and any remaining reported issues are genuine SQL bugs

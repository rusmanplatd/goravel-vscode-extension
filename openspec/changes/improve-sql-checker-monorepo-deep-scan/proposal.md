# Proposal

## Why

Running `goravel-lsp --check-sql` against multi-module Go workspaces like `bank-simulator` currently misses the majority of SQL and produces dozens of false positives: root-level scans find 0 tables, shared library modules (`backend-common-code`, 2,674 SQL docs) have 0 indexed tables, service modules that delegate migrations to shared packages report false unknown tables, multi-clause `ALTER TABLE` statements drop added columns, `pg_*` application tables silently bypass unqualified column checks, and deeper query checks (placeholder counts, scan-struct validation) only run on `facades.DB()`/`facades.Orm().Query()` calls rather than `contracts/database/db` or `database/sql`.

## What Changes

- **Monorepo & cross-module schema discovery**:
  - Parse multi-clause `ALTER TABLE` statements (comma-separated `ADD COLUMN`, `DROP COLUMN`, `RENAME COLUMN`) in migrations.
  - Resolve local `go.work` / `go.mod` (`replace`) imports from `database/migrations*` into shared Go packages (e.g. `backend-common-code/packages/*/schema*.go` and `models/`) to build each module's schema catalog.
  - Index DDL (`CREATE TABLE` / `ALTER TABLE`) and model structs per package (including transitive local imports) when scanning library modules that lack `database/migrations/`, preventing cross-kernel schema leakage.
  - Support running `--check-sql` at a `go.work` workspace root by iterating each workspace module with its own isolated catalog.
- **SQL accuracy & blind-spot fixes**:
  - Check the indexed catalog before treating `pg_*` table names as PostgreSQL system catalogs so application tables prefixed with `pg_` (e.g. `pg_merchants`) still receive unqualified column validation.
  - Add missing PostgreSQL clause keywords (such as `OF` in `FOR UPDATE OF <alias>`) to the non-column identifier table.
  - Tighten `BuildScope` fragment inheritance so standalone SQL fragments passed to helper functions do not borrow tables from unrelated SQL statements in the same Go function.
- **Deeper SQL checking**:
  - Broaden `QueryCall` detection beyond `facades.DB()` / `facades.Orm().Query()` to cover Goravel `contracts/database/db` (`DB`/`Tx` methods including `.WithContext(ctx)`) and `database/sql` (`Query`, `QueryContext`, `QueryRow`, `QueryRowContext`, `Exec`, `ExecContext`).
  - Validate `$1..$N` / `?` placeholder counts against Go arguments (severity 1 / error when non-opaque).
  - Validate `SELECT` output columns against inline/local scan structs with `db:` tags (severity 2 / warning for missing fields, severity 3 / info for nullable-to-scalar).
  - Validate column existence in DML clauses currently skipped: `INSERT INTO t (cols) VALUES (...)` (including column-vs-values count), `UPDATE t SET col = ...`, `ON CONFLICT (cols) DO UPDATE SET col = ...`, and `RETURNING cols` (severity 1 / error).

## Capabilities

### New Capabilities
- `sql-schema-discovery`: Multi-clause migration DDL parsing, cross-module `go.work` / local-import schema resolution, per-package library DDL indexing, and isolated multi-module workspace scanning.
- `sql-static-analysis`: Accurate SQL table/column/keyword validation, safe fragment scoping, DML clause validation (`INSERT`, `UPDATE`, `ON CONFLICT`, `RETURNING`), placeholder-to-argument checking across Goravel DB and `database/sql` receivers, and inline/local scan-struct field validation.

### Modified Capabilities
<!-- No existing capabilities in openspec/specs/ -->

## Impact

- `server/internal/indexer/` (`migrations.go`, `models.go`, `schema.go`, new workspace/import resolver)
- `server/internal/rawsql/` (`analyze.go`, `syntax.go`, `query.go`, `diagnostics.go`, `extract.go`)
- `server/internal/lsp/` (`check.go` for `go.work` root multi-module iteration)
- Unit and integration tests in `server/internal/indexer/`, `server/internal/rawsql/`, and `server/internal/lsp/`

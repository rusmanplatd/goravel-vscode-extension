# Design

## Context

See `proposal.md` for motivation and observed gaps when running `goravel-lsp --check-sql` on `bank-simulator`.

Currently:
- `server/internal/indexer/` discovers tables only from `<root>/app/models` (`models.go`) and `<root>/database/migrations*` (`migrations.go`).
- `migrations.go` uses a single-action regex (`alterAddRe`) for `ALTER TABLE`, missing comma-separated `ADD COLUMN` / `DROP COLUMN` / `RENAME COLUMN` clauses.
- `server/internal/rawsql/analyze.go` checks `isSystemTable` before `cat.Table(tbl)`, skips DML clauses (`INSERT`, `UPDATE SET`, `ON CONFLICT`, `RETURNING`) in `checkQueryBodyUnqualified`, and inherits tables across unrelated statements in the same function for clause fragments.
- `server/internal/rawsql/query.go` restricts `QueryCall` detection to `facades.DB()` and `facades.Orm().Query()` receivers and resolves `DestStruct` only via `cat.Struct(...)`.
- `server/internal/lsp/check.go` builds a single `indexer.Catalog` for `opts.Root`.

## Goals / Non-Goals

**Goals:**
- Resolve local Go workspace (`go.work`) and `go.mod` `replace` targets using pure filesystem/AST parsing (no shelling out to `go list` so CLI checks stay fast and offline-safe).
- Keep strict per-module and per-package catalog isolation so sibling services and distinct kernels never pollute each other's schemas.
- Preserve existing `goravel-lsp` CLI flags, output formats (`text` and `github-actions`), exit codes, and LSP editor behavior.

**Non-Goals:**
- Full SQL AST parser replacement or cross-database dialect emulation beyond PostgreSQL/MySQL/SQLite patterns already supported.
- Fetching remote Go modules from the Go module proxy or `$GOMODCACHE` (only local workspace / `replace` paths on disk are resolved).
- Executing Go code or evaluating arbitrary runtime DDL string builders beyond static string literals/concatenation in imported packages.

## Decisions

### 1. Local Go Workspace & Import Graph Resolution
- **Choice**: Add a lightweight `workspace.go` in `server/internal/indexer/` that walks up from `root` to find `go.work` (parsing `use (...)` directives) and reads each module's `go.mod` (`module` path and local `replace` directives). Build a `modulePath -> dirOnDisk` map.
- **Migration import following**: While indexing `<root>/database/migrations*`, parse Go `import` specs in each migration file. For any import path matching a local module in the map, walk that target package directory (non-recursively, plus any `models/` subdirectory if present, and follow transitive local imports up to a small depth limit with cycle detection) and run `parseMigration` + model struct indexing on its `.go` files.
- **Alternative considered**: Running `go list -json ./...`. Rejected because it is slow on 22-module workspaces, requires a working Go toolchain/env in CI, and fails if dependencies are partially downloaded.

### 2. Per-Package Catalogs for Library Modules (`backend-common-code`)
- **Choice**: When a module has no `database/migrations*` directory (detected during `CheckWithOptions`), build a per-package catalog cache keyed by Go package directory: each package's catalog indexes its own `.go` files (DDL + structs/models) plus its transitive local workspace imports. If a package has 0 tables after that, fall back to a module-wide catalog only if needed (or keep empty so non-DB packages aren't mischecked).
- **Rationale**: In `backend-common-code`, `banking-kernel`, `centralbank-kernel`, and `ewallet-kernel` each define `journal_entries` and `ledger_balances` with different columns. Per-package scoping keeps each kernel isolated while allowing `interbank` (which imports `banking-kernel`) to see both.

### 3. Root-Level `go.work` Multi-Module Scanning in `check.go`
- **Choice**: In `CheckWithOptions`, if `root` contains `go.work` and has neither `database/migrations` nor `app/models` directly at `root`, parse `go.work` `use` directories and run the existing check pipeline per workspace module with its own isolated catalog, aggregating totals and returning exit code 1 if any module has issues.
- **Alternative considered**: Merging all modules into one catalog at the root. Rejected because sibling services define tables with identical names and divergent columns.

### 4. Multi-Clause `ALTER TABLE` Parsing
- **Choice**: Replace the single-clause `alterAddRe`/`alterDropRe`/`alterRenameRe` scan in `migrations.go` with a statement-level `ALTER TABLE [IF EXISTS] <table> <body up to ';'>` scanner that splits `<body>` at top-level commas (respecting parentheses and single quotes, e.g. `CHECK (status IN ('a', 'b'))`) and parses each `ADD [COLUMN]`, `DROP [COLUMN]`, and `RENAME [COLUMN]` clause independently.
- **Rationale**: Handles arbitrarily many comma-separated clauses and inline `CHECK (...)` / `DEFAULT` expressions without backtracking regex fragility.

### 5. Catalog-First System Table Check & Fragment Scoping
- **Choice**:
  - In `analyze.go`, evaluate `cat.Table(tbl) != nil` *before* `isSystemTable(tbl)`. Only classify `pg_*` as a PostgreSQL system catalog when it is absent from `cat.Tables`.
  - In `BuildScope`, only inherit aliases from sibling docs in the same function when the fragment is concatenated into or shares a variable with another SQL doc, or when the function has a single unambiguous query context; do not inherit from unrelated standalone top-level statements (`SELECT`/`INSERT`/`UPDATE`/`DELETE`) in the same function when the fragment is passed as an argument to a non-SQL helper function.
  - Add `of` (and PostgreSQL locking clause tokens like `key`, `no` when paired with `FOR ...`) to `sqlNonColumnWords` in `syntax.go`.

### 6. Broad SQL Receivers, Inline Scan Structs, and DML Validation
- **Choice**:
  - Expand `query.go` receiver recognition to match:
    - Existing: `facades.DB()...`, `facades.Orm().Query()...`
    - Goravel `contracts/database/db`: receivers named `tx`, `db`, `conn`, or selector ending in `.db` / `.tx` / `.WithContext(...)` / `.Connection(...)` calling `Select(dest, query, args...)`, `Insert(query, args...)`, `Update(query, args...)`, `Delete(query, args...)`, `Statement(query, args...)`, `Exec(query, args...)`.
    - Standard `database/sql`: `Query(query, args...)`, `QueryRow(query, args...)`, `Exec(query, args...)` (query at arg 0), and `QueryContext(ctx, query, args...)`, `QueryRowContext(ctx, query, args...)`, `ExecContext(ctx, query, args...)` (query at arg 1).
  - For `Select(&dest, ...)` and `.Raw(...).Scan(&dest)`, resolve `dest` not only from `cat.Struct(...)` but also from local `ast.StructType` declarations (anonymous `var row struct { ... }`, `var rows []struct { ... }`, or package-local named structs in the same file) by reading `db:` / `gorm:` / `json:` struct tags.
  - Upgrade placeholder-to-argument count mismatch severity from `2` to `1` (error) when `!q.ArgsOpaque` and the query is non-dynamic.
  - Extend `checkQueryBodyUnqualified` (or dedicated helpers in `syntax.go`) to parse and validate:
    - `INSERT INTO <table> (<col1>, <col2>, ...) VALUES (<v1>, <v2>, ...)` — validate each column exists on `<table>`, and when `VALUES (...)` has a single/multi-tuple literal list with no dynamic interpolation, verify tuple arity equals column list length.
    - `UPDATE <table> SET <col> = <expr>, ...` — validate each LHS column exists on `<table>` and RHS column identifiers exist in scope.
    - `ON CONFLICT (<cols>) DO UPDATE SET <col> = ...` — validate conflict target columns and `SET` LHS columns against the target table (recognizing `EXCLUDED.<col>`).
    - `RETURNING <cols>` — validate returned column identifiers against the target table.

## Risks / Trade-offs

- **[False positives on helper methods named `Select`/`Update`/`Delete` on non-DB types]** → Mitigation: Gate `QueryCall` detection on both receiver heuristics (identifier/selector matching DB/Tx/WithContext patterns OR query arg being a recognized SQL doc via `isStandaloneOrFragmentSQL`) so non-SQL calls like `slice.Delete(...)` or `router.Delete(...)` are never treated as SQL calls.
- **[Dynamic SQL string building causing false placeholder mismatches]** → Mitigation: Keep `ArgsOpaque` / `doc.Dynamic` guards; skip placeholder count checks whenever `fmt.Sprintf`, runtime string concatenation with unknown vars, or `args...` slice spreads are detected.
- **[DDL inside non-migration helper functions containing `Down` SQL]** → Mitigation: When scanning shared schema files (e.g. `schema*.go`), skip functions whose names contain `Down` (case-insensitive, e.g. `CommercialBankSchemaDownSQL`) so `DROP TABLE` / `DROP COLUMN` helpers never erase tables/columns.
- **[Performance on large `go.work` workspaces]** → Mitigation: Cache parsed package DDL/models by directory path across modules in a root workspace scan so shared packages like `banking-kernel` are parsed once instead of once per bank module.

# sql-static-analysis Specification

## Purpose

Defines accurate static SQL analysis in `goravel-lsp`, including catalog-first table lookup, PostgreSQL clause keywords, safe fragment scoping, DML column validation, placeholder-to-argument verification across Go SQL receivers, and inline scan-struct checking.

## Requirements

### Requirement: Catalog-first system table check
The SQL analyzer SHALL check whether a referenced table exists in the project's indexed catalog before classifying it as a PostgreSQL system catalog table, so application tables whose names begin with `pg_` receive full qualified and unqualified column validation.

#### Scenario: Application table prefixed with pg_ is validated
- **WHEN** a query selects an unqualified nonexistent column `missing_col` from `pg_merchants` and `pg_merchants` exists in the catalog
- **THEN** the analyzer SHALL report an error that `missing_col` does not exist on `pg_merchants`

#### Scenario: Genuine PostgreSQL system catalog table is still skipped
- **WHEN** a query references `pg_catalog.pg_class` or `pg_stat_activity` which is not in the catalog
- **THEN** the analyzer SHALL treat it as a system table and SHALL NOT report an unknown-table error

### Requirement: PostgreSQL locking and clause keywords
The SQL analyzer SHALL recognize PostgreSQL clause keywords (including `OF` in `FOR UPDATE OF <alias>` / `FOR SHARE OF <alias>` / `FOR NO KEY UPDATE OF <alias>` / `FOR KEY SHARE OF <alias>`) as non-column identifiers.

#### Scenario: FOR UPDATE OF table alias is accepted
- **WHEN** a query ends with `WHERE cb.chargeback_id = $1 FOR UPDATE OF cb`
- **THEN** the analyzer SHALL NOT flag `OF` or `cb` as a missing column

### Requirement: Safe SQL fragment scope inheritance
The SQL analyzer SHALL NOT inherit table scopes from unrelated standalone SQL statements in the same Go function when analyzing a SQL clause fragment passed to a helper call.

#### Scenario: WHERE fragment passed to helper function
- **WHEN** a Go function calls `s.loadCheckoutSession(ctx, "WHERE idempotency_key = $1", key)` and later executes `SELECT EXISTS(SELECT 1 FROM pg_payment_links WHERE id = $1)`
- **THEN** the analyzer SHALL NOT attach `pg_payment_links` to the `WHERE idempotency_key = $1` fragment or report `idempotency_key` as missing

### Requirement: DML clause column validation
The SQL analyzer SHALL validate column references in `INSERT INTO <table> (<cols>) VALUES (...)`, `UPDATE <table> SET <col> = ...`, `ON CONFLICT (<cols>) DO UPDATE SET <col> = ...`, and `RETURNING <cols>` against the target table in the catalog, reporting missing columns and `INSERT` column-vs-value count mismatches as severity 1 (error).

#### Scenario: Unknown column in INSERT column list
- **WHEN** a query runs `INSERT INTO accounts (id, nonexistent_col) VALUES ($1, $2)`
- **THEN** the analyzer SHALL report a severity 1 error that `nonexistent_col` does not exist on table `accounts`

#### Scenario: INSERT column count does not match VALUES count
- **WHEN** a query runs `INSERT INTO accounts (id, currency, status) VALUES ($1, $2)`
- **THEN** the analyzer SHALL report a severity 1 error indicating a column/value count mismatch

#### Scenario: Unknown column in UPDATE SET or RETURNING
- **WHEN** a query runs `UPDATE accounts SET bad_col = $1 WHERE id = $2 RETURNING also_bad`
- **THEN** the analyzer SHALL report severity 1 errors for both `bad_col` and `also_bad` on table `accounts`

#### Scenario: Valid ON CONFLICT DO UPDATE SET
- **WHEN** a query runs `INSERT INTO accounts (id, status) VALUES ($1, $2) ON CONFLICT (id) DO UPDATE SET status = EXCLUDED.status`
- **THEN** the analyzer SHALL validate `id` and `status` against `accounts` and report no errors

### Requirement: Broad SQL receiver recognition and placeholder-to-argument checking
The SQL analyzer SHALL recognize SQL query calls on Goravel `contracts/database/db` (`DB` / `Tx` methods including `.WithContext(...)`) and standard `database/sql` (`Query`, `QueryContext`, `QueryRow`, `QueryRowContext`, `Exec`, `ExecContext`) in addition to `facades.DB()` and `facades.Orm().Query()`, and SHALL report placeholder-to-argument count mismatches (for non-opaque arguments) as severity 1 (error).

#### Scenario: Placeholder count mismatch on tx.ExecContext
- **WHEN** code calls `tx.ExecContext(ctx, "UPDATE accounts SET status = $1 WHERE id = $2", status)` with only 1 query argument
- **THEN** the analyzer SHALL report a severity 1 error that the query has 2 placeholders but 1 argument was passed

#### Scenario: Placeholder count matches on s.db.WithContext(ctx).Select
- **WHEN** code calls `s.db.WithContext(ctx).Select(&rows, "SELECT id FROM accounts WHERE currency = $1 AND status = $2", cur, st)`
- **THEN** the analyzer SHALL match 2 placeholders to 2 arguments (excluding the `&rows` destination) and report no mismatch

#### Scenario: Opaque slice spread arguments are skipped
- **WHEN** a query call passes a slice spread (`args...`) or dynamically concatenated placeholders
- **THEN** the analyzer SHALL skip placeholder count validation for that call

### Requirement: Inline and local scan-struct column validation
For `Select(&dest, ...)` and `.Raw(...).Scan(&dest)` calls targeting an inline anonymous struct or a local named struct with `db:` tags, the SQL analyzer SHALL verify that each non-star `SELECT` output column maps to a struct field (severity 2 warning if missing) and report nullable columns scanned into non-pointer scalars as severity 3 (info).

#### Scenario: Inline struct missing a db tag for selected column
- **WHEN** code declares `var row struct { ID string ` + "`db:\"id\"`" + ` }` and runs `tx.Select(&row, "SELECT id, currency FROM accounts WHERE id = $1", id)`
- **THEN** the analyzer SHALL report a severity 2 warning that output column `currency` has no matching field in the destination struct

#### Scenario: Inline struct matches all selected columns
- **WHEN** code declares `var row struct { ID string ` + "`db:\"id\"`" + `; Currency string ` + "`db:\"currency\"`" + ` }` and runs `tx.Select(&row, "SELECT id, currency FROM accounts WHERE id = $1", id)`
- **THEN** the analyzer SHALL report no scan-struct mismatch warnings

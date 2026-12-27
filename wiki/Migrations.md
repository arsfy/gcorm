# Migrations

GCORM generates reviewable, versioned SQL migration directories (`up.sql`,
`down.sql`, `manifest.json`) from schema diffs. For direct live sync, see
[DB Push](DB-Push.md) or [Embedded DB Push](Embedded-DB-Push.md).

## Generate A Migration

```sh
gco migrate diff --name init --schema schema
gco migrate diff --name add_posts --schema schema --dir db/migrations
```

Output structure:

```text
migrations/
  20260101_120000_init/
    up.sql
    down.sql
    manifest.json
```

### Generate Initialization SQL

Emit full empty-database initialization SQL without creating a migration
directory or connecting to a database:

```sh
gco migrate init-sql --schema schema --output init.sql
gco migrate init-sql --schema schema > init.sql
```

## Manifest & Snapshots

`manifest.json` stores the migration ID, description, checksum, timestamp, tool
version, destructive operations, `reviewRequired` flag, changed models/fields,
`indexOwnership` handoffs, and a `schemaSnapshot`.

- Snapshots preserve resolved function/trigger bodies, relative `sqlFile()`
  paths, and seed metadata, while omitting datasource URLs, generator paths,
  and raw seed DML.
- `migrate diff` diffs the latest snapshot against the compiled schema (it never
  reads live rows). Legacy snapshots without newer fields remain readable; a
  manifest lacking a snapshot requires a fresh baseline before incremental diffs.
- Treat `up.sql`, `down.sql`, and `manifest.json` as trusted executable code
  and never store secrets in SQL sources.
- In Go, check `migrate.Changeset.Err` and `Warnings` before calling
  `DDLGenerator`—blocked plans emit no executable SQL. Inspect `IndexOwnership`
  and `Seeds` alongside `Changes`.

## Dev, Deploy, Status & Resolve

### Development (`migrate dev`)

```sh
gco migrate dev --name add_posts --schema schema
```

Generates a diff and applies pending migrations when a connection is available
(otherwise generates files only).

### Deployment & Status (`migrate deploy` / `status`)

```sh
gco migrate status --dir migrations --provider postgresql --url "$DATABASE_URL"
gco migrate deploy --dir migrations --provider postgresql --url "$DATABASE_URL"
```

- With an explicit `--url`, `deploy` runs from the migration directory alone—later
  edits to working-tree `.sql` files cannot alter generated migrations. If the
  URL comes from `--schema` or `--config`, ship the schema and referenced SQL
  files alongside the release.
- Pending `up.sql` files execute in chronological order (same-second IDs break
  ties by manifest timestamp) and record checksums in `__gco_migrations`.
- Never edit an already-applied migration: checksum mismatches and failed
  migrations block further deploys.
- `deploy` has no `--dry-run` flag; review `up.sql`/`down.sql` and test on a
  recent backup before production rollouts.

### Resolve Command

```sh
gco migrate resolve --applied 20260101_120000_init --url "$DATABASE_URL"
gco migrate resolve --rolled-back 20260101_120000_init --url "$DATABASE_URL"
```

Updates `__gco_migrations` **metadata only**—it never executes `up.sql` or
`down.sql`. After a failure, repair any committed partial changes manually,
then mark `--applied` (if complete) or `--rolled-back` (once safe to retry).

## Pre-Deploy Review Checklist

- Read `up.sql`, `down.sql`, and `manifest.json` (`destructiveOps`, `reviewRequired`).
- Confirm indexes, constraints, and lock impact against production-sized data.
- Plan data backfills separately from schema DDL.
- Test up and down migrations on a disposable restore and back up production.

## PostgreSQL Notes

### PostgreSQL objects and ordering

- **Creation order:** schemas -> tables -> functions and dependent columns in
  dependency order -> remaining defaults, checks, and indexes -> triggers ->
  seeds.
- **Drop order:** trigger bindings -> dependent constraints, indexes, defaults,
  and dropped tables -> dropped functions -> dropped enums.
- **Rollback order:** recreates dropped functions, column types, and table
  schemas before reinstalling replaced function bodies.
- **Cross-dependencies:** index expressions, partial index predicates, `CHECK`
  constraints, and `dbgenerated` defaults can call a new function in the same
  migration (index expressions/predicates require `volatility = Immutable`;
  GCORM builds function-dependent defaults, constraints, and indexes after the
  function and drops those indexes first on rollback). On existing tables,
  `ADD COLUMN ... DEFAULT` stays combined so PostgreSQL backfills existing
  rows—any function used in that backfill must work before the new column
  exists. List the model in a reader function's `dependsOn` so the column is
  added before the reader is installed.
- **Changing indexed functions:** explicitly drop and recreate affected indexes
  before changing the body, volatility, or strictness of a function they call
  (e.g., rename the indexes in the same migration to schedule a rebuild, or
  remove and recreate them across separate migrations). Deployment guards check
  live index dependencies and registered `dependsOn` chains—undeclared SQL body
  calls require manual review, and dry runs only print the guard.
- **Checks & ownership:** modifying a `@@check` drops and recreates only that
  constraint; changing a function's body, volatility, or strictness also
  reinstalls managed checks referencing it directly or via `dependsOn`
  (parallel-safety-only changes leave checks intact; SQL-name matching may
  include overloads, and undeclared calls require manual review). Adding or
  revalidating checks and unique indexes on populated tables can scan rows,
  lock writes, and roll back the transaction on violating data—review the plan
  and fix offending rows or definitions before retrying. Generated migrations
  sync external index handoffs to `__gco_unmanaged_indexes` (same registry as
  [DB Push](DB-Push.md#external-index-ownership)); rollbacks reverse the handoff
  and keep protection on new tables left for review.
- **Functions:** body, volatility, or strictness changes emit
  `CREATE OR REPLACE FUNCTION`; parallel-safety-only changes emit
  `ALTER FUNCTION ... PARALLEL` and preserve existing indexes. Return type or
  parameter-name changes require an explicit migration; input type changes emit
  drop + create. Deployment guards verify registration, OID, expected
  volatility, strictness, and parallel safety before replacing or dropping, and
  never add `CASCADE`.
- **Existing databases:** follow
  [Adopting an existing PostgreSQL project](DB-Push.md#adopting-an-existing-postgresql-project)
  rather than deploying an empty-database baseline over live tables.

### Seed migrations

- `migrate init-sql` includes declared seeds; `migrate diff` emits DML for new
  or changed seeds (renaming/moving an unchanged file updates metadata only).
- `Once` history is shared with Push via `__gco_seeds`—modifying an applied
  `Once` file requires a new logical ID. A failed final transaction rolls back
  ordinary DDL, seed DML, and the `__gco_seeds` marker together.
- Only trusted `INSERT`, `UPDATE`, `DELETE`, and `MERGE` statements (including
  leading `WITH` CTEs) are allowed; transaction control is forbidden.
- Removing a seed leaves existing rows untouched. `down.sql` warns that seed
  side effects require manual recovery.

### Schemas & Sessions

- Models with `@@schema("audit")` emit qualified identifiers (`"audit"."Item"`);
  unqualified models resolve through `search_path`. Enum types are unqualified
  and live in the default schema.
- `deploy`, `status`, and `resolve` pin one connection, acquire the same
  advisory lock as `db push`, and apply the manifest's default namespace (a
  history spanning conflicting default namespaces is rejected).
- `up.sql` runs `CREATE SCHEMA IF NOT EXISTS` for new schemas; `down.sql` does
  not drop schemas.
- Changing a model's `@@schema` emits `ALTER TABLE ... SET SCHEMA`, moving data,
  indexes, constraints, identity sequences, and inline trigger helpers together
  (shared functions stay in their declared schema).

### Defaults & Column Type Changes

- `@default(cuid())` emits no SQL `DEFAULT`; enum defaults use `@map` labels;
  list defaults emit typed arrays (`ARRAY['admin']::"Role"[]`, `'{}'::TEXT[]`).
- `ALTER COLUMN ... TYPE` emits an explicit `USING` cast (direct for text,
  numeric, and int/bool pairs; via `text` for enums and other conversions;
  scalars promote to one-element arrays). Defaults are dropped before the cast
  and restored afterwards.
- Removing `@default(autoincrement())` emits `DROP IDENTITY IF EXISTS` followed
  by `DROP DEFAULT` (covering `serial` columns too). Adding it drops the old
  default, adds identity, and advances the sequence past the current maximum.

### Identity mode changes

- Switching between `@identity(Always)` and `@identity(ByDefault)` emits
  `ALTER COLUMN ... SET GENERATED ...`, preserving stored IDs and the sequence.
- Legacy `@default(autoincrement())` tolerates either existing mode. Ordinary
  `nextval(...)` defaults and generated columns are not converted automatically.

### Enum Changes

- Added values emit `ALTER TYPE ... ADD VALUE` (`BEFORE`/`AFTER` to preserve
  order); `@map` changes emit `RENAME VALUE`; `@@map` changes emit `RENAME TO`.
- Removing a value recreates the type and converts referencing columns through
  text (marked destructive; reconnect applications afterward to clear cached
  prepared statements).
- **Two-phase commit:** PostgreSQL forbids using newly added enum values in the
  same transaction. `up.sql` places `ADD VALUE` (and prerequisite renames)
  between phase marker comments at the top of the file—do **not** run the whole
  file in one transaction (`psql -1`). `gco migrate deploy` and
  `DDLStep.RequiresCommit` commit the prelude before opening the final
  transaction. If the final transaction fails, committed enum values remain and
  must be inspected before retrying.

### Generated Names

Unnamed objects default to `idx_<table>_<cols>`, `uq_<table>_<cols>`, and
`fk_<table>_<cols>`. On PostgreSQL, names exceeding 63 bytes are shortened to a
UTF-8-safe prefix plus `_` and 8 SHA-1 hex digits (drops also clean up legacy
truncated names). MySQL and SQLite preserve legacy naming formats.

## SQLite Notes

- Operations SQLite cannot run via direct `ALTER TABLE` generate table-rebuild
  scripts with their own `BEGIN IMMEDIATE` transaction and foreign-key check.
  Run them on a dedicated connection with no open transaction and stop on the
  first error (e.g. `sqlite3 -bail database.db < up.sql`).
- Named partial unique indexes on columns are recreated with `UNIQUE` and
  `WHERE` during rebuilds.
- Down scripts cannot recover data from dropped columns or tables; review
  required columns without defaults before rolling back.
- Include native SQLite triggers, constraints, or dependent views manually in
  reviewed rebuild migrations.

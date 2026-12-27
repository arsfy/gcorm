# Migrations

GCORM can generate migration files from schema changes. A migration directory
contains SQL files plus a manifest describing the change set.

## Generate A Migration

```sh
gco migrate diff --name init --schema schema
```

This creates a timestamped directory under `migrations/`:

```text
migrations/
  20260101_120000_init/
    up.sql
    down.sql
    manifest.json
```

Use a custom directory:

```sh
gco migrate diff --name add_posts --dir db/migrations
```

## Generate Initialization SQL

Generate a complete SQL file for initializing an empty database from the current
schema:

```sh
gco migrate init-sql --schema schema --output init.sql
```

If `--output` is omitted, SQL is written to stdout:

```sh
gco migrate init-sql --schema schema > init.sql
```

This command does not create a migration directory and does not connect to a
database.

For production binaries that initialize or synchronize a live database directly
from embedded `.gcorm` files, see [Embedded DB Push](Embedded-DB-Push.md).

## Manifest

`manifest.json` records metadata such as:

- Migration ID.
- Description.
- Checksum.
- Creation time.
- Tool version.
- Destructive operations.
- Whether review is required.
- Changed models and fields, with the PostgreSQL schema of each table.

The manifest also contains a schema snapshot with resolved function and
trigger bodies, relative source paths, seed metadata and any external index
handoffs. The snapshot omits the datasource URL, source locations, generator
paths and seed DML. Treat `up.sql`, `down.sql` and the manifest as trusted
code. The scripts include SQL bodies and `up.sql` includes seed statements.
Do not put credentials in source SQL.

`migrate diff` compares the latest snapshot to the compiled project. It
never reads live data to infer a seed or ownership. Existing snapshots
without the new declarations remain usable. A historical manifest that
has no snapshot needs a new reviewed baseline before an incremental diff.
Ownership-only changes can have empty scripts. Their handoff still appears
in the manifest and must be reviewed.

The Go API exposes `migrate.Changeset.Err` and `Warnings`. Check them
before using `DDLGenerator`. A blocked plan produces no executable SQL.
Use `IndexOwnership` and `Seeds` to review actions separately from `Changes`.

For trigger creation, replacement, and removal, including MySQL's script
delimiter, see [Database Triggers](Triggers.md).

## Development Command

```sh
gco migrate dev --name add_posts --schema schema
```

`migrate dev` generates a diff and deploys pending migrations when a
connection is configured. Without a database URL it only generates files.
Use `migrate diff` for generation without execution.

## Deploy Command

```sh
gco migrate status --dir migrations --provider postgresql --url "$DATABASE_URL"
gco migrate deploy --dir migrations --provider postgresql --url "$DATABASE_URL"
```

With an explicit URL the release can deploy from the migration directory
alone. Changing or removing a working-tree SQL file cannot change these
scripts. If the connection comes from `--schema` or `--config`, ship the
project and all referenced sources too. Without a connection `deploy` can
only list local migrations. Use `status` with a connection to confirm the
actual state. Status can initialize the history table.

Deploy executes pending `up.sql` files and tracks their checksums in
`__gco_migrations`. When generated IDs share a timestamp second, their
manifest creation times determine the order. Do not edit migrations
already in use. A checksum mismatch or failed migration blocks rollout.
`reviewRequired` is a code review signal. Arrange approval before deployment.
There is no `migrate deploy --dry-run` option. Review the files and test the
release against a recent restore.

## Resolve Command

```sh
gco migrate resolve --applied 20260101_120000_init
gco migrate resolve --rolled-back 20260101_120000_init
```

Use `--url` or a configured datasource to persist the resolution.
`resolve` updates history only. It never runs `up.sql` or `down.sql`.
After a failure, inspect the database, repair any committed partial work
and verify the intended state. Mark `--applied` only for completed changes.
Mark `--rolled-back` only after preparing for a safe retry.

## Review Checklist

Before applying generated SQL:

- Read `up.sql` and `down.sql`.
- Check whether `manifest.json` lists destructive operations.
- Confirm indexes and constraints match production requirements.
- Plan data backfills separately.
- Test rollback SQL on a disposable database.
- Take a backup before production changes.

## PostgreSQL Notes

### PostgreSQL objects and ordering

Creation proceeds through schemas and tables, keys, indexes and checks,
functions in dependency order, trigger bindings and finally seed data.
Removals drop trigger bindings, dependent constraints, indexes, defaults
and tables scheduled for removal before dropping their functions.
Rollback restores dropped function signatures, column types and table
schemas before reinstalling previous function bodies.
Create a function in an earlier migration if a check, index expression,
index predicate or `dbgenerated` default calls it. The planner checks
these calls by function name. Review dependencies in SQL bodies manually.

A changed named check drops and recreates just that constraint. Adding
a check to existing data or rebuilding a unique index may fail on the
existing rows and can block application writes. Check the predicate for
duplicates and test constraint validation times on a realistic restore.
Dropping a protected table or column is blocked. Declare external indexes
in the target schema on every release. Generated PostgreSQL migrations
write ownership changes to `__gco_unmanaged_indexes`, the same registry
used by [DB Push](DB-Push.md#external-index-ownership). Rollback reverses
the handoff and keeps protection on new tables left for manual review.
Older scripts that recorded ownership only in the manifest need a separate
backfill before a live tool can rely on that protection.

New standalone functions use `CREATE FUNCTION`. Updating only the body
uses `CREATE OR REPLACE FUNCTION` with the same signature. The deployment
guard verifies registration, object OID and supported execution attributes
before a replacement or drop. Changing input names or the return type
needs an explicit migration. Input type changes can produce a drop and
create. Inspect overloads, grants and external dependencies. GCORM never
adds `CASCADE` to force a function drop.

For an existing installation, start with
[the PostgreSQL handoff procedure](DB-Push.md#adopting-an-existing-postgresql-project).
Do not deploy an empty-database baseline over live tables. Verify a
baseline against the restored catalog and its seed history before marking
it applied.

### Seed migrations

`migrate init-sql` includes the declared seeds. `migrate diff` emits seed
DML for a new or changed seed. Moving an unchanged file updates metadata
without rerunning its statements. An unchanged `Idempotent` seed runs on
each real Push, while Deploy runs only newly pending migrations.
`Once` records are shared by Push and Deploy in `__gco_seeds`. An applied
ID with different bytes requires a new ID. A failed final transaction
rolls back ordinary DDL, DML and its success marker together.

Use trusted `INSERT`, `UPDATE`, `DELETE` or `MERGE` statements. The loader
recognizes statement boundaries, quoted bodies and leading `WITH` clauses.
Transaction control is prohibited. Review any functions and triggers
invoked by seed statements. Removing a seed declaration leaves its rows
alone. When a seed ran, `down.sql` warns that its side effects require a
manual recovery decision. Never infer which rows to delete from a seed.

### Schemas

A model with `@@schema("audit")` lives in that PostgreSQL schema. Generated SQL
qualifies every reference to its table, including foreign key targets, index
drops, and trigger functions, for example `"audit"."Item"`. Models without
`@@schema` use unqualified names that resolve through `search_path`. Enum types
are never schema-qualified, so they are created in the first schema on
`search_path`.

For PostgreSQL, `deploy`, `status` and `resolve` use the manifest's
explicit default namespace, or its single `schemas` entry, on one pinned
connection. When the manifest leaves this unspecified, configure the
connection's `search_path`. A history spanning conflicting explicit
default namespaces requires a manual history move. The PostgreSQL runner
serializes deployments with an advisory lock shared with Push.

The up migration creates each schema that no model used before with
`CREATE SCHEMA IF NOT EXISTS`. The down migration does not drop schemas.

Changing a model's `@@schema` while keeping its table name moves the table with
`ALTER TABLE ... SET SCHEMA`. Indexes, constraints, identity sequences, and the
private helpers of its inline triggers move with it, and the data stays in place.
A shared function keeps its own declared schema.
The change is marked as requiring review. Moving a table to a model without
`@@schema` targets the first schema on `search_path` when the migration runs.

### Defaults

- `@default(dbgenerated("expr"))` writes `expr` unchanged as the column
  default on every database.
- `@default(cuid())` creates no database default. The generated client
  produces the value. Changing between `cuid()` and no default produces no
  migration.
- Enum defaults use the database label: `ADMIN @map("admin")` with
  `@default(ADMIN)` produces `DEFAULT 'admin'`. List defaults are cast to the
  column type, for example `ARRAY['admin']::"Role"[]` and `'{}'::TEXT[]`.

### Column Type Changes

`ALTER COLUMN ... TYPE` includes a `USING` cast. Values convert directly
between text and other types, between numeric types, and between integers and
booleans. Other conversions, including every conversion to or from an enum, go
through text. A scalar becomes a one-element array. Rows that cannot convert
make the migration fail. The column default is dropped before the conversion
and the target default is set afterwards, in both the up and down migration.

`@default(autoincrement())` maps to an identity column. Removing it runs
`DROP IDENTITY IF EXISTS` followed by `DROP DEFAULT`, which also covers `serial`
columns (a `nextval()` default). Adding it to an existing column drops the previous default,
adds the identity, and sets its sequence past the largest existing value.

### Identity mode changes

`@identity(Always)` and `@identity(ByDefault)` record the exact mode.
A mode-only change uses `ALTER COLUMN ... SET GENERATED` and keeps the
sequence and stored IDs. Older `@default(autoincrement())` declarations
tolerate either existing mode. Ordinary `nextval` defaults and computed
columns are not automatically converted to explicit identity columns.
Review existing IDs and sequence state before converting a legacy column.

### Enum Changes

- A new value is added with `ALTER TYPE ... ADD VALUE`, positioned with
  `BEFORE` or `AFTER` to keep the declared order.
- Changing a value's `@map` renames the label with `RENAME VALUE`.
- Changing an enum's `@@map` renames the type with `RENAME TO`.
- Removing a value recreates the type: the old type is renamed, the new type
  is created, every column using it is converted through text, and the old type
  is dropped. Rows holding a removed value make the migration fail. The change
  is listed as destructive. Applications must reconnect afterwards, because
  prepared statements can still refer to the dropped type.

PostgreSQL rejects a new enum value until the transaction that added it
commits. `up.sql` therefore lists the `ADD VALUE` statements, and the renames
they depend on, first, between two comments. Do not run the whole file in a
single transaction (for example `psql -1`): commit those statements first, then
apply the rest. Tools that apply migrations through the API can use
`DDLStep.RequiresCommit` from `DDLGenerator.UpSteps`, which marks exactly
those leading steps.

The PostgreSQL runner recognizes the generated phase markers, including
when later SQL contains semicolons, comments or nested dollar quotes.
It commits the enum prelude before the final transaction. If a later step
fails, those labels remain committed. Inspect them before resolving or
retrying the migration. PostgreSQL success history is recorded in the
final transaction for generated scripts. Custom scripts with their own
transaction boundaries must handle their own recovery.

The down migration reverses these changes. Reverting added values recreates
the type and fails when rows still use them.

### Generated Names

Unnamed indexes, unique constraints, and foreign keys are named
`idx_<table>_<columns>`, `uq_<table>_<columns>`, and `fk_<table>_<columns>`,
joining columns with `_`. On PostgreSQL a name longer than 63 bytes keeps a
prefix and ends with `_` and 8 hex digits of its SHA-1 hash, so it fits the
identifier limit and stays unique; shorter names are unchanged. Drops of
unnamed objects also remove the names earlier versions generated.

MySQL and SQLite keep the full names earlier versions created, so existing
databases keep matching: MySQL foreign keys stay `fk_<table>_<a>,<b>` (MySQL
cannot drop a foreign key with `IF EXISTS`), and SQLite has no length limit.

Adding a column with `@unique` creates exactly one unique constraint.

## SQLite Notes

SQLite supports fewer direct `ALTER TABLE` operations than PostgreSQL and MySQL.
Some changes require a table rebuild. Rebuild scripts use their own transaction
and check foreign keys before committing. Run them on a dedicated connection
with no open transaction and stop on the first error. If using the SQLite CLI,
run `sqlite3 -bail database.db < up.sql`. An application runner should roll back
and close the connection on error. A successful script enables foreign keys.

The generated down script restores the previous schema where the snapshot
supports it. Dropped column values and rows from dropped tables cannot be
recovered from the SQL snapshot. Review required columns without defaults before
running the rollback.

Named partial unique indexes on columns are recreated with both `UNIQUE`
and `WHERE`. Test a duplicate matching the predicate and a historical row
outside it after any rebuild.

When tables contain native SQLite features that the schema cannot express,
include their definitions in the reviewed migration. This applies to native
constraints and triggers as well as views whose referenced columns change.

## Migration Or DB Push

Use migrations when you need review, repeatability, and audit history.

Use `db push` when you want direct schema synchronization and can accept the
risks of applying generated SQL immediately. For a CLI-free production flow,
embed `.gcorm` files and call `dbpush.Push` from an explicit migrator job.

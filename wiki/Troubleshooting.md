# Troubleshooting

## No Schema Files Found

Error:

```text
no .gcorm schema files found
```

Fixes:

- Pass `--schema schema`.
- Create `schema/schema.gcorm`.
- Set `schemaRoots` in `gco.config.yaml`.
- Check that files use the `.gcorm` extension.

## Multiple Schema Directories Found

If both `schema/` and `prisma/` exist, GCORM does not guess.

Fix:

```sh
gco validate --schema schema
```

or:

```yaml
schemaRoots:
  - schema
```

## Environment Variable Is Missing

Error:

```text
datasource url uses env("DATABASE_URL"), but DATABASE_URL is not set
```

Fix:

```sh
export DATABASE_URL='postgresql://postgres:postgres@localhost:5432/app?sslmode=disable'
```

or pass:

```sh
gco db push --url "$DATABASE_URL"
```

## Driver Is Missing

If your application fails to open a database driver, import the driver package.

PostgreSQL:

```go
import _ "github.com/jackc/pgx/v5/stdlib"
```

MySQL:

```go
import _ "github.com/go-sql-driver/mysql"
```

SQLite:

```go
import _ "modernc.org/sqlite"
```

## Wrong Dialect

PostgreSQL is the default generated client dialect. For MySQL and SQLite, pass
the dialect explicitly:

```go
c := client.New(db, client.WithDialect("mysql"))
c := client.New(db, client.WithDialect("sqlite"))
```

## MySQL DateTime Scanning Issues

Use `parseTime=true` in MySQL DSNs:

```text
user:password@tcp(localhost:3306)/app?parseTime=true
```

## PostgreSQL Local SSL Errors

Local PostgreSQL often needs:

```text
sslmode=disable
```

Example:

```text
postgresql://postgres:postgres@localhost:5432/app?sslmode=disable
```

## SQLite File Does Not Exist

Use a file URL that allows creation:

```text
file:./data/app.db?cache=shared&mode=rwc
```

Ensure the parent directory exists.

## Destructive DB Push Refused

`gco db push` refuses destructive changes unless `--force` is used.

Fix:

1. Review the schema change.
2. Back up important data.
3. Inspect the SQL on a recent restore before applying it.

```sh
gco db push --dry-run --force
```

## Migrate Dev Or Deploy Did Not Apply SQL

Check whether the command had a connection. `dev` generates files and
`deploy` lists local migrations when no URL is available. With a connection
both can write to the database. Use `gco migrate status --dir migrations`
with the same `--url` and provider as Deploy. Confirm the migration
directory, namespace, checksums and any failed history entries. A release
containing the migration directory alone should pass an explicit URL.

## PostgreSQL declaration diagnostics

| Diagnostic | What to check |
| --- | --- |
| `@@index does not accept unique` | Use a named `@@unique` and verify existing duplicates against the predicate |
| `external index … is missing` | Confirm the DBA-created index or switch responsibility explicitly |
| `protected index` | Inspect the table and column dependencies before releasing protection |
| `requires explicit adoption` | Compare the signature, function attributes, trigger events and arguments with the live objects |
| `ownership or object attributes changed` | Check the registered OID, extension membership and custom settings before retrying |
| `cannot export key` | Check for `DEFERRABLE`, `INCLUDE` or `NULLS NOT DISTINCT` on a primary or unique constraint. Preserve the full definition in a manual migration |
| `NOT VALID` or inherited check | Review and resolve the unsupported state with a manual migration |
| `sqlFile` | Resolve the literal from the declaring file, verify UTF-8 and include the SQL in your embed pattern |
| `Once seed … checksum changed` | Keep the applied file immutable and give new initialization work a fresh ID |
| `enum changes were already committed` | Inspect the committed labels before repairing the failed final transaction |

See [PostgreSQL adoption](DB-Push.md#adopting-an-existing-postgresql-project)
for the complete review procedure.

## Introspect Did Not Generate A Full Schema

`gco introspect` reads the live catalog through the same introspection used by
`gco db push`. Review the generated file for:

- `// ... is a read-only generated column` comments: the column is computed by
  the database. Its `@default(dbgenerated("expr"))` documents the expression;
  never write the field from application code. `db push` leaves generated
  columns alone, but the schema language cannot declare them, so
  `migrate init-sql`/`migrate diff` would create a plain `DEFAULT` instead
  (PostgreSQL rejects defaults that reference other columns). Create such
  columns with custom SQL in migrations.
- `// WARNING: ... nullable array column`: schema lists are always `NOT NULL`,
  so `db push` would add `NOT NULL` to that column. Backfill `NULL` rows first
  or keep the column out of pushes.
- `schema = "..."` in the datasource: the tables were read from that
  non-`public` PostgreSQL schema, so later pushes keep targeting it.
- Named `@@unique(where: ...)` declarations for partial unique indexes.
  Review `@@unmanagedIndex` declarations and warnings about unrepresentable
  options. A bare database cannot reconstruct a seed. Use `--schema` to
  retain the prior project's explicit ownership and referenced SQL files.
- Enum values or names with `@map`/`@@map`: the database label was not a valid
  schema identifier and was renamed in the schema only.

## Native Type Or @@schema Rejected

Validation rejects `@db.*` annotations that the provider's DDL cannot create
(for example `@db.TinyInt` or `@db.Blob` on PostgreSQL) or that do not match
the field type (for example `@db.Uuid` on an `Int`). See the native type table
in the [Schema Guide](Schema-Guide.md#native-types).

`@@schema("name")` is PostgreSQL-only. If the datasource sets `schemas`, add the
name to that list.

## Classifying Database Errors

`dialect.PostgreSQL{}.ClassifyError` uses the driver's SQLSTATE (pgx
`*pgconn.PgError`, lib/pq `*pq.Error`, or a `(SQLSTATE XXXXX)` suffix) and puts
`sqlstate`, `constraint`, `table` and `column` in `DBError.Meta` when known.
Mapped codes: `23505` unique, `23503` foreign key, `23502` not null, `23514`
check, `23P01` exclusion, `22001` truncation, `22003` numeric out of range,
`22P02` invalid text representation, `40001` serialization, `40P01` deadlock,
`57014` query canceled, `08xxx` and `53300` connection. Message text is only
inspected when no code is available, and never inside quoted identifiers.

## Generated Code Is Stale

After changing `.gcorm` files:

```sh
gco validate
gco generate
go test ./...
```

If imports fail, check the generator `output` path and Go module import path.


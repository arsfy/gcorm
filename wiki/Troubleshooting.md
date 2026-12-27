# Troubleshooting

## Schema Discovery & Environment

| Symptom / Error | Cause & Fix |
| --- | --- |
| `no .gcorm schema files found` | Pass `--schema schema`, create `schema/schema.gcorm`, or set `schemaRoots` in `gco.config.yaml`. |
| Both `schema/` and `prisma/` exist | GCORM refuses to guess. Pass `--schema <dir>` or configure `schemaRoots`. |
| `datasource url uses env("DATABASE_URL"), but DATABASE_URL is not set` | Export the env var or pass `--url "$DATABASE_URL"`. |
| `@db.*` or `@@schema` rejected | Check provider/type compatibility in [Native Types](Schema-Guide.md#native-types). `@@schema` is PostgreSQL-only and must appear in `datasource.schemas` if set. |
| Generated code is stale / import errors | Run `gco validate && gco generate && go test ./...` and verify `generator.output`. |

## Drivers, Dialects & Connections

- **Missing driver:** import the `database/sql` driver in your binary
  (`pgx/v5/stdlib`, `go-sql-driver/mysql`, or `modernc.org/sqlite`; see
  [Installation](Installation.md#database-drivers)).
- **Wrong dialect:** PostgreSQL is the default; pass
  `client.WithDialect("mysql")` or `client.WithDialect("sqlite")` explicitly.
- **MySQL `DateTime` scan errors:** append `?parseTime=true` to the DSN.
- **PostgreSQL local SSL errors:** append `?sslmode=disable` for local dev.
- **SQLite file does not exist:** use `file:./data/app.db?cache=shared&mode=rwc`
  and ensure the parent directory exists.

## DB Push & Migrations

- **Destructive `db push` refused:** inspect the SQL first with
  `gco db push --dry-run --force`, back up data, then apply with `--force`.
- **`migrate dev` or `deploy` did not apply SQL:** without a connection URL,
  `dev` only generates files and `deploy` only lists local migrations. Pass
  `--url` (and `--provider` if needed), and run `gco migrate status --dir migrations --url "$DATABASE_URL"`
  to check checksums, namespaces, or failed entries.

## PostgreSQL Diagnostics

| Diagnostic | What to Check |
| --- | --- |
| `@@index does not accept unique` | Replace with named `@@unique(..., name: "...", where: "...")` and check existing duplicates against the predicate. |
| `external index … is missing` | Ensure the external owner created it, or switch to a managed declaration. |
| `protected index` | Inspect table/column dependencies before removing `@@unmanagedIndex`. |
| `requires explicit adoption` | Verify live signature, function attributes, trigger events, and `args`, then pass `--adopt-function` / `--adopt-trigger`. |
| `ownership or object attributes changed` | Inspect registered OID, extension membership, or out-of-band `CREATE OR REPLACE` changes before retrying. |
| `cannot export key` | Table has a primary/unique key with `DEFERRABLE`, `INCLUDE`, or `NULLS NOT DISTINCT`. Manage it via manual SQL migration. |
| `NOT VALID` or inherited check | Resolve or validate the constraint manually in SQL. |
| `sqlFile` error | Verify literal relative path from the declaring `.gcorm` file, valid UTF-8, no symlinks, and matching `//go:embed` pattern. |
| `Once seed … checksum changed` | Never edit an applied `Once` seed file; assign a new logical ID for new initialization DML. |
| `enum changes were already committed` | `ALTER TYPE ... ADD VALUE` committed before the final transaction failed; inspect committed enum labels before repairing/retrying. |

See [Adopting an existing PostgreSQL project](DB-Push.md#adopting-an-existing-postgresql-project)
for the complete handoff checklist.

## Introspect Caveats

Review generated `schema.gcorm` comments after running `gco introspect`:

- **Generated columns (`// ... is a read-only generated column`):** emitted as
  `@default(dbgenerated("expr"))` for documentation. `db push` ignores them,
  but `migrate init-sql`/`diff` cannot emit `GENERATED ALWAYS AS`—create them
  in custom SQL migrations.
- **Nullable PostgreSQL arrays (`// WARNING: ... nullable array column`):**
  schema lists are non-null, so `db push` would add `NOT NULL`. Backfill
  `NULL` rows first or manage the column manually.
- **Seeds & external ownership:** a bare catalog cannot infer seeds. Pass
  `--schema` to preserve prior `@@unmanagedIndex`, `sqlFile()`, and `seed`
  declarations.

## Classifying Database Errors

`(dialect.PostgreSQL{}).ClassifyError` inspects SQLSTATE from `pgx`
(`*pgconn.PgError`), `lib/pq` (`*pq.Error`), or a `(SQLSTATE XXXXX)` suffix,
populating `DBError.Meta` with `sqlstate`, `constraint`, `table`, and `column`:

| SQLSTATE | Classification |
| --- | --- |
| `23505` | Unique violation |
| `23503` | Foreign key violation |
| `23502` | Not-null violation |
| `23514` | Check constraint violation |
| `23P01` | Exclusion constraint violation |
| `22001`, `22003`, `22P02` | Truncation / numeric overflow / invalid text representation |
| `40001`, `40P01` | Serialization failure / deadlock |
| `57014` | Query canceled |
| `08xxx`, `53300` | Connection error |

Message text is inspected only when no SQLSTATE is available, and never inside
quoted identifiers.

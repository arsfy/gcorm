# DB Push

`gco db push` compares your `.gcorm` schema with a live database and executes
the generated SQL needed to align the database with the schema.

## Supported Providers

`db push` supports:

- PostgreSQL
- MySQL
- SQLite

The provider is read from the schema datasource:

```gcorm
datasource db {
  provider = "postgresql"
  url      = env("DATABASE_URL")
}
```

## Basic Usage

```sh
gco db push --schema schema
```

Use an explicit URL:

```sh
gco db push --schema schema --url "$DATABASE_URL"
```

Use a config file:

```sh
gco db push --config gco.config.yaml
```

For production binaries that embed `.gcorm` files and call `dbpush.Push`
directly, see [Embedded DB Push](Embedded-DB-Push.md).

## Connection URL Resolution

GCORM resolves the database URL in this order:

1. `--url <connection-url>`
2. `datasource url = env("NAME")`
3. `datasource url = "literal-url"`

If the schema uses `env("DATABASE_URL")`, the environment variable must be set
before running `db push`.

## What It Does

`db push`:

1. Discovers and compiles schema files.
2. Resolves the database URL.
3. Connects to the database.
4. Introspects the current database schema.
5. Computes a diff.
6. Refuses destructive changes unless `--force` is provided.
7. Executes supported SQL statements using the provider's DDL transaction behavior.

A successful Push records the schema hash even when there is no structural
change. The CLI reports external index handoffs, approved adoptions and
initialization actions separately. PostgreSQL `Idempotent` seeds run on
every real Push. See the [provider matrix](Schema-Guide.md#support-by-provider)
before sharing a schema between databases.

GCORM compares managed triggers on every push. Updating or removing a trigger
requires `--force`. See [Database Triggers](Triggers.md).

## Preview and review

```sh
gco db push --schema schema --dry-run
```

The preview reads the live catalog. It shows structural SQL, ownership
changes, seed IDs, modes and checksums. It does not apply the plan, create
tracking tables, adopt objects or run seed DML. PostgreSQL can use temporary
tables inside rolled-back savepoints to compare checks and index expressions.
The preview may therefore need temporary-table privileges.

The same safety check runs during preview and apply. If the preview lists
review-required changes and stops, keep `--dry-run` when adding `--force`
to inspect the SQL. A later apply replans against the current database.

```sh
gco db push --schema schema --dry-run --force
```

Unknown flags, missing values and duplicate scalar options stop the
command before it connects. Use `--dry-run` as a switch without a value.

## External index ownership

PostgreSQL identifies an external index by its resolved schema, table and
physical index name. Declare `@@unmanagedIndex("by_total")` on the table.

| Change | Result |
| --- | --- |
| Declare an existing index external | Preserve its definition and OID |
| Declare a missing index external | Warn and leave creation to its owner |
| Replace a managed declaration with an external one | Record the handoff without dropping the index |
| Replace an external declaration with an equivalent managed one | Resume management with zero index DDL |
| Supply a different managed definition | Review the rebuild before approval |
| Remove protection without a replacement | The live index may be planned for removal and require approval |

The same index cannot be managed and external at once. Primary keys and
unique constraints are ineligible. A table drop or column removal that
would destroy a protected index is blocked even with `--force`. Explicitly
transfer responsibility first. Offline snapshots have no external index
definition, so a migration can conservatively block a column drop. Check
the live dependencies on a restored database.

PostgreSQL primary and unique constraints can have additional attributes
such as `DEFERRABLE`, `NULLS NOT DISTINCT` or `INCLUDE` columns. Push
warns when it encounters these keys. It permits unrelated changes, but
blocks plans that would drop or replace the key, its columns or the table.
The introspection CLI stops before writing a weaker declaration. The Go
exporters return only `// ERROR` comments when a model or table reports
`UnsupportedKeys`. Preserve the full constraint in a reviewed SQL migration.
`@@unmanagedIndex` applies only to standalone indexes.

Treat a missing-index warning as a deployment prerequisite if the application
depends on that index. A successful Push cannot guarantee the uniqueness of
an index another tool is responsible for creating.

## Adopting an existing PostgreSQL project

1. Upgrade the CLI, runtime and generated clients together. Include every
   referenced SQL file in the release. Keep one writer responsible for each
   object throughout the transition.
2. Restore a current backup in isolation. Confirm the database, default
   namespace, managed schemas and migration history. Inventory native
   constraints, standalone indexes, overloaded functions and trigger bindings.
   Mark externally maintained indexes explicitly.
3. Compare a dry run on the restore with the expected definitions. If an
   equivalent function or shared trigger is external, grant approval by
   logical name. Repeat flags for additional objects. For example, use the
   [shared trigger example](Triggers.md#shared-postgresql-functions) with
   the following command when both objects already exist.

   ```sh
   gco db push --schema schema --dry-run \
     --adopt-function InboxSourceChange \
     --adopt-trigger Comment.inbox_comment
   ```

4. Verify the signatures, bodies, arguments, dependencies, grants and
   planned seeds. Apply the same approved command without `--dry-run` on
   the restore. Check row counts, OIDs, grants, constraint violations and
   application writes. A second preview should show zero structural
   changes. Repeat the reviewed procedure during the production handoff.
5. Retire duplicate application DDL only after the handoff is verified.
   Coordinate the cutover so the old and new managers never write the
   same objects concurrently.

`--force` cannot authorize a function or trigger adoption. A missing object,
different body, unsupported attributes, changed OID or extension membership
requires investigation. Unsupported objects stay external. The function
body comparison preserves internal whitespace. Review any difference before
making the definitions match. A function with the same name but a different
input signature is a separate object.

### Reverse export

```sh
gco introspect --url "$DATABASE_URL" --schema schema --output review
gco validate --schema review
gco db push --schema review --dry-run
```

Use a fresh output directory. The prior project supplies logical names,
external index declarations, unchanged SQL references and seed definitions.
The command compiles the export and copies the SQL sources it still uses.
It refuses to overwrite different SQL content. Review `schema.gcorm` and
all warnings before adopting the export. With no prior project, a bare
catalog cannot reveal initialization intent. Standalone indexes without
ownership metadata are treated as managed where representable. PostgreSQL
indexes with unsupported properties are exported with a warning and an
external index declaration. Examples include covering indexes with INCLUDE
columns and unique indexes with non-default ordering, collation or operator
classes. Push preserves these properties by leaving the index alone. Unrecognized
functions and native triggers are outside the managed set.

## Destructive Changes

Review table or column drops, new unique constraints and unique indexes
on existing tables, index rebuilds, changes to checks or identity modes,
function drops and trigger replacements. The default safety
policy refuses risky changes and lists the affected objects.

```sh
gco db push --schema schema
```

To allow destructive changes:

```sh
gco db push --schema schema --force
```

Only use `--force` after reviewing the diff impact and backing up important
data.

## When To Use DB Push

Good fit:

- Local development.
- Test databases.
- Disposable preview databases.
- Small internal tools where direct schema sync is acceptable.
- Explicit production migrator jobs that embed trusted `.gcorm` files and use
  [Embedded DB Push](Embedded-DB-Push.md).

Use migrations instead when:

- You need a reviewed SQL history.
- Production policy requires reviewed SQL files.
- Multiple application versions may run during deploys.
- Data backfills or custom SQL are required.

## Provider Notes

PostgreSQL:

- Unqualified names resolve in the default schema: the datasource `schema`,
  a single `schemas` entry, the first `search_path` entry of the URL other
  than `$user`, or `public`. The push transaction creates the default schema
  when it does not exist (otherwise PostgreSQL would silently fall through to
  `public`) and sets `search_path` to the default schema followed by `public`,
  so extensions installed in `public` stay available.
- `db push` reads every datasource `schemas` entry and every model `@@schema`.
  It reads the default schema too, except when a `schemas` list is configured
  that does not include it and every model has `@@schema`: unrelated tables
  there are then left alone instead of being planned as drops. Tables with the same name in different schemas are
  kept apart, foreign keys are matched by schema and table, and schemas a
  model needs are created. Enum types live in the default schema. See
  [PostgreSQL migration notes](Migrations.md#postgresql-notes).
- Adding enum values runs `ALTER TYPE ... ADD VALUE` and commits it in a
  separate locked transaction before the rest of the push, which plans the
  remaining changes again. A new value can therefore be used, for example as a
  default, in the same push. If the rest fails, the added values stay.
  The preview lists structural statements in order. Seeds run only after
  the last planning pass, in the final transaction.
- Partitioned tables are read as tables; their partitions are ignored.
- Generated columns (`GENERATED ALWAYS AS ... STORED`) are read as
  `dbgenerated("<expr>")` and are never altered. Identity columns
  (`ALWAYS` or `BY DEFAULT`) match `@default(autoincrement())`. Explicit
  `@identity(Always)` or `@identity(ByDefault)` compares the actual mode.
- A column default declared with `dbgenerated()` matches any existing default
  of the column, because PostgreSQL normalizes the expression text. Change
  such an expression with a migration.
- A plain unique index matches a `@@unique` or `@unique` declaration on the
  same columns, so an index created outside GCORM, for example one a foreign
  key depends on, is kept.
- Explicit index names must fit in 63 bytes. Push recognizes legacy
  truncation of generated names when matching existing indexes.
- Comparing checks and expression or partial indexes may require temporary
  tables, even in a preview. If the server rejects temporary table creation,
  the comparison stops and reports the database error.
- `Decimal` without `@db` (`DECIMAL(65,30)`) and declared `@db` types such as
  `@db.Int`, `@db.Time`, `@db.Char(10)`, or `String @db.Uuid` push without
  repeated changes.
- Uses `$1`, `$2`, ... placeholders in generated runtime queries.
- Connection URLs often need `sslmode=disable` for local development.

MySQL:

- Use DSNs with `parseTime=true` for `DateTime` fields.
- Uses `?` placeholders.
- DDL commits statement by statement. A failed push can leave earlier changes applied.

SQLite:

- File URLs and plain file paths are supported.
- Named partial unique indexes on columns keep their predicates through
  introspection and table rebuilds. The supported key options are described
  in [conditional uniqueness](Schema-Guide.md#conditional-uniqueness).
- During a table rebuild, GCORM preserves child rows and the last assigned
  `AUTOINCREMENT` value. It checks foreign keys before committing if enforcement
  was enabled on the connection.
- The push rolls back when it would break a previously valid view or when a
  managed trigger cannot compile against the resulting schema.

## Limitations

`db push` applies generated SQL. It is not a substitute for hand-reviewed
production migration planning. If generated SQL includes an unsupported pattern,
the command reports an error instead of executing that SQL.

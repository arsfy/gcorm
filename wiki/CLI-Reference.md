# CLI Reference

The GCORM CLI is `gco`.

```text
gco <command> [flags]
```

Global-style flags accepted by many commands:

```text
--schema <path>    Path to a schema directory or file
--config <path>    Path to gco.config.yaml or gco.config.yml
```

## gco init

Initialize a schema file.

```sh
gco init
gco init --yes --provider postgresql
```

Flags:

- `--provider <postgresql|mysql|sqlite>`
- `--schema-file <path>`
- `--env <name>`
- `--output <dir>`
- `--package <name>`
- `--yes`
- `--force`

Default values:

- Schema file: `schema/schema.gcorm`
- Environment variable: `DATABASE_URL`
- Output directory: `./gen`
- Package: `db`
- Non-interactive provider: `postgresql`

## gco validate

Parse, compile, and validate schema files.

```sh
gco validate
gco validate --schema schema
gco validate --config gco.config.yaml
```

## gco fmt

Format schema files. `--schema` discovers a project recursively. A positional
directory selects its immediate `.gcorm` files. Use `--check` to detect changes
without writing. SQL references stay in the schema and the referenced files
are left untouched.

```sh
gco fmt
gco fmt --schema schema
gco fmt --schema schema --check
```

## gco generate

Generate Go client code from schema files.

```sh
gco generate
gco generate --schema schema
gco generate --config gco.config.yaml
gco generate --dry-run
```

Flags:

- `--schema <path>`
- `--config <path>`
- `--output <path>`
- `--dry-run`

## gco db push

Push schema changes directly to a database.

```sh
gco db push --schema schema --dry-run
gco db push --schema schema
gco db push --url "$DATABASE_URL"
gco db push --force
```

Flags:

- `--schema <path>`
- `--config <path>`
- `--url <connection-url>`
- `--dry-run` previews the live plan without applying changes or running seeds.
- `--force` allows reviewed risky operations, including a risky preview.
- `--adopt-function <LogicalName>` approves an equivalent external PostgreSQL function.
- `--adopt-trigger <Model.trigger>` approves a matching shared trigger binding.

Repeat adoption flags for multiple objects. `--force` never substitutes for
explicit adoption. Unknown flags, empty values and duplicate scalar flags
on database commands produce errors before execution.

Supported providers:

- `postgresql`
- `mysql`
- `sqlite`

See [DB Push](DB-Push.md).

## gco migrate diff

Create migration files from a schema diff.

```sh
gco migrate diff --name init
gco migrate diff --name add_posts --schema schema --dir migrations
```

Flags:

- `--name <name>`
- `--dir <path>`
- `--schema <path>`
- `--config <path>`

Generated files:

- `up.sql`
- `down.sql`
- `manifest.json`

## gco migrate init-sql

Generate full initialization SQL from the current schema without creating a
migration directory.

```sh
gco migrate init-sql --schema schema --output init.sql
gco migrate init-sql --schema schema > init.sql
```

Flags:

- `--schema <path>`
- `--config <path>`
- `--output <path>`, `-o <path>`

## gco migrate dev

Create a development migration using the same diff path as `migrate diff`.

```sh
gco migrate dev --name add_posts
```

With a connection the command deploys pending migrations. Use `migrate diff`
when you only want files.

## gco migrate deploy

Run pending migrations against the configured database.

```sh
gco migrate deploy --dir migrations --provider postgresql --url "$DATABASE_URL"
```

Use `--schema` or `--config` to discover the datasource. An explicit
`--url` lets Deploy run with migration files alone. Without a connection
this command can only list directories. Review generated SQL before
deployment, including seed statements and enum transaction boundaries.

## gco migrate status

```sh
gco migrate status --dir migrations --provider postgresql --url "$DATABASE_URL"
```

Compare local migrations and checksums with the database history. The
command requires a connection and can initialize history metadata.

## gco migrate resolve

Record a verified repair to migration history. Choose one action.
Neither action executes a rollback script. Supply a URL or datasource
to persist the resolution. See [Migrations](Migrations.md#resolve-command).

```sh
gco migrate resolve --applied 20260101_120000_init
gco migrate resolve --rolled-back 20260101_120000_init
```

## gco introspect

Generate a schema file from an existing database.

```sh
gco introspect --url "$DATABASE_URL"
gco introspect --url "$DATABASE_URL" --provider postgresql --schema schema --output review
```

The command writes `schema.gcorm` to the output directory and refuses to write
it if the generated text does not compile. It includes managed trigger
declarations. `--schema` supplies prior ownership, logical names and SQL
sources. The exporter can retain referenced files and explicit seeds.
A bare database cannot reconstruct seed intent. Use a fresh output
directory and read [Reverse export](DB-Push.md#reverse-export).

The generated schema keeps:

- column types, including `Bytes`, `Json`, `UUID`, list columns (`String[]`)
  and native types such as `@db.VarChar(20)`, `@db.Decimal(10, 2)` and
  `@db.Timestamp(6)`;
- database enum types as `enum` blocks, with `@map`/`@@map` when a database
  name is not a valid schema identifier (`'in progress'` becomes
  `in_progress @map("in progress")`);
- defaults as functions (`autoincrement()`, `uuid()`, `now()`,
  `dbgenerated("...")`) and string defaults as quoted literals, so
  `DEFAULT 'now()'` stays `@default("now()")`;
- generated columns as `@default(dbgenerated("expr"))` preceded by a comment
  marking them read-only;
- one relation field per foreign key plus back-relation fields on the
  referenced model; several foreign keys to the same table are named after
  their columns (`author_id` -> `author`, back-relation `posts_author`);
- `@@index` sort, nulls, operator class and collation options.
- Named partial unique indexes on PostgreSQL and SQLite.
- PostgreSQL identity modes, supported checks and registered functions.
  PostgreSQL indexes with unrepresentable definitions are protected as
  external. Review warnings before using the exported schema.

Nullable PostgreSQL array columns are emitted as non-null lists because a
schema type cannot be both a list and optional.

## gco version

Print the local CLI version.

```sh
gco version
```

## gco upgrade

Upgrade the CLI when it was installed by `go install`.

```sh
gco upgrade
```

Manual release binary installs must be updated manually from GitHub Releases.

## gco help

Print command help.

```sh
gco help
gco --help
gco -h
```

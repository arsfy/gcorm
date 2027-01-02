# CLI Reference

```text
gco <command> [flags]
```

Database commands (`db push`, `migrate *`, `introspect`) reject unknown flags,
empty flag values, and duplicate scalar flags before connecting.

## Schema Commands

### `gco init`

Initialize a starter `.gcorm` schema interactively or non-interactively.

```sh
gco init
gco init --yes --provider postgresql --schema-file schema/schema.gcorm --output ./gen --package db
```

| Flag | Default | Description |
| --- | --- | --- |
| `--provider` | `postgresql` | `postgresql`, `mysql`, or `sqlite` |
| `--schema-file` | `schema/schema.gcorm` | Target schema file path |
| `--env` | `DATABASE_URL` | Environment variable used in `url = env(...)` |
| `--output` | `./gen` | Generated Go code output directory |
| `--package` | `db` | Generated package base name |
| `--yes` | `false` | Skip prompts and accept defaults |
| `--force` | `false` | Overwrite an existing schema file |

### `gco validate`

Parse, compile, and validate `.gcorm` files and referenced `sqlFile()` sources.

```sh
gco validate [--schema <path>] [--config <path>]
```

### `gco fmt`

Format `.gcorm` files in place (or verify with `--check`). `--schema` discovers
a schema root recursively; positional directories format immediate `.gcorm`
files. Referenced `.sql` files are never modified. Does not accept `--config`.

```sh
gco fmt [--schema <path>] [--check] [files-or-dirs...]
```

### `gco generate`

Generate Go `client`, `query`, and `model` packages.

```sh
gco generate [--schema <path>] [--config <path>] [--output <dir>] [--dry-run]
```

## Database Commands

### `gco db push`

Introspect a live database, compute the diff, and apply DDL directly. See
[DB Push](DB-Push.md).

```sh
gco db push --schema schema --dry-run
gco db push --schema schema --url "$DATABASE_URL"
gco db push --schema schema --force
```

| Flag | Description |
| --- | --- |
| `--schema <path>` | Schema directory or file |
| `--config <path>` | Config file (`gco.config.yaml` / `.yml`) |
| `--url <dsn>` | Override datasource URL |
| `--dry-run` | Preview SQL, ownership changes, and seeds without writing |
| `--force` | Approve destructive/review-required changes (can combine with `--dry-run`) |
| `--adopt-function <LogicalName>` | Repeatable. Approve adopting an equivalent PostgreSQL function |
| `--adopt-trigger <Model.trigger>` | Repeatable. Approve adopting an equivalent PostgreSQL trigger |

`--force` never substitutes for `--adopt-function` or `--adopt-trigger`.

### `gco introspect`

Export a live database catalog to a directory or `.gcorm` file and verify that the
exported schema compiles. Does not accept `--config`. See
[Reverse export](DB-Push.md#reverse-export).

```sh
gco introspect --url "$DATABASE_URL" [--provider <p>] [--schema <path>] [--output <path>]
```

| Flag | Default | Description |
| --- | --- | --- |
| `--url <dsn>` | *(required)* | Database connection string |
| `--provider <p>` | auto-detected | `postgresql`, `mysql`, or `sqlite` |
| `--schema <path>` | — | Prior project supplying logical names, `@@unmanagedIndex`, `sqlFile()`, and `seed` definitions |
| `--output <path>` | `schema` | Directory (writes `schema.gcorm`) or explicit `.gcorm` file. Existing schema files are replaced. |

**Preserved catalog features:** scalar/native types (`@db.*`), arrays, enums
with `@map`/`@@map`, defaults (`autoincrement()`, `uuid()`, `now()`,
`dbgenerated(...)`, quoted strings), read-only generated columns, relations +
back-relations, index options (`sort`, `nulls`, `opclass`, `collate`), named
partial unique indexes (PostgreSQL/SQLite), PostgreSQL identity modes, local
`@@check` constraints, and managed triggers/functions. Unrepresentable
PostgreSQL indexes export as `@@unmanagedIndex` with a warning; unrepresentable
key constraints (`DEFERRABLE`, `NULLS NOT DISTINCT`, `INCLUDE`) refuse export
to prevent silent constraint loss. Nullable PostgreSQL arrays export as
non-null lists with a warning.

## Migration Commands

See [Migrations](Migrations.md) for lifecycle details.

### `gco migrate diff`

Generate a timestamped migration directory (`up.sql`, `down.sql`, `manifest.json`).

```sh
gco migrate diff --name <desc> [--dir <path>] [--schema <path>] [--config <path>]
```

### `gco migrate init-sql`

Emit complete initialization SQL for an empty database (stdout if `--output`
is omitted).

```sh
gco migrate init-sql [--schema <path>] [--config <path>] [--output <path> | -o <path>]
```

### `gco migrate dev`

Generate a diff and deploy pending migrations if a connection URL is available.

```sh
gco migrate dev --name <desc> [--dir <path>] [--schema <path>] [--config <path>] [--url <dsn>] [--provider <p>]
```

### `gco migrate deploy`

Apply pending `up.sql` files and record checksums in `__gco_migrations`. With
an explicit `--url`, deploys from the migration directory alone (without
requiring source `.gcorm`/`.sql` files). Without a connection, lists local
migrations only.

```sh
gco migrate deploy [--dir <path>] [--schema <path>] [--config <path>] [--url <dsn>] [--provider <p>]
```

### `gco migrate status`

Compare local migration directories and checksums with database history
(requires a connection).

```sh
gco migrate status [--dir <path>] [--schema <path>] [--config <path>] [--url <dsn>] [--provider <p>]
```

### `gco migrate resolve`

Update `__gco_migrations` history after a manual repair (never executes SQL
scripts). Pass exactly one of `--applied` or `--rolled-back`.

```sh
gco migrate resolve (--applied <id> | --rolled-back <id>) [--dir <path>] [--schema <path>] [--config <path>] [--url <dsn>] [--provider <p>]
```

## Utility Commands

- `gco version` — Print the local CLI version.
- `gco upgrade` — Upgrade a `go install` binary to the latest GitHub release
  (see [Release and Upgrade](Release-and-Upgrade.md)).
- `gco help` / `gco --help` / `gco -h` — Show usage help.

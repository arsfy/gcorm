# GCORM

[![CI](https://img.shields.io/github/actions/workflow/status/arsfy/gcorm/ci.yml?branch=main&style=flat-square&label=CI)](https://github.com/arsfy/gcorm/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/arsfy/gcorm?style=flat-square&label=Release)](https://github.com/arsfy/gcorm/releases/latest)
![Golang](https://img.shields.io/badge/-Golang%201.26-00acd7?style=flat-square&logo=go&logoColor=white)

**A high-performance, schema-first ORM for Go with near-handwritten SQL performance.**

GCORM combines a Prisma-like schema language with generated, type-safe
Go clients, efficient query builders, and integrated database tooling
for PostgreSQL, MySQL, and SQLite.

- **High performance** — Generated queries with low allocation overhead
  and performance close to handwritten SQL.
- **Compile-time safety** — Type-safe queries, mutations, relationships,
  and aggregations.
- **Reflection-free CRUD** — Dedicated generated code for query
  construction and row scanning.
- **Efficient relationships** — Batched eager loading, per-parent limits,
  and grouped counts to avoid N+1 queries.
- **Integrated tooling** — Schema validation, migrations, introspection,
  and database synchronization.

| Benchmark | **GCORM** | GORM | Bun | sqlx | Raw SQL | vs. GORM |
|---|---:|---:|---:|---:|---:|---:|
| Read 100 rows ↓ | **228 µs** | 307 µs | 592 µs | 283 µs | 271 µs | 🟢 −25.7% |
| Read 1,000 rows ↓ | **620 µs** | 990 µs | 945 µs | 767 µs | 669 µs | 🟢 −37.4% |
| Eager load 100 × 10 ↓ | **1.18 ms** | 1.64 ms | 1.27 ms | 1.13 ms | 1.01 ms | 🟢 −28.4% |
| Bulk insert 1,000 rows ↓ | **15.49 ms** | 16.06 ms | 14.96 ms | 15.98 ms | 15.59 ms | 🟢 −3.5% |
| Mixed throughput ↑ | **13,215** | 12,110 | 7,510 | 12,773 | 12,364 | 🟢 +9.1% |
| P99 latency ↓ | **2.40 ms** | 2.58 ms | 3.16 ms | 2.72 ms | 2.80 ms | 🟢 −7.0% |

↑ Higher is better · ↓ Lower is better

Mixed workload: 8 concurrent workers, 80% reads and 20% upserts. Throughput measured in ops/s. All implementations use the same pgx driver. ([PG Benchmark 29/12/2026](./BENCHMARK.md))

## Features

- Schema-first data modeling with `.gcorm` files
- Generated Go model structs and query helpers
- Type-safe CRUD builders for create, find, update, delete, bulk insert, upsert,
  aggregate, and group-by operations
- Parameterized SQL generation for normal user-provided values
- PostgreSQL, MySQL, and SQLite dialect support
- Named partial unique indexes on PostgreSQL and SQLite
- PostgreSQL checks, identity modes, external index protection, SQL files,
  managed functions, shared triggers and initialization seeds
- Migration diff generation with `up.sql`, `down.sql`, and manifest files
- Development utilities: `init`, `generate`, `fmt`, `validate`, `introspect`,
  `migrate`, and `db push`
- Raw SQL escape hatches when you need full control

## Docs

For full documentation, examples, and guides, visit the [GCORM Wiki](https://github.com/arsfy/gcorm/wiki).

## Requirements

- Go 1.26 or newer, matching this repository's `go.mod`
- A SQL driver for your database in your application, for example `pgx`,
  `go-sql-driver/mysql`, or `modernc.org/sqlite`

## Installation

Install the CLI with:

```sh
go install github.com/arsfy/gcorm/cmd/gco@latest
```

Or run it from a checkout:

```sh
go run ./cmd/gco help
```

Or upgrade:

```sh
gco upgrade
```

## Quick Start

Create a schema file, for example `schema/schema.gcorm`:

```gcorm
datasource db {
  provider = "postgresql"
  url      = env("DATABASE_URL")
}

generator client {
  provider = "gco-go"
  output   = "./gen"
  package  = "db"
}

model User {
  id        String   @id @default(uuid())
  email     String   @unique
  name      String?
  posts     Post[]
  createdAt DateTime @default(now())

  @@map("users")
}

model Post {
  id        String   @id @default(uuid())
  title     String
  content   String?
  published Boolean  @default(false)
  authorId  String
  author    User     @relation(fields: [authorId], references: [id])

  @@index([authorId])
}
```

Generate the Go client:

```sh
gco generate --schema schema
```

By default, `gco generate` emits all APIs in the standard layout. To reduce
generated code size, select only the features you need in the `generator` block
and regenerate:

```gcorm
generator client {
  provider    = "gco-go"
  output      = "./gen"
  features    = ["crud", "bulk", "relations", "upsert", "locking", "raw"]
  splitClient = true
}
```

| Feature | Generated operations |
| --- | --- |
| `crud` *(required in an explicit list)* | Typed queries, single- and multi-row updates/deletes, `Create`, `Count`, and transactions |
| `bulk` | `BulkCreate` and `CreateMany` |
| `relations` | `Fetch` and `Include` |
| `upsert` | `UpsertOne`, `UpsertOneExec`, `UpsertOneIf`, and excluded-column helpers |
| `locking` | `ForUpdate`, `NoWait`, and `SkipLocked` |
| `raw` | `Raw`, `RawScan`, `RawRows`, and `RawExec` |
| `aggregate` | `Aggregate` and `AggregateWhere` |
| `groupBy` | `GroupBy` and `GroupByWhere` (including aggregate options), plus `ScanGroupCounts` |

- **`features`:** an explicit list omits unlisted operations (use
  `features = ["crud"]` for a minimal client). Feature selection applies at
  generation time; runtime dialect overrides and database-specific limits still
  apply.
- **`splitClient`:** independent option defaulting to `false`. Setting it to
  `true` writes each model's actions to a separate `client/<model>_actions.go`
  file in the same package, and `gco generate` removes stale generated files on
  regeneration.

Use the generated packages:

```go
package main

import (
	"context"
	"database/sql"
	"os"

	_ "github.com/jackc/pgx/v5/stdlib"

	"your-module/gen/client"
	"your-module/gen/query"
)

func main() {
	ctx := context.Background()

	db, err := sql.Open("pgx", os.Getenv("DATABASE_URL"))
	if err != nil {
		panic(err)
	}
	defer db.Close()

	c := client.New(db, client.WithDialect("postgresql"))
	defer c.Close()

	users, err := c.User.Query().
		Where(query.User.Email.Contains("@example.com")).
		OrderBy(query.User.CreatedAt.Desc()).
		Take(20).
		Do(ctx)
	if err != nil {
		panic(err)
	}

	_ = users
}
```

## CLI

```text
Usage:
  gco <command> [flags]

Commands:
  init         Initialize a new GCORM schema interactively
  generate     Generate Go client code from schema
  fmt          Format schema files
  validate     Validate schema files
  introspect   Generate schema from existing database
  migrate      Manage database migrations
    diff       Generate migration from schema diff
    init-sql   Generate full initialization SQL from schema
    dev        Apply migrations in development mode
    deploy     Apply migrations in production mode
    status     Show migration status
    resolve    Resolve migration state
  db push      Push schema changes directly to database
    --dry-run                        Preview changes without applying them
    --force                          Allow destructive changes
    --adopt-function <Name>          Adopt an equivalent PostgreSQL function
    --adopt-trigger <Model.trigger>  Adopt an equivalent PostgreSQL trigger
  version      Print version information
  upgrade      Upgrade gco when installed with go install
  help         Show this help message

Flags:
  --schema <path>    Path to schema directory or file
  --config <path>    Path to configuration file
```

`gco upgrade` checks GitHub releases and upgrades with the concrete latest
release tag:

```sh
go install github.com/arsfy/gcorm/cmd/gco@va.b.c
```

The upgrade command is limited to binaries installed with `go install`. If GCORM
was installed manually from a release archive, download and replace the binary
from GitHub Releases instead.

## Configuration

GCORM looks for `gco.config.yaml` or `gco.config.yml` in the current directory
and parent directories. You can also pass `--config` or set `GCO_CONFIG`.

Example:

```yaml
schemaRoots:
  - schema
migrationDir: migrations
format:
  indentWidth: 2
```

If no config is present, GCORM discovers schema files from `schema/`, `prisma/`,
or the current directory.

## Schema management

Check the [provider matrix](wiki/Schema-Guide.md#support-by-provider) before
choosing declarations. For a live database, begin with a preview.

```sh
gco validate --schema schema
gco db push --schema schema --dry-run
```

Review [existing project adoption](wiki/DB-Push.md#adopting-an-existing-postgresql-project)
before transferring ownership. [Embedded Push](wiki/Embedded-DB-Push.md)
uses the same schema and SQL files. PostgreSQL `Idempotent` seeds run
even when there is no structural change.

## Migrations

Create a migration from the current schema:

```sh
gco migrate diff --name init --schema schema
```

The diff command creates a timestamped directory under `migrations/` containing:

- `up.sql`
- `down.sql`
- `manifest.json`

Generate full initialization SQL for an empty database:

```sh
gco migrate init-sql --schema schema --output init.sql
```

Development and deployment helpers are available:

```sh
gco migrate dev --name add_posts --schema schema
gco migrate status --dir migrations --url "$DATABASE_URL"
gco migrate deploy --dir migrations --url "$DATABASE_URL"
gco migrate resolve --applied <migration_id>
```

With a configured connection, `dev` and `deploy` apply pending migrations.
Review [the generated SQL](wiki/Migrations.md) first, especially seed data,
destructive changes and SQLite rebuilds.

## Query Examples

Create a row:

```go
user, err := c.User.Create().
	Set(
		query.User.Email.Set("ada@example.com"),
		query.User.Name.Set("Ada"),
	).
	Do(ctx)
```

Find rows:

```go
users, err := c.User.Query().
	Where(
		query.User.Email.Contains("@example.com"),
		query.User.Name.StartsWith("A"),
	).
	OrderBy(query.User.CreatedAt.Desc()).
	Take(50).
	Do(ctx)
```

Update rows:

```go
updated, err := c.User.Update().
	Where(query.User.Email.Equals("ada@example.com")).
	Set(query.User.Name.Set("Ada Lovelace")).
	Do(ctx)
```

Delete rows:

```go
deleted, err := c.User.Delete().
	Where(query.User.Email.Equals("ada@example.com")).
	Do(ctx)
```

Bulk insert (fields with a database default are pointers; `nil` uses the
column `DEFAULT`):

```go
published := true
count, err := c.Post.BulkCreate([]query.PostCreateInput{
	{Title: "First", Published: &published, AuthorId: "u1"},
	{Title: "Second", AuthorId: "u1"},
}).BatchSize(500).Do(ctx)
```

Raw SQL:

```go
rows, err := client.Raw[model.Post](
	ctx,
	c,
	"SELECT id, title, published, author_id FROM posts WHERE author_id = $1",
	"u1",
)
```

## Security Notes

Normal values passed through generated query helpers are sent as SQL parameters.
For example, `Equals`, `In`, `Contains`, `StartsWith`, `EndsWith`, and `Set`
do not concatenate user-provided values into SQL text.

String search helpers escape SQL `LIKE` wildcards so user input such as `%` and
`_` is treated as literal text by default.

Raw SQL APIs and manually constructed clause structs are escape hatches. Treat
them as trusted-code APIs and do not pass untrusted strings as SQL fragments,
column names, operators, or function names.

## Testing

Run the test suite:

```sh
go test ./...
```

Run runtime query-builder benchmarks:

```sh
go test ./pkg/runtime/sqlbuilder -bench=. -benchmem -run=^$
```

Run generated-client runtime benchmarks:

```sh
GCO_RUN_GENERATED_BENCH=1 go test -v ./pkg/codegen/golang \
  -run '^TestGeneratedClientThroughputBenchmarks$' -count=1
```

Check generated source size budgets and benchmark generated-client builds
(keeps the standard-library cache warm and reports generated source bytes and
linked binary size; run on an idle machine for comparisons):

```sh
go test ./pkg/codegen/golang -v -run '^TestCodegen(BloatThreshold|SizeBudgets)$'
GCO_RUN_BUILD_BENCH=1 go test ./pkg/codegen/golang -run '^$' -bench '^BenchmarkGeneratedBuild$' -benchtime=1x -count=3
```

## Release Builds

Release archive builds can inject the CLI version with Go linker flags:

```sh
go build -ldflags "-X main.Version=v0.1.0" ./cmd/gco
```

When installed with `go install github.com/arsfy/gcorm/cmd/gco@v0.1.0`, GCORM
uses Go build metadata to report the module version and allows `gco upgrade` to
upgrade the CLI through `go install`. Manually downloaded binaries should be
upgraded manually from GitHub Releases.

## Project Layout

```text
cmd/gco                    CLI entry point
pkg/schema                 Parser, formatter, validator, resolver, compiler
pkg/codegen/golang         Go client generator
pkg/runtime                Runtime interfaces, dialects, SQL builder, errors
pkg/tooling                CLI tooling for generate, migrate, db push, fmt
examples                   Example schemas and usage
testdata                   Schema fixtures
```

## License

GCORM is licensed under the MIT License. See [LICENSE](LICENSE).

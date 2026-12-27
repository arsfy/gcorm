# GCORM Wiki

GCORM is a schema-first ORM toolkit for Go. Define models, indexes, and
PostgreSQL objects in `.gcorm` files, generate Go `client`/`query`/`model`
packages for `database/sql`, and synchronize databases via migrations or
`db push`.

Supported databases: **PostgreSQL**, **MySQL**, and **SQLite** (see the
[provider matrix](Schema-Guide.md#support-by-provider)).

## Documentation Map

**Getting Started**
1. [Installation](Installation.md) — Go requirements, `gco` CLI, and SQL drivers
2. [Quick Start](Quick-Start.md) — First schema, generated client, and query
3. [Configuration](Configuration.md) — `gco.config.yaml` and schema discovery

**Schema & Code Generation**
4. [Schema Guide](Schema-Guide.md) — Models, types, indexes, checks, functions, seeds
5. [Database Triggers](Triggers.md) — Inline and shared PostgreSQL triggers
6. [Generated Client](Generated-Client.md) — Setup, structs, transactions, error handling
7. [Querying](Querying.md) — Type-safe CRUD, upsert, bulk create, aggregates, raw SQL

**Database Workflows**
8. [DB Push](DB-Push.md) — Direct live sync, dry-run, external ownership, adoption
9. [Embedded DB Push](Embedded-DB-Push.md) — Go `dbpush.Push` with `embed.FS`
10. [Migrations](Migrations.md) — Versioned `up.sql`/`down.sql` diffs and deploys

**Operations & Reference**
11. [CLI Reference](CLI-Reference.md) — Every `gco` command and flag
12. [Security](Security.md) — SQL injection boundaries and DDL trust model
13. [Performance](Performance.md) — Workload numbers, tuning guidance, and [detailed ORM benchmarks](ORM-Benchmarks.md)
14. [Troubleshooting](Troubleshooting.md) — Common errors and PostgreSQL diagnostics
15. [Release and Upgrade](Release-and-Upgrade.md) — Upgrading projects and CLI binaries

## Core Workflow

```sh
gco init
gco validate
gco fmt
gco generate
gco db push --dry-run
gco db push
```

## Choosing DB Push vs Migrations

| Need | Recommended Workflow |
| --- | --- |
| Local dev, test DBs, disposable previews | [DB Push](DB-Push.md) (`gco db push`) |
| Single-binary self-hosted / tenant bootstrap | [Embedded DB Push](Embedded-DB-Push.md) (`dbpush.Push`) |
| Audited SQL history, multi-version rollouts, custom backfills | [Migrations](Migrations.md) (`gco migrate diff` / `deploy`) |

> **Project Status:** GCORM is early-stage software. Always review generated SQL
> before applying changes to important databases—especially table/column drops,
> type conversions, and SQLite table rebuilds.

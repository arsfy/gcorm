# Embedded DB Push

Embedded DB Push lets a production binary apply a trusted `.gcorm` schema
without installing the `gco` CLI on the target machine. Embed schema files with
Go's `embed` package and call `dbpush.Push` from an explicit migrator command,
job, or administrative startup path.

## When To Use It

Good fit:

- First-time initialization of an empty production database.
- Self-hosted deployments where shipping one binary is simpler than installing
  a separate CLI.
- Internal tools or controlled environments where direct schema synchronization
  is acceptable.
- Tenant/database bootstrap workflows.

Use reviewed SQL migrations instead when:

- Every production change must be reviewed as a stable SQL file.
- You need custom data backfills.
- Multiple application versions run at the same time during deploys.
- Destructive schema changes need a manual rollout plan.

## Embed Schema Files

Keep production credentials out of `.gcorm` files. Prefer `env()` in the
datasource block:

```gcorm
datasource db {
  provider = "postgresql"
  url      = env("DATABASE_URL")
}
```

Embed the entire trusted schema directory so nested `.gcorm` files and
every referenced SQL file travel together. Keep `SchemaRoot` set to the
directory inside the embedded filesystem. With a narrower embed pattern,
include `schema/functions/*.sql` and `schema/seeds/*.sql` explicitly if the
project uses them. Missing files fail compilation before any DDL.

```go
package main

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"os"

	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/arsfy/gcorm/pkg/tooling/dbpush"
)

//go:embed schema
var schemaFS embed.FS

func main() {
	ctx := context.Background()
	dsn := os.Getenv("DATABASE_URL")

	db, err := sql.Open("pgx", dsn)
	if err != nil {
		panic(err)
	}
	defer db.Close()

	result, err := dbpush.Push(ctx, db, dbpush.Options{
		SchemaFS:         schemaFS,
		SchemaRoot:       "schema",
		DatabaseURL:      dsn,
		AllowDestructive: false,
	})
	if err != nil {
		panic(err)
	}

	fmt.Printf("db push: models=%d changes=%d hash=%s noop=%v\n",
		result.ModelCount, result.ChangeCount, result.SchemaHash, result.Noop)
	for _, warning := range result.Warnings {
		fmt.Fprintln(os.Stderr, warning)
	}
	for _, seed := range result.AppliedSeeds {
		fmt.Printf("applied seed %s (%s) %s\n", seed.ID, seed.Mode, seed.Checksum)
	}
}
```

For MySQL or SQLite, open the database with the matching `database/sql` driver
and import that driver in the migrator binary.

## First Initialization

When the database has no user tables, `dbpush.Push` introspects an empty schema,
diffs it against the embedded `.gcorm` schema, and applies the full set of
`CREATE TABLE`, index, unique constraint, and foreign key statements that the
DDL generator supports.

This is equivalent to synchronizing from an empty database to the target schema.
It does not require a migration directory.

## Subsequent Schema Changes

On every run, `dbpush.Push`:

1. Compiles the embedded `.gcorm` files.
2. Resolves the connection URL from `Options.DatabaseURL` or the schema
   datasource.
3. Introspects the live database.
4. Computes a diff from the live database to the target schema.
5. Refuses destructive or review-required changes unless
   `AllowDestructive` is true.
6. Executes supported SQL. PostgreSQL and SQLite use a transaction.
   PostgreSQL commits new enum values in a separate locked transaction first,
   then plans and applies the rest; `Result.AppliedStatements` lists both
   parts.
7. Persists approved ownership changes and executes planned PostgreSQL seeds.
8. Records a row in `__gco_schema_pushes`.

For MySQL, DDL statements are not atomic. MySQL implicitly commits most DDL, so
a multi-statement push can partially apply if a later statement fails. In that
case, inspect the database state and rerun `Push` or repair it manually before
continuing the deployment. On MySQL execution failures, `Push` may return both
an error and a non-nil `Result`; check `Result.AppliedStatements` to see which
user DDL statements completed before the error.

## Results and initialization

`Noop` and `ChangeCount` describe the structural diff. A successful
`Noop=true` can still record an index handoff, adopt a function, run a seed
and append an audit row. Check the individual result fields.

| Result fields | What to inspect |
| --- | --- |
| `Statements` and `AppliedStatements` | Structural plan and completed SQL, including any function definitions |
| `PlannedIndexOwnership` and `AppliedIndexOwnership` | Resolved schema, table, index and `Protected` flag for each handoff |
| `PlannedAdoptions` and `AppliedAdoptions` | Logical names approved for ownership transfer |
| `PlannedSeeds` and `AppliedSeeds` | ID, mode and checksum, with DML omitted |
| `Warnings` | Missing external indexes and preserved unsupported definitions |

Use `Options.AdoptFunctions` and `Options.AdoptTriggers` only for a reviewed
handoff. Populate them with logical names such as `[]string{"InboxSourceChange"}`
and `[]string{"Comment.inbox_comment"}`. The declarations and actual
definitions must agree. Live introspection is required. See
[the upgrade procedure](DB-Push.md#adopting-an-existing-postgresql-project).

The caller supplies an open `*sql.DB`. `DatabaseURL` supplies connection
metadata for planning and namespace resolution. Make sure both refer to
the same database and use the correct default schema. Rebuild the migrator
when referenced SQL changes. The schema hash includes its exact bytes and
logical path.

## Metadata tables

Successful pushes create and write to `__gco_schema_pushes`. The table stores:

- Schema hash.
- Provider.
- Model count.
- Change count.
- Applied time.
- GCORM tool version.

PostgreSQL also uses the following tables in the default namespace when
the corresponding features are used.

- `__gco_unmanaged_indexes` remembers external index protection across Push calls.
- `__gco_objects` identifies managed functions and shared trigger bindings
  by name, signature and OID, and stores their dependency metadata and digest.
- `__gco_seeds` stores successful `Once` IDs, checksums and application times.
  A project with only `Idempotent` seeds needs no seed table.

These names, `__gco_schema_pushes` and the migration history table
`__gco_migrations` are reserved on PostgreSQL and excluded from model
introspection. Preserve their data during backups. After a restore or manual
object recreation, review changed OIDs before approving adoption again.

The metadata table is for audit and visibility. Live database introspection is
still the source of truth for deciding what SQL to apply.

## Dry Run

Use `DryRun` to inspect the generated SQL statements without applying them:

```go
result, err := dbpush.Push(ctx, db, dbpush.Options{
	SchemaFS:    schemaFS,
	SchemaRoot:  "schema",
	DatabaseURL: os.Getenv("DATABASE_URL"),
	DryRun:      true,
})
```

`DryRun` does not create user tables and does not write `__gco_schema_pushes`.

For SQLite table rebuilds, `Result.Statements` shows the DDL that `Push` runs
inside its managed transaction. For a standalone rebuild script with its own
transaction and foreign-key check, use [migrate diff](Migrations.md#generate-a-migration).
By default it still introspects the live database so the plan reflects current
database state. On large databases, this can run catalog queries over tables,
columns, indexes, and foreign keys.

For an offline initialization plan on a project without `Once` seeds or
adoptions, combine `DryRun` with `SkipIntrospection`.

```go
result, err := dbpush.Push(ctx, nil, dbpush.Options{
	SchemaFS:          schemaFS,
	SchemaRoot:        "schema",
	DryRun:            true,
	SkipIntrospection: true,
})
```

`SkipIntrospection` requires `DryRun` and plans structural SQL from an
empty database. With `Once` seeds it still requires a database connection
to check the ledger. Dry runs never execute seed DML or persist ownership.
Use `AllowDestructive: true` together with `DryRun: true` to inspect a risky
plan after the default policy reports it. Review every statement before
using that permission on a real Push.

## Production Guidance

- Run embedded DB Push from one explicit migrator job or admin command, not
  from every web worker automatically.
- Locks are enabled by default. Use `DisableLock=true` only for single-process
  test workflows where external serialization is already guaranteed.
  PostgreSQL projects with seeds always take the transaction lock, including
  the history check and the final DML.
- Keep `AllowDestructive=false` by default.
- Treat MySQL push failures as potentially partial because MySQL DDL is not
  transactional.
- Use a separate database credential with DDL permissions for the migrator.
- Keep application runtime credentials more restrictive when possible.
- Back up important databases before applying schema changes.
- Use `gco migrate init-sql` or reviewed migrations when you need stable SQL
  artifacts for approval.

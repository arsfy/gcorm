# Embedded DB Push

Embed `.gcorm` files (and any referenced `.sql` files) in a Go binary with
`embed.FS` and call `dbpush.Push` from an explicit migrator command or startup
job—no `gco` CLI required on target hosts.

For schema sync behavior, external index ownership, and provider notes, see
[DB Push](DB-Push.md). For when to use SQL migrations instead, see
[Home](Home.md#choosing-db-push-vs-migrations).

## Embedding & Calling `dbpush.Push`

Embed the entire schema directory so nested `.gcorm` files and referenced
`sqlFile()` paths travel together. If you use narrow patterns, include
`schema/functions/*.sql` and `schema/seeds/*.sql` explicitly—missing files fail
compilation before any DDL runs.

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

	res, err := dbpush.Push(ctx, db, dbpush.Options{
		SchemaFS:         schemaFS,
		SchemaRoot:       "schema",
		DatabaseURL:      dsn, // used for namespace & metadata resolution
		AllowDestructive: false,
	})
	if err != nil {
		panic(err)
	}

	fmt.Printf("models=%d changes=%d hash=%s noop=%v\n",
		res.ModelCount, res.ChangeCount, res.SchemaHash, res.Noop)
	for _, w := range res.Warnings {
		fmt.Fprintln(os.Stderr, w)
	}
	for _, s := range res.AppliedSeeds {
		fmt.Printf("applied seed %s (%s) %s\n", s.ID, s.Mode, s.Checksum)
	}
}
```

Ensure `db` and `Options.DatabaseURL` target the same database and default
schema. Rebuild the binary whenever any referenced `.sql` file changes (its
path and bytes are included in `SchemaHash`).

> **MySQL note:** MySQL DDL is non-transactional. On failure, `Push` may return
> both an error and a non-nil `*Result`; inspect `Result.AppliedStatements` to
> see which statements already committed.

## Results and initialization

`Noop` and `ChangeCount` reflect **structural** changes only. Even when
`Noop == true`, a push can still record index handoffs, adopt objects, execute
`Idempotent` seeds, and write an audit row.

| `Result` Field(s) | Contents |
| --- | --- |
| `Statements`, `AppliedStatements` | Planned and executed DDL (including two-phase PostgreSQL enum commits) |
| `PlannedIndexOwnership`, `AppliedIndexOwnership` | Resolved `(Schema, Table, Index, Protected)` handoffs |
| `PlannedAdoptions`, `AppliedAdoptions` | Logical names approved for ownership transfer |
| `PlannedSeeds`, `AppliedSeeds` | Seed `ID`, `Mode`, and `Checksum` (never prints raw DML) |
| `Warnings` | Missing external indexes and preserved unsupported catalog objects |

For reviewed adoption of existing PostgreSQL objects, set
`Options.AdoptFunctions` (e.g. `[]string{"InboxSourceChange"}`) and
`Options.AdoptTriggers` (e.g. `[]string{"Comment.inbox_comment"}`). Live
introspection is required; see
[Adopting an existing PostgreSQL project](DB-Push.md#adopting-an-existing-postgresql-project).

## Metadata tables

GCORM reserves these internal tables in the default namespace and excludes them
from model introspection:

| Table | Providers | Purpose |
| --- | --- | --- |
| `__gco_schema_pushes` | All | Audit log of every successful push (hash, provider, counts, version) |
| `__gco_migrations` | All | Applied migration history and checksums (`gco migrate`) |
| `__gco_unmanaged_indexes` | PostgreSQL | Persisted external index protection across Push and Migrate |
| `__gco_objects` | PostgreSQL | Registered functions and shared trigger bindings (OID, signature, digest) |
| `__gco_seeds` | PostgreSQL | Executed `Once` seed IDs and checksums (created only when `Once` seeds exist) |

Preserve these tables in backups. Live catalog introspection remains the source
of truth for diffing; if objects are recreated out-of-band with new OIDs,
review and re-approve adoption before pushing.

## Dry Run & Offline Preview

Preview against a live database without writing tables, metadata, or seed DML:

```go
res, err := dbpush.Push(ctx, db, dbpush.Options{
	SchemaFS:    schemaFS,
	SchemaRoot:  "schema",
	DatabaseURL: os.Getenv("DATABASE_URL"),
	DryRun:      true,
})
```

To plan initialization SQL from an empty database without connecting (valid for
projects without `Once` seeds or adoptions), combine `DryRun` with
`SkipIntrospection`:

```go
res, err := dbpush.Push(ctx, nil, dbpush.Options{
	SchemaFS:          schemaFS,
	SchemaRoot:        "schema",
	DryRun:            true,
	SkipIntrospection: true,
})
```

- `SkipIntrospection` requires `DryRun: true`; projects with `Once` seeds still
  require a database connection to verify seed history.
- Combine `DryRun: true` with `AllowDestructive: true` to inspect risky SQL
  before enabling it on a real push.
- For SQLite rebuilds, `Result.Statements` shows statements run inside Push's
  managed transaction; use `gco migrate diff` for standalone rebuild scripts.

## Production Checklist

- Run `dbpush.Push` from a single dedicated migrator job—not from concurrent
  app replicas at startup.
- Keep locking enabled (default). `DisableLock: true` is for isolated single-process
  tests only; PostgreSQL projects with seeds always acquire the advisory lock.
- Keep `AllowDestructive: false` by default.
- Use a dedicated migrator DB role with DDL privileges and a least-privilege
  runtime role for the application.
- Back up important databases before applying schema changes.

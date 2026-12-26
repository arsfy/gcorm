# Performance

GCORM's runtime path is designed to stay close to direct `database/sql` usage.
The generated CRUD code builds SQL strings, appends arguments, and scans rows
without reflection in normal model operations.

## Runtime Query Building

Generated query builders create:

- SQL text with dialect-specific placeholders.
- A `[]any` argument slice.
- Direct row scanning into generated model structs.

Normal CRUD operations do not use reflection for model scanning.

## Raw SQL Performance

`client.Raw[T]` supports custom projection structs and may use reflection to map
columns to fields. It is useful for complex SQL, reporting queries, and special
cases, but generated CRUD paths are better for hot code paths.

## Bulk Inserts

Use `BulkCreate` for large insert workloads:

```go
count, err := c.Event.BulkCreate(events).
	BatchSize(1000).
	Do(ctx)
```

Batch size should be tuned for your database, row width, network latency, and
driver limits. Common starting points are 500 to 1000 rows per batch.

Each statement stays within the bind-parameter limit (65535 parameters on
PostgreSQL/MySQL, 32766 on SQLite). Without `BatchSize` the client sends the
largest batches that fit, and an explicit `BatchSize` larger than the limit
allows is clamped, so very large inputs never fail with "too many parameters".

## Pagination

Offset pagination is easy:

```go
users, err := c.User.Query().
	OrderBy(query.User.CreatedAt.Desc()).
	Take(50).
	Skip(1000).
	Do(ctx)
```

For very deep pagination, prefer keyset pagination patterns where possible:

```go
users, err := c.User.Query().
	Where(query.User.CreatedAt.Lt(cursorTime)).
	OrderBy(query.User.CreatedAt.Desc()).
	Take(50).
	Do(ctx)
```

## Indexes

Add indexes in schema for common filters and ordering:

```gcorm
model Post {
  id        String   @id @default(uuid())
  authorId  String
  createdAt DateTime @default(now())

  @@index([authorId])
  @@index([createdAt])
}
```

Database performance still depends on query plans, index choice, and data
distribution. Use your database's `EXPLAIN` tools for slow queries.

## Benchmarks

Run runtime SQL builder benchmarks:

```sh
go test ./pkg/runtime/sqlbuilder -bench=. -benchmem -run=^$
```

Run generated-client runtime tests and benchmarks:

```sh
GCO_RUN_GENERATED_BENCH=1 go test -v ./pkg/codegen/golang \
  -run TestGeneratedClientBulkCreateAndRawRuntime -count=1
```

Run schema and code generation benchmarks:

```sh
go test -bench=. -benchmem ./pkg/schema/compiler/... ./pkg/codegen/golang/...
```

## Schema management benchmarks

The inbox fixture in `testdata/inbox` has ten models across two PostgreSQL
schemas, named checks, partial indexes, three functions, three shared
trigger bindings and one idempotent seed. Run the in-memory cases from
the module root. To include live Push, set `GCO_TEST_POSTGRES_URL` to an
isolated test database where schema creation and cleanup are permitted.

```sh
go test -run '^$' -bench '^(BenchmarkInbox|BenchmarkPostgresInboxPush)$' \
  -benchmem -benchtime=1s -count=3 ./pkg/tooling/dbpush
```

These are medians of three runs on an Apple M1 Pro, darwin/arm64, Go
1.27.5. The baseline used the same inbox features before the planner
optimization in `97e69ff`. The second run includes validation and ownership
hardening through `0ecb6c0`. The figures measure tooling work.

| In-memory operation | Earlier time | Later time | Earlier bytes/op | Later bytes/op | Allocations/op |
| --- | ---: | ---: | ---: | ---: | ---: |
| Load and compile MapFS | 109.17 µs | 107.95 µs | 135,643 | 137,446 | 827 → 843 |
| Compare unchanged schemas | 58.80 µs | 33.59 µs | 58,168 | 26,264 | 1,183 → 492 |
| Plan and render initial DDL | 78.91 µs | 55.68 µs | 125,112 | 81,798 | 1,258 → 902 |

The planner reuses static normalization data and avoids building maps for
absent objects. The unchanged diff used about 43% less time and 55% fewer
allocated bytes in this sample. The extra validation added a small amount
of compiler allocation. Run the benchmarks again on your workload.

The live cases used PostgreSQL 17.12 in local Docker through a warm
connection pool. Every iteration includes source compilation and live
catalog comparisons on an already provisioned database.

| Live operation | Median | Range across runs |
| --- | ---: | ---: |
| Dry run | 19.52 ms | 18.88–20.17 ms |
| Push with no seeds | 22.88 ms | 22.83–23.42 ms |
| Push with one idempotent seed | 23.26 ms | 23.16–24.09 ms |

The two real Push ranges overlap. This sample cannot isolate the incremental
seed cost. It also does not estimate cold startup, large-table validation,
network latency in production or query throughput. Catalog round trips and
transaction work dominate the measured local Push. PostgreSQL can use
temporary tables and rolled-back savepoints to compare expressions. Real
pushes write an audit row even without structural changes.

Measure index builds, check validation, lock waits and trigger write costs
on a realistic restore. Use an explicit migrator job to avoid several
workers competing for the same advisory lock. Scope managed schemas
deliberately. Measure MySQL and SQLite deployment times independently,
especially SQLite rebuilds and MySQL multi-statement DDL.

## Interpreting Results

Schema parsing and generation are offline developer operations. Runtime
performance matters most in generated query execution, database round trips,
indexes, and result scanning.

For application tuning:

- Measure with production-like data volume.
- Benchmark through the real driver and database.
- Watch allocation counts in hot loops.
- Prefer bulk APIs for batch writes.
- Keep transaction scopes short.


# Performance

Generated clients execute parameterized SQL and scan rows into typed structs
with **no reflection** on normal CRUD paths. On an Apple M1 Pro with local
databases, primary-key reads take **~629 ns** of client overhead, and mixed
8-worker workloads sustain **~9.8k–39.1k ops/s** depending on the engine.

[Database Workloads](#database-workloads) · [Client Overhead](#client-overhead) · [Tuning & Fast Paths](#tuning--fast-paths) · [Running Benchmarks](#running-benchmarks) · [Tooling Benchmarks](#tooling-benchmarks) · [Methodology](#methodology--raw-data)

## Database Workloads

Eight concurrent workers ran an **80% primary-key read** (`FindUnique`) /
**20% write** (`UpsertOne`) workload against local databases over an
8-connection pool. Throughput counts completed ORM calls across all workers;
latency includes driver and database round trips.

| Database | Ops/run | Ops/s | P50 (ms) | P95 (ms) | P99 (ms) | Bulk 20k (ms) |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| PostgreSQL 17 | 8,000 | ~9,800 | 0.42 | 2.37 | 3.23 | 154 |
| MySQL 8.4 | 8,000 | ~3,800 | 0.71 | 8.58 | 10.22 | 334 |
| SQLite 3.54 (WAL) | 8,000 | ~39,100 | 0.011 | 0.11 | 2.21 | 59 |
| PostgreSQL 17 (longer) | 40,000 | ~11,100 | 0.39 | 2.26 | 2.93 | 114 |

`Bulk 20k` times an initial `BulkCreate` of 20,000 rows (three integers and a
UTF-8 string each) before the mixed workload starts. Values are rounded medians
across six runs; see [Methodology](#methodology--raw-data) and the
[raw CSV](https://github.com/arsfy/gcorm/blob/main/wiki/benchmarks/databases.csv).

## Client Overhead

Mock-driver benchmarks isolate query building, row scanning, and `database/sql`
overhead without server or network latency:

| Operation | Dialect | Time/op | B/op | Allocs/op |
| --- | --- | ---: | ---: | ---: |
| `FindUnique` (PK) | PostgreSQL | 629 ns | 712 | 13 |
| `CreateOne` | PostgreSQL | 1.23 µs | 1,608 | 24 |
| `UpdateOne` (PK) | PostgreSQL | 934 ns | 1,264 | 18 |
| `UpsertOne` | PostgreSQL | 1.23 µs | 1,800 | 23 |
| `FindMany` (100 rows) | PostgreSQL | 21.2 µs | 19,680 | 215 |
| `FindMany` (100 rows) | MySQL | 22.5 µs | 22,080 | 315 |
| `Raw[T]` (100 rows) | PostgreSQL | 17.5 µs | 33,248 | 17 |
| `BulkCreate` (1,000 rows) | PostgreSQL | 122 µs | 316,660 | 2,756 |

For the full suite—including MySQL text timestamps, `IN` lists, `GroupBy`,
[raw scanning](ORM-Benchmarks.md#raw-projections),
[in-memory SQLite](ORM-Benchmarks.md#in-memory-sqlite), and
[JSON list decoding](ORM-Benchmarks.md#json-lists)—see
[ORM Benchmarks](ORM-Benchmarks.md).

## Tuning & Fast Paths

### Runtime Guidance

- **Use indexed keys for point queries.** Prefer `@id` or `@unique` equalities
  and check plans with `EXPLAIN` on representative data.
- **Start with `BatchSize(500)`–`BatchSize(1000)`.** Batches are automatically
  clamped to each dialect's bind-parameter limit (65,535 on PostgreSQL/MySQL;
  32,766 on SQLite); tune against your actual row width.
- **Use cursor pagination for deep offsets.** Filter by an indexed unique
  column; when sorting by a non-unique timestamp, include a unique tie-breaker
  in both `Where` and `OrderBy`.
- **Stream one-pass raw reads.** `RawScan` avoids materializing an intermediate
  slice when you only need to process each row once.
- **Keep transactions short and size pools with real contention.** For
  `FOR UPDATE SKIP LOCKED` job queues, test multiple batch sizes before
  enlarging the pool—on PostgreSQL, batch 32 outperformed batch 128 under high
  worker contention. Similarly, conditional upserts (`UpsertOneIf`) skip the
  follow-up read on PostgreSQL/SQLite when a guard fails, while MySQL checks
  the guard inside the locking read. See [locking reads](Querying.md#locking-reads)
  and [conditional upserts](Querying.md#conditional-upsert).

```go
users, err := c.User.Query().
	Where(query.User.Id.Gt(lastID)).
	OrderBy(query.User.Id.Asc()).
	Take(50).
	Do(ctx)
```

For pages that display related rows, see
[Avoiding N+1 queries](Querying.md#avoiding-n1-queries) for eager loading,
per-parent limits, grouped counts, and SQL observation.

### Generated Client Fast Paths

- **Precomputed SQL constants:** quoted identifiers, select lists, and common
  primary-key queries are generated as constants. `FindFirst` without includes
  scans directly via `QueryRowContext`.
- **Single-row writes:** `UpdateOne` and `DeleteOne` constrain mutations to one
  row—PostgreSQL locks one candidate, MySQL appends `LIMIT 1`, and SQLite
  targets single integer primary keys directly.
- **Streaming `BulkCreate`:** argument storage is reused across batches. SQLite
  groups consecutive rows with identical provided columns via a 64-bit bitmask
  (falling back to a buffered path above 64 writable columns).
- **Typed codecs & maps:** common scalar lists avoid reflection (falling back
  to `encoding/json` on escapes or invalid UTF-8), and `Include` grouping uses
  typed maps for non-null keys.
- **`@updatedAt` keys:** ordinary `@updatedAt` columns share one timestamp per
  bulk call. When `@updatedAt` is part of a primary or unique key, the client
  may wait for the next precision tick per row (~1 ms for `DATETIME(3)`). Use a
  dedicated ID when uniqueness across writers matters.

## Running Benchmarks

Run from the repository root. Use **disposable databases** for live tests and
verify all three providers executed (missing DSNs skip that provider).

```sh
# Generated client mock + in-memory SQLite benchmarks
GCO_RUN_GENERATED_BENCH=1 go test -v -count=1 ./pkg/codegen/golang \
  -run '^TestGeneratedClientThroughputBenchmarks$'

# Mixed workload against live PostgreSQL, MySQL, and SQLite
GCO_TEST_POSTGRES_URL=... GCO_TEST_MYSQL_DSN=... \
GCO_RUN_LIVE=load go test -count=6 -v -run '^TestLiveGeneratedClient$' ./pkg/tooling/dbpush

# Runtime SQL builder
go test -run '^$' -bench=. -benchmem ./pkg/runtime/sqlbuilder

# Compiler & Go codegen
go test -run '^$' -bench '^Benchmark(Compile|Codegen)' -benchmem \
  -cpu=1 -benchtime=1s -count=3 ./pkg/schema/compiler ./pkg/codegen/golang

# Multi-schema tooling (set GCO_TEST_POSTGRES_URL to include live pushes)
go test -run '^$' -bench '^(BenchmarkMultiSchema|BenchmarkPostgresMultiSchemaPush)$' \
  -benchmem -benchtime=1s -count=3 ./pkg/tooling/dbpush
```

## Tooling Benchmarks

These numbers measure schema compilation, client generation, and `db push`—work
that runs separately from application queries.

### Compiler & codegen

| Workload | Time/op | B/op | Allocs/op |
| --- | ---: | ---: | ---: |
| Compile 4-model schema (`full_schema.gcorm`) | ~40 µs | ~42 KB | ~240 |
| Generate Go client (4-model schema) | ~135 µs | ~322 KB | ~768 |
| Compile wide indexed model (100 cols, 40 unique indexes) | ~148 µs | ~237 KB | ~1,035 |

### Multi-schema benchmarks

Ten models across two PostgreSQL schemas, including cross-schema foreign keys,
a partial unique index, identity columns, checks, shared triggers, and an
idempotent seed (medians of three runs, local PostgreSQL 17.12 over a warm
pool):

| Workload | Time/op | B/op | Allocs/op |
| --- | ---: | ---: | ---: |
| Compile schema & SQL files (`CompileMapFS`) | ~116 µs | ~133 KB | 861 |
| Diff identical schemas (`DiffUnchanged`) | ~35 µs | ~26 KB | 515 |
| Plan & render initial DDL (`InitialDDL`) | ~62 µs | ~82 KB | 943 |
| Preview push (`DryRun`) | ~20.4 ms | ~446 KB | 5,007 |
| Push without seed (`NoSeed`) | ~26.7 ms | ~462 KB | 5,082 |
| Push with idempotent seed (`Idempotent`) | ~24.2 ms | ~463 KB | 5,152 |

In live PostgreSQL pushes, catalog round trips, advisory locks, and savepoint
expression probes dominate latency. `db push` batches check and index probes
per table and skips probing when text normalization already proves equivalence.
Run `db push` from a single migrator job to avoid lock contention, and test
large index builds or SQLite rebuilds on a production-sized restore.

## Methodology & Raw Data

- **Environment:** Apple M1 Pro, macOS arm64, Go 1.27.5. PostgreSQL 17.12 and
  MySQL 8.4.13 ran in local Docker containers; SQLite 3.54.1 used
  `modernc.org/sqlite` with a temporary file, WAL, and immediate transactions.
- **Database workload:** Each worker cycled through 401 distinct keys of its
  own; returned rows and final database state were verified after timing.
  Medians smooth out occasional tail spikes—in the 8,000-op runs, PostgreSQL
  had two requests over 100 ms and SQLite had three (see `max_ms` in the CSV).
  Remote latency, larger working sets, and shared-key contention will produce
  different results.
- **Display rounding:** Tables round timings and KiB values for readability.
  Exact per-run observations are recorded in
  [databases.csv](https://github.com/arsfy/gcorm/blob/main/wiki/benchmarks/databases.csv)
  and
  [orm.csv](https://github.com/arsfy/gcorm/blob/main/wiki/benchmarks/orm.csv).
- **Concurrency notes:** Row-claim (`FOR UPDATE SKIP LOCKED`) and `UpsertOneIf`
  observations were originally exercised with `-race` enabled, so those
  qualitative tuning takeaways are summarized above without mixing instrumented
  throughput numbers into the main tables.

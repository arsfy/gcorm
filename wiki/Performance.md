# Performance

Generated CRUD paths build SQL strings, append parameter slices, and scan rows
directly into structs with **no reflection**, staying close to handwritten
`database/sql`.

## Generated Client Fast Paths

- **Precomputed SQL literals:** table names (including PostgreSQL `@@schema`),
  `SELECT ... FROM` headers, and PostgreSQL/MySQL `INSERT INTO ... VALUES `
  prefixes are generated as constants.
- **Single-row writes:** `UpdateOne` and `DeleteOne` constrain mutations using
  precomputed SQL fragments—PostgreSQL locks one matching row with
  `LIMIT 1 FOR UPDATE`, MySQL appends `LIMIT 1`, and SQLite emits direct
  equality on single integer primary keys (or a `LIMIT 1` subquery otherwise).
- **Streaming bulk inserts:** `BulkCreate` reuses a single `strings.Builder`
  and argument slice across batches. On SQLite, consecutive rows with identical
  provided columns are grouped using a 64-bit bitmask (falling back to a
  buffered path above 64 writable columns).
- **Automatic `@updatedAt` timestamps:** ordinary `@updatedAt` columns share
  one timestamp across a `BulkCreate` call. When an `@updatedAt` column
  participates in a primary key or unique index, each row receives a distinct
  value—waiting for the next column-precision tick if needed (e.g., ~1 ms/row
  on MySQL `DATETIME(3)`). Pass explicit values for high-volume imports, and
  use a dedicated ID when uniqueness across concurrent writers matters.
- **Low-allocation scanning:** `FindMany` and `BulkCreate.DoReturning` hoist
  scan destinations outside `rows.Next()` and grow result slices lazily on
  multi-row reads (avoiding wasted capacity on 0/1-row `.Take(N)` queries).
  `FindFirst` without `Include` scans directly via `QueryRowContext`.
- **Zero-reflection codecs & typed includes:** `DateTime` columns scan through
  single-pointer direct-interface wrappers (0 wrapper heap allocations); common
  scalar lists (`[]string`, `[]int*`, `[]float64`, `[]bool`) encode and decode
  without reflection or per-element closures, with bounded initial capacity on
  quoted or escaped PostgreSQL arrays; `Include` grouping uses typed maps of
  non-null keys.

## Runtime Guidance

- **Generated CRUD vs Raw SQL:** use generated builders on hot paths; reserve
  `client.Raw[T]` (which uses reflection for custom projection structs) for
  complex reporting SQL.
- **Unique lookups & mutations:** prefer indexed `@id` or `@unique` equality
  predicates to identify the intended row, and inspect query plans on hot
  updates.
- **Bulk inserts:** use `BulkCreate` with `BatchSize(500)`–`BatchSize(1000)`
  as a starting point. Batches are automatically clamped to each dialect's
  bind-parameter limit (65,535 on PostgreSQL/MySQL; 32,766 on SQLite).
- **Pagination:** avoid deep `Skip(offset)` scans; prefer keyset pagination
  with an indexed cursor:

  ```go
  users, err := c.User.Query().
  	Where(query.User.CreatedAt.Lt(cursorTime)).
  	OrderBy(query.User.CreatedAt.Desc()).
  	Take(50).
  	Do(ctx)
  ```

- **Indexes & query plans:** declare `@@index` / `@@unique` for frequent
  filters and sorts, keep transactions short, and verify plans with `EXPLAIN`.

## Builder Concurrency & Raw Scanning

- **Locking reads:** `ForUpdate` appends a SQL locking suffix without an extra
  version lookup; a select followed by a claim update still executes two
  statements.
- **Conditional upserts:** on PostgreSQL and SQLite, a skipped `UpsertOneIf`
  issues no follow-up `SELECT`; on MySQL, an existing row failing the guard
  executes only the locking read inside the transaction.
- **Custom projections:** benchmark `RawScan` (direct `rows.Scan`) against
  `Raw[T]` (reflection) and plain `database/sql` using identical projections.

Run the live concurrency matrix against **disposable** PostgreSQL and MySQL
instances via `GCO_TEST_POSTGRES_URL` and `GCO_TEST_MYSQL_DSN` (SQLite uses a
temporary file). The matrix tests 1/8/32 consumers, batches of 1/32/128, and
0/50/100% conflict loads, and verifies SQLite rejects unsupported locks:

```sh
GCO_RUN_LIVE=builder go test -count=1 -v -run '^TestLiveGeneratedClient$' ./pkg/tooling/dbpush
```

## Running Benchmarks

```sh
# Runtime SQL builder
go test -run '^$' -bench=. -benchmem ./pkg/runtime/sqlbuilder

# Generated client CRUD throughput (mock driver + real in-memory SQLite)
GCO_RUN_GENERATED_BENCH=1 go test -v -count=1 ./pkg/codegen/golang \
  -run '^(TestGeneratedClientThroughputBenchmarks|TestGeneratedClientBulkCreateAndRawRuntime)$'

# Compiler & Go codegen (4-model fixture + 100-column indexed model)
go test -run '^$' -bench '^Benchmark(Compile|Codegen)' -benchmem \
  -cpu=1 -benchtime=1s -count=3 ./pkg/schema/compiler ./pkg/codegen/golang

# Multi-schema fixture (10 models, 2 PG schemas, checks, partial indexes, 3 functions, 3 shared triggers, 1 seed)
# Set GCO_TEST_POSTGRES_URL to also run BenchmarkPostgresMultiSchemaPush against a live PostgreSQL.
go test -run '^$' -bench '^(BenchmarkMultiSchema|BenchmarkPostgresMultiSchemaPush)$' \
  -benchmem -benchtime=1s -count=3 ./pkg/tooling/dbpush
```

## Reference Measurements

Sample results on Apple M1 Pro (`darwin/arm64`, Go 1.27.5).

### Generated client CRUD throughput

Medians of three 200 ms runs per case. Mock-driver cases measure pure
generated-client and `database/sql` overhead using schema-qualified `Account`
and `Item` models (without timestamp keys); the last three cases run end-to-end
against in-memory `modernc.org/sqlite`:

| Operation | Time/op | Bytes/op | Allocs/op |
| --- | ---: | ---: | ---: |
| `FindUnique` (by PK) | 727 ns | 856 | 14 |
| `FindFirst` (by unique email) | 777 ns | 888 | 15 |
| `FindMany` (100 rows, `[]string`, `DateTime`) | 23.4 µs | 19,904 | 216 |
| `CreateOne` (`cuid()`, `[]string`, `@updatedAt`) | 1.43 µs | 1,912 | 26 |
| `UpdateOne` (PostgreSQL, PK) | 974 ns | 1,296 | 19 |
| `UpdateOne` (PostgreSQL, non-unique predicate) | 988 ns | 1,296 | 19 |
| `UpdateMany` | 482 ns | 536 | 9 |
| `DeleteOne` (PostgreSQL, PK) | 790 ns | 1,000 | 15 |
| `UpsertOne` (PostgreSQL `ON CONFLICT DO UPDATE`) | 1.41 µs | 2,296 | 27 |
| `BulkCreate` (1,000 rows, PostgreSQL, batch 500) | 160.0 µs | 347,195 | 3,503 |
| `BulkCreate` (1,000 rows, SQLite, `[]string`, `@updatedAt`) | 234.0 µs | 538,039 | 6,016 |
| SQLite (in-memory): `UpdateOne` by PK | 8.76 µs | 1,087 | 27 |
| SQLite (in-memory): `FindMany` (100 rows) | 33.9 µs | 7,648 | 226 |
| SQLite (in-memory): `BulkCreate` (500 rows) | 551 µs | 218,242 | 1,516 |

### Compiler & codegen

| Workload | Time/op | Bytes/op | Allocs/op |
| --- | ---: | ---: | ---: |
| Compile 4-model schema (`testdata/full_schema.gcorm`) | ~40 µs | ~42 KB | ~240 |
| Generate Go client (4-model schema) | ~135 µs | ~322 KB | ~768 |
| Compile wide indexed model (100 cols, 40 unique indexes) | ~148 µs | ~237 KB | ~1,035 |
| Previous 10-model baseline, compile `MapFS` | ~107 µs | ~134 KB | ~847 |
| Previous 10-model baseline, diff unchanged schemas | ~34 µs | ~26 KB | ~489 |
| Previous 10-model baseline, plan and render initial DDL | ~57 µs | ~83 KB | ~945 |
| Previous local PG 17 baseline, dry-run / no-op push (warm pool) | ~20–26 ms | — | — |

### Multi-schema benchmarks

The current fixture in `testdata/multischema` keeps the same model and schema
counts. It exercises a cross-schema foreign key, a partial unique index,
identity columns, checks, shared audit triggers and an idempotent seed.
The table shows medians of three runs on Apple M1 Pro with Go 1.27.5.
The live cases include compilation and use a warm pool against local
PostgreSQL 17.12 in Docker.

| Workload | Time/op | Bytes/op | Allocs/op |
| --- | ---: | ---: | ---: |
| Compile schema and SQL files (`CompileMapFS`) | 115.9 µs | 135,822 | 861 |
| Diff identical schemas (`DiffUnchanged`) | 35.3 µs | 27,000 | 515 |
| Plan and render initial DDL (`InitialDDL`) | 62.0 µs | 83,789 | 943 |
| Preview a push (`DryRun`) | 20.4 ms | 456,731 | 5,007 |
| Push without a seed (`NoSeed`) | 26.7 ms | 473,225 | 5,082 |
| Push with an idempotent seed (`Idempotent`) | 24.2 ms | 474,310 | 5,152 |

**Tooling performance notes:**
- In live PostgreSQL pushes, catalog round trips, advisory lock acquisition,
  and savepoint expression probes dominate latency (not Go-side compilation or
  diffing).
- `db push` batches check and index catalog probes per table and skips
  probing when text normalization already proves equivalence.
- Run `db push` from one explicit migrator job to avoid lock contention, and
  benchmark index builds, check validation, and SQLite rebuilds on a
  production-sized restore.

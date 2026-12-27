# Performance

Generated CRUD paths build SQL strings, append parameter slices, and scan rows
directly into structs with **no reflection**, staying close to handwritten
`database/sql`.

## Generated Client Fast Paths

- **Pre-computed SQL literals:** table names (including PostgreSQL `@@schema`),
  `SELECT ... FROM` headers, and PostgreSQL/MySQL `INSERT INTO ... VALUES `
  prefixes are pre-computed at codegen time.
- **Direct unique-key mutations:** `UpdateOne` and `DeleteOne` emit direct
  `WHERE col = $n` when filtering by a single-column global unique key (`@id`,
  `@unique`, or non-partial/non-expression single-column `@@unique`). Non-unique
  and partial-unique filters keep single-row limiting (`LIMIT 1` / `FOR UPDATE`).
- **Streaming `BulkCreate`:** rows stream directly from `CreateInput` structs
  into a reused `strings.Builder` and argument slice with no intermediate
  `[][]any` buffers. SQLite groups consecutive rows by a stack `uint64`
  provided-column bitmask (for models with `<= 64` writable columns), and
  `@updatedAt` timestamps are initialized once per bulk call.
- **Low-allocation scanning:** `FindMany` and `BulkCreate.DoReturning` hoist
  scan destinations outside `rows.Next()` and grow result slices lazily on
  multi-row reads (avoiding wasted allocations on 0/1-row `.Take(N)` queries).
  `FindFirst` without `Include` scans directly via `QueryRowContext`.
- **Zero-reflection codecs & typed includes:** `DateTime` columns scan through
  single-pointer direct-interface wrappers (0 wrapper heap allocations); common
  scalar lists (`[]string`, `[]int*`, `[]float64`, `[]bool`) encode and decode
  without reflection or per-element closures; `Include` grouping uses
  strongly-typed key maps instead of `map[any]`.

## Runtime Guidance

- **Generated CRUD vs Raw SQL:** use generated builders on hot paths; reserve
  `client.Raw[T]` (which uses reflection for custom projection structs) for
  complex reporting SQL.
- **Unique lookups & mutations:** prefer `@id` or `@unique` equality predicates
  for `UpdateOne` / `DeleteOne` so the database executes a direct index lookup
  instead of a single-row subquery.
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

Mock driver rows measure pure generated-client + `database/sql` overhead
(schema-qualified `Account` with `cuid()`, `@unique`, nullable `String`,
`String[]`, `DateTime`, `@updatedAt`, and `Item` for bulk inserts); real SQLite
rows run end-to-end against in-memory `modernc.org/sqlite`:

| Operation | Time/op | Bytes/op | Allocs/op |
| --- | ---: | ---: | ---: |
| `FindUnique` (by PK) | 706 ns | 856 B | 14 |
| `FindFirst` (by unique email) | 758 ns | 888 B | 15 |
| `FindMany` (100 rows, `[]string` + `DateTime`) | 23.4 µs | 19.9 KB | 216 |
| `CreateOne` (with `cuid()`, `[]string`, `@updatedAt`) | 1.41 µs | 1,912 B | 26 |
| `UpdateOne` (direct unique PK fast path) | 939 ns | 1,200 B | 19 |
| `UpdateOne` (non-unique subquery path) | 1.10 µs | 1,544 B | 22 |
| `UpdateMany` | 467 ns | 536 B | 9 |
| `DeleteOne` (direct unique PK fast path) | 760 ns | 904 B | 15 |
| `UpsertOne` (PostgreSQL `ON CONFLICT DO UPDATE`) | 1.37 µs | 2,296 B | 27 |
| `BulkCreate` (1,000 rows, PostgreSQL, batch 500) | 156.5 µs | 347 KB | 3,503 |
| `BulkCreate` (1,000 rows, SQLite, `[]string` + `@updatedAt`) | 225.3 µs | 538 KB | 6,016 |
| Real SQLite: `UpdateOne` by PK | 8.84 µs | 1,087 B | 27 |
| Real SQLite: `FindMany` (100 rows) | 33.8 µs | 7.6 KB | 226 |
| Real SQLite: `BulkCreate` (500 rows) | 553 µs | 218 KB | 1,516 |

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

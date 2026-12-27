# Performance

Generated CRUD paths build SQL strings, append parameter slices, and scan rows
directly into structs with **no reflection**, staying close to handwritten
`database/sql`.

## Runtime Guidance

- **Generated CRUD vs Raw SQL:** use generated builders on hot paths; reserve
  `client.Raw[T]` (which uses reflection for custom projection structs) for
  complex reporting SQL.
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

# Generated client (bulk create & raw scanning)
GCO_RUN_GENERATED_BENCH=1 go test -v -count=1 ./pkg/codegen/golang \
  -run '^TestGeneratedClientBulkCreateAndRawRuntime$'

# Compiler & Go codegen (4-model fixture + 100-column indexed model)
go test -run '^$' -bench '^Benchmark(Compile|Codegen)' -benchmem \
  -cpu=1 -benchtime=1s -count=3 ./pkg/schema/compiler ./pkg/codegen/golang

# Multi-schema fixture (10 models, 2 PG schemas, checks, partial indexes, 3 functions, 3 shared triggers, 1 seed)
# Set GCO_TEST_POSTGRES_URL to also run BenchmarkPostgresMultiSchemaPush against a live PostgreSQL.
go test -run '^$' -bench '^(BenchmarkMultiSchema|BenchmarkPostgresMultiSchemaPush)$' \
  -benchmem -benchtime=1s -count=3 ./pkg/tooling/dbpush
```

## Reference Measurements

Sample medians on Apple M1 Pro (`darwin/arm64`, Go 1.27):

| Workload | Time/op | Bytes/op | Allocs/op |
| --- | ---: | ---: | ---: |
| Compile 4-model schema (`testdata/full_schema.gcorm`) | ~40 µs | ~42 KB | ~240 |
| Generate Go client (4-model schema) | ~151 µs | ~315 KB | ~610 |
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

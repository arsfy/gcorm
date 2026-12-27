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

# Inbox fixture (10 models, 2 PG schemas, checks, partial indexes, 3 functions, 3 shared triggers, 1 seed)
# Set GCO_TEST_POSTGRES_URL to also run BenchmarkPostgresInboxPush against a live PostgreSQL.
go test -run '^$' -bench '^(BenchmarkInbox|BenchmarkPostgresInboxPush)$' \
  -benchmem -benchtime=1s -count=3 ./pkg/tooling/dbpush
```

## Reference Measurements

Sample medians on Apple M1 Pro (`darwin/arm64`, Go 1.27):

| Workload | Time/op | Bytes/op | Allocs/op |
| --- | ---: | ---: | ---: |
| Compile 4-model schema (`testdata/full_schema.gcorm`) | ~40 µs | ~42 KB | ~240 |
| Generate Go client (4-model schema) | ~151 µs | ~315 KB | ~610 |
| Compile wide indexed model (100 cols, 40 unique indexes) | ~148 µs | ~237 KB | ~1,035 |
| Inbox fixture: compile `MapFS` (10 models + SQL files) | ~107 µs | ~134 KB | ~847 |
| Inbox fixture: diff unchanged schemas | ~34 µs | ~26 KB | ~489 |
| Inbox fixture: plan & render initial DDL | ~57 µs | ~83 KB | ~945 |
| Live local PG 17 inbox dry-run / no-op push (warm pool) | ~20–26 ms | — | — |

**Tooling performance notes:**
- In live PostgreSQL pushes, catalog round trips, advisory lock acquisition,
  and savepoint expression probes dominate latency (not Go-side compilation or
  diffing).
- `db push` batches check and index catalog probes per table and skips
  probing when text normalization already proves equivalence.
- Run `db push` from one explicit migrator job to avoid lock contention, and
  benchmark index builds, check validation, and SQLite rebuilds on a
  production-sized restore.

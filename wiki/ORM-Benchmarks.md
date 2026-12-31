# ORM Benchmarks

Detailed microbenchmarks for generated Go clients, complementing the end-to-end
[database workloads and tuning guidance](Performance.md#database-workloads).

[Builder & PostgreSQL](#builder-and-postgresql) · [MySQL](#mysql) · [Bulk Inserts](#bulk-inserts) · [Raw Projections](#raw-projections) · [In-Memory SQLite](#in-memory-sqlite) · [JSON Lists](#json-lists) · [Source Size](#generated-source-size) · [Reproducing](#reproducing-the-measurements)

All values are rounded medians of six 100 ms runs on Apple M1 Pro (macOS arm64,
Go 1.27.5) against two fixtures: a schema-qualified `Account` (with lists and
timestamps) and a four-field `Item`. `B/op` and `allocs/op` measure heap
allocation churn per call (not retained memory), and benchmark names omit the
`BenchmarkGenerated` prefix. Unrounded medians live in
[orm.csv](https://github.com/arsfy/gcorm/blob/main/wiki/benchmarks/orm.csv).

## Builder and PostgreSQL

`FieldEquals` and `FieldSet` build clauses purely in Go with no driver calls.
The remaining benchmarks use a mock driver with the PostgreSQL dialect.

| Benchmark | Time/op | B/op | Allocs/op |
| --- | ---: | ---: | ---: |
| `FieldEquals` | 2.2 ns | 0 | 0 |
| `FieldSet` | 2.15 ns | 0 | 0 |
| `FindUnique` | 651 ns | 712 | 13 |
| `FindFirst` | 757 ns | 920 | 15 |
| `FindMany100Rows` | 21.5 µs | 19,680 | 215 |
| `CreateOne` | 1.27 µs | 1,608 | 24 |
| `UpdateOneUnique` | 947 ns | 1,264 | 18 |
| `UpdateOneNonUnique` | 944 ns | 1,264 | 18 |
| `UpdateMany` | 477 ns | 504 | 8 |
| `DeleteOneUnique` | 766 ns | 1,000 | 15 |
| `UpsertOne` | 1.23 µs | 1,800 | 23 |
| `UpsertOneIf` | 1.28 µs | 2,120 | 19 |
| `Aggregate` | 991 ns | 1,600 | 26 |
| `GroupBy` | 1.07 µs | 1,672 | 26 |

`FindMany100Rows` includes a string list, an optional name, and two timestamps;
`CreateOne` generates a CUID and `@updatedAt` timestamp; `Aggregate` computes
count, sum, and max; `GroupBy` returns one group keyed by email and score.

## MySQL

The mock driver returns `time.Time` values for `MySQLFindMany100Rows` and
timestamp bytes for `MySQLFindMany100RowsTextTime`. `MySQLFindManyIn128` binds
128 IDs and returns one row; `GroupBy50Rows` scans 50 groups. Mock UPSERTs
exercise transaction handling without network or lock waits.

| Benchmark | Time/op | B/op | Allocs/op |
| --- | ---: | ---: | ---: |
| `MySQLFindMany100Rows` | 22.5 µs | 22,080 | 315 |
| `MySQLFindMany100RowsTextTime` | 26.7 µs | 22,048 | 314 |
| `MySQLFindManyIn128` | 5.74 µs | 13,952 | 148 |
| `MySQLCreateOne` | 1.45 µs | 1,696 | 27 |
| `MySQLUpdateOne` | 473 ns | 648 | 8 |
| `MySQLUpsertOne` | 4.49 µs | 3,375 | 61 |
| `MySQLUpsertOneIf` | 4.42 µs | 3,366 | 62 |
| `GroupBy50Rows` | 24.3 µs | 45,496 | 422 |

## Bulk inserts

Each operation inserts 1,000 rows in batches of 500 (excluding input-slice
construction). PostgreSQL uses four-field `Item` rows; MySQL and SQLite use
`Account` rows with string lists and automatic timestamps.

| Benchmark | Time/op | B/op | Allocs/op |
| --- | ---: | ---: | ---: |
| `BulkCreate1000Postgres` | 113 µs | 302,290 | 2,754 |
| `MySQLBulkCreate1000` | 224 µs | 562,372 | 6,012 |
| `BulkCreate1000SQLite` | 223 µs | 538,036 | 6,016 |

## Raw projections

Reads the same seven columns from 100 mock PostgreSQL rows (tags as text).
`Raw` maps columns to struct fields and reuses scan destinations; `RawScan`
invokes a callback; `Direct` calls `database/sql` directly. Custom
`sql.Scanner` implementations that copy into their own buffers preserve
independent row storage and may allocate more.

| Benchmark | Time/op | B/op | Allocs/op |
| --- | ---: | ---: | ---: |
| `RawRead100/Raw` | 18.2 µs | 33,248 | 17 |
| `RawRead100/RawScan` | 19.5 µs | 45,792 | 114 |
| `RawRead100/Direct` | 19.3 µs | 45,792 | 114 |

## In-memory SQLite

Runs against `modernc.org/sqlite` over a single `:memory:` connection (the
500-row insert excludes cleanup; the update cycles across 500 keys; the read
selects 100 ordered rows from 200). For multi-worker WAL results, see
[database workloads](Performance.md#database-workloads).

| Benchmark | Time/op | B/op | Allocs/op |
| --- | ---: | ---: | ---: |
| `SQLiteRealBulkCreate500` | 555 µs | 216,000 | 1,266 |
| `SQLiteRealUpdateOneByPK` | 9.04 µs | 1,135 | 27 |
| `SQLiteRealFindMany100` | 34.6 µs | 7,648 | 226 |

## JSON lists

Calls the generated list scanner with the SQLite dialect (MySQL shares the same
JSON decoder). `Large` pairs a three-byte tag with a 512 KiB string.

| Benchmark | Time/op | B/op | Allocs/op |
| --- | ---: | ---: | ---: |
| `JSONLists/Tags` | 77.2 ns | 64 | 2 |
| `JSONLists/Ints` | 159 ns | 32 | 2 |
| `JSONLists/Floats` | 187 ns | 64 | 2 |
| `JSONLists/Unicode` | 96.9 ns | 64 | 2 |
| `JSONLists/Large` | 424 µs | 51 | 3 |

The scanner can alias the input string directly. For inputs larger than 4 KiB,
unescaped strings shorter than one quarter of the input are copied so retaining
a small element does not pin the entire backing buffer.

## Generated source size

The two-model benchmark client is 152 KB of Go source (excluding tests); the
four-model `testdata/full_schema.gcorm` fixture generates 232 KB (7,233 lines)
across seven files. Source size does not predict binary size or runtime
allocations.

| Models | Fields/model | Features | Size | Lines |
| ---: | ---: | --- | ---: | ---: |
| 1 | 12 | Default | 106 KB | 3,454 |
| 10 | 12 | Default | 607 KB | 16,639 |
| 100 | 12 | Default | 5.6 MB | 148,489 |
| 1 | 64 | Default | 210 KB | 5,892 |
| 1 | 65 | Default | 213 KB | 5,941 |
| 1 | 128 | Default | 338 KB | 8,884 |
| 10 | 12 | No aggregate / group by | 568 KB | 15,580 |
| 10 | 12 | Core only | 402 KB | 11,202 |

The 64- and 65-field rows straddle SQLite's 64-column bulk-insert bitmask
boundary.

## Reproducing the measurements

Run the 37 built-in benchmarks from the repository root:

```sh
GCO_RUN_GENERATED_BENCH=1 GCO_GENERATED_BENCHTIME=100ms go test -v -count=6 ./pkg/codegen/golang \
  -run '^TestGeneratedClientThroughputBenchmarks$'
```

<details>
<summary>Older versions without built-in JSON list benchmarks or GCO_GENERATED_BENCHTIME</summary>

1. In a scratch checkout, set the inner benchmark flags in
   `testGeneratedClientFiles` (`pkg/codegen/golang/generated_runtime_test.go`)
   to include `-benchtime=100ms`, then run the command above six times and take
   the median of each metric:

   ```go
   args = []string{"test", "-run", "^$", "-bench", "^BenchmarkGenerated",
       "-benchmem", "-benchtime=100ms", "./gen/client"}
   ```

2. The five JSON list cases access the unexported `listScanner`. In
   `pkg/codegen/golang/throughput_bench_test.go`, read
   `testdata/json_lists_test.go` before calling `testGeneratedClientFiles` and
   pass `"json_lists_test.go": string(lists)` in its test-file map. Save the
   following as `pkg/codegen/golang/testdata/json_lists_test.go`:

   ```go
   package client

   import (
   	"strings"
   	"testing"
   )

   func BenchmarkGeneratedJSONLists(b *testing.B) {
   	cases := []struct {
   		name string
   		text string
   		dest any
   	}{
   		{"Tags", `["go","orm","mysql"]`, new([]string)},
   		{"Ints", "[-32768,0,1,2,3,4,32767]", new([]int16)},
   		{"Floats", "[-1.5,0,1.25e+3,null,5.1,1e-6]", new([]float64)},
   		{"Unicode", `["数据","пример","tag"]`, new([]string)},
   		{"Large", `["tag","` + strings.Repeat("x", 512<<10) + `"]`, new([]string)},
   	}
   	for _, c := range cases {
   		b.Run(c.name, func(b *testing.B) {
   			scan := listScanner{dialect: "sqlite", dest: c.dest}
   			b.ReportAllocs()
   			for b.Loop() {
   				if err := scan.Scan(c.text); err != nil {
   					b.Fatal(err)
   				}
   			}
   		})
   	}
   }
   ```

</details>

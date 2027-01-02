package golang

import (
	"os"
	"testing"

	"github.com/arsfy/gcorm/pkg/schema/ir"
)

func throughputBenchSchema() *ir.Schema {
	return &ir.Schema{
		Datasource: &ir.Datasource{Provider: "postgresql"},
		Generators: []*ir.Generator{{Name: "client", Provider: "gco-go", Output: "./gen", Package: "db"}},
		Models: []*ir.Model{
			{
				Name:   "Account",
				DBName: "accounts",
				Schema: "app",
				Fields: []*ir.Field{
					{Name: "id", Type: ir.FieldKindScalar, ScalarType: "String", IsID: true, Default: &ir.DefaultValue{IsFunction: true, FuncName: "cuid"}},
					{Name: "email", Type: ir.FieldKindScalar, ScalarType: "String", IsUnique: true},
					{Name: "name", Type: ir.FieldKindScalar, ScalarType: "String", IsOptional: true},
					{Name: "score", Type: ir.FieldKindScalar, ScalarType: "Int", Default: &ir.DefaultValue{Value: "0"}},
					{Name: "tags", Type: ir.FieldKindScalar, ScalarType: "String", IsList: true},
					{Name: "createdAt", Type: ir.FieldKindScalar, ScalarType: "DateTime", Default: &ir.DefaultValue{IsFunction: true, FuncName: "now"}},
					{Name: "updatedAt", Type: ir.FieldKindScalar, ScalarType: "DateTime", IsUpdatedAt: true},
				},
				PrimaryKey: &ir.PrimaryKey{Fields: []string{"id"}},
			},
			{
				Name:   "Item",
				DBName: "items",
				Fields: []*ir.Field{
					{Name: "id", Type: ir.FieldKindScalar, ScalarType: "Int", IsID: true},
					{Name: "ownerId", Type: ir.FieldKindScalar, ScalarType: "String"},
					{Name: "title", Type: ir.FieldKindScalar, ScalarType: "String"},
					{Name: "published", Type: ir.FieldKindScalar, ScalarType: "Boolean"},
				},
				PrimaryKey: &ir.PrimaryKey{Fields: []string{"id"}},
			},
		},
	}
}

func TestGeneratedClientThroughputBenchmarks(t *testing.T) {
	if os.Getenv("GCO_RUN_GENERATED_BENCH") != "1" {
		t.Skip("set GCO_RUN_GENERATED_BENCH=1 to run generated client throughput benchmarks")
	}
	lists, err := os.ReadFile("testdata/json_lists_test.go")
	if err != nil {
		t.Fatal(err)
	}
	testGeneratedClientFiles(t, throughputBenchSchema(), map[string]string{
		"throughput_bench_test.go": throughputBenchSource,
		"time_key_test.go":         timeKeyBenchSource,
		"json_lists_test.go":       string(lists),
	})
}

// Compare the generated time-key fast path to its reflective fallback on
// the same runner. Box both values outside the timed loop.
const timeKeyBenchSource = `package client

import (
	"reflect"
	"testing"
	"time"
)

func BenchmarkGeneratedTimeKey(b *testing.B) {
	stamp := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var left, right any = stamp, stamp.Add(0)
	b.Run("Same", func(b *testing.B) {
		for b.Loop() {
			if !sameKeyValue(left, right) {
				b.Fatal("identical timestamps must match")
			}
		}
	})
	b.Run("Reflect", func(b *testing.B) {
		for b.Loop() {
			if !reflect.DeepEqual(left, right) {
				b.Fatal("identical timestamps must match")
			}
		}
	})
}
`

const throughputBenchSource = `package client_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"example.com/gentest/gen/client"
	"example.com/gentest/gen/query"
)

var (
	benchTime               = time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	accountCols             = []string{"id", "email", "name", "score", "tags", "created_at", "updated_at"}
	accountRow1             = [][]driver.Value{{"c0001", "ada@example.com", "Ada", int64(42), "{\"go\",\"orm\",\"pg\"}", benchTime, benchTime}}
	accountRows100          = makeAccountRows(100)
	mysqlAccountRow1        = [][]driver.Value{{"c0001", "ada@example.com", "Ada", int64(42), []byte("[\"go\",\"orm\",\"mysql\"]"), benchTime, benchTime}}
	mysqlAccountRows100     = makeMySQLAccountRows(100, false)
	mysqlAccountRows100Text = makeMySQLAccountRows(100, true)
	groupRows50             = makeGroupRows(50)
)

func makeMySQLAccountRows(n int, textTime bool) [][]driver.Value {
	rows := make([][]driver.Value, n)
	var ts any = benchTime
	if textTime {
		ts = []byte("2026-12-27 10:00:00.123")
	}
	for i := range rows {
		rows[i] = []driver.Value{
			fmt.Sprintf("c%04d", i),
			fmt.Sprintf("user%d@example.com", i),
			"Ada",
			int64(i),
			[]byte("[\"go\",\"orm\",\"mysql\"]"),
			ts,
			ts,
		}
	}
	return rows
}

func makeGroupRows(n int) [][]driver.Value {
	rows := make([][]driver.Value, n)
	for i := range rows {
		rows[i] = []driver.Value{fmt.Sprintf("g%02d", i), int64(i), int64(3), float64(6)}
	}
	return rows
}

func makeAccountRows(n int) [][]driver.Value {
	rows := make([][]driver.Value, n)
	for i := range rows {
		rows[i] = []driver.Value{
			fmt.Sprintf("c%04d", i),
			fmt.Sprintf("user%d@example.com", i),
			"Ada",
			int64(i),
			"{\"go\",\"orm\",\"pg\"}",
			benchTime,
			benchTime,
		}
	}
	return rows
}

type benchDriver struct{}

func (benchDriver) Open(name string) (driver.Conn, error) { return benchConn{mode: name}, nil }

type benchConn struct{ mode string }

type benchTx struct{}

func (benchTx) Commit() error   { return nil }
func (benchTx) Rollback() error { return nil }

func (benchConn) Prepare(string) (driver.Stmt, error)                         { return nil, nil }
func (benchConn) Close() error                                                { return nil }
func (benchConn) Begin() (driver.Tx, error)                                   { return benchTx{}, nil }
func (benchConn) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) { return benchTx{}, nil }

func (c benchConn) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	switch c.mode {
	case "aggregate":
		return &benchRows{cols: []string{"count", "sum", "max"}, rows: [][]driver.Value{{int64(2), float64(12), int64(9)}}}, nil
	case "group":
		return &benchRows{cols: []string{"email", "score", "count", "sum"}, rows: [][]driver.Value{{"a", int64(2), int64(3), float64(6)}}}, nil
	case "group50":
		return &benchRows{cols: []string{"email", "score", "count", "sum"}, rows: groupRows50}, nil
	case "100":
		return &benchRows{cols: accountCols, rows: accountRows100}, nil
	case "mysql_100":
		return &benchRows{cols: accountCols, rows: mysqlAccountRows100}, nil
	case "mysql_100_text":
		return &benchRows{cols: accountCols, rows: mysqlAccountRows100Text}, nil
	case "mysql_1":
		if strings.HasPrefix(q, "SELECT 1 ") {
			return &benchRows{cols: []string{"1"}, rows: [][]driver.Value{{int64(1)}}}, nil
		}
		if strings.HasPrefix(q, "SELECT (") {
			return &benchRows{cols: []string{"allowed"}, rows: [][]driver.Value{{true}}}, nil
		}
		return &benchRows{cols: accountCols, rows: mysqlAccountRow1}, nil
	}
	return &benchRows{cols: accountCols, rows: accountRow1}, nil
}

func (benchConn) ExecContext(_ context.Context, _ string, _ []driver.NamedValue) (driver.Result, error) {
	return benchResult(1), nil
}

type benchRows struct {
	cols []string
	rows [][]driver.Value
	pos  int
}

func (r *benchRows) Columns() []string { return r.cols }
func (r *benchRows) Close() error      { return nil }
func (r *benchRows) Next(dest []driver.Value) error {
	if r.pos >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.pos])
	r.pos++
	return nil
}

type benchResult int64

func (r benchResult) LastInsertId() (int64, error) { return int64(r), nil }
func (r benchResult) RowsAffected() (int64, error) { return int64(r), nil }

func init() {
	sql.Register("gco_bench", benchDriver{})
}

func openBenchClient(b *testing.B, mode, dialect string) *client.Client {
	b.Helper()
	db, err := sql.Open("gco_bench", mode)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = db.Close() })
	return client.New(db, client.WithDialect(dialect))
}

var fieldWhere query.AccountWhereClause
var fieldSet query.AccountSetClause

func BenchmarkGeneratedFieldEquals(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		fieldWhere = query.Account.Email.Equals("a")
	}
}

func BenchmarkGeneratedFieldSet(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		fieldSet = query.Account.Email.Set("a")
	}
}

func BenchmarkGeneratedAggregate(b *testing.B) {
	c := openBenchClient(b, "aggregate", "postgresql")
	ctx := context.Background()
	b.ReportAllocs()
	for b.Loop() {
		row, err := c.Account.Aggregate(ctx, query.AccountAggregateOption{Fn: "SUM", Field: "score"}, query.AccountAggregateOption{Fn: "MAX", Field: "score"})
		if err != nil || row.Count != 2 || *row.Sum["score"] != 12 {
			b.Fatal(row, err)
		}
	}
}

func BenchmarkGeneratedGroupBy(b *testing.B) {
	c := openBenchClient(b, "group", "postgresql")
	ctx := context.Background()
	b.ReportAllocs()
	for b.Loop() {
		rows, err := c.Account.GroupBy(ctx, []string{"email", "score"}, query.AccountAggregateOption{Fn: "SUM", Field: "score"})
		if err != nil || len(rows) != 1 || rows[0].Count != 3 || *rows[0].Sum["score"] != 6 {
			b.Fatal(rows, err)
		}
	}
}

func BenchmarkGeneratedFindMany100Rows(b *testing.B) {
	c := openBenchClient(b, "100", "postgresql")
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		rows, err := c.Account.Query().
			Where(query.Account.Score.Gte(10)).
			OrderBy(query.Account.CreatedAt.Desc()).
			Take(100).
			Do(ctx)
		if err != nil || len(rows) != 100 {
			b.Fatalf("len=%d err=%v", len(rows), err)
		}
	}
}

func BenchmarkGeneratedFindFirst(b *testing.B) {
	c := openBenchClient(b, "1", "postgresql")
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		row, err := c.Account.Query().
			Where(query.Account.Email.Equals("ada@example.com")).
			First(ctx)
		if err != nil || row == nil {
			b.Fatalf("row=%v err=%v", row, err)
		}
	}
}

func BenchmarkGeneratedFindUnique(b *testing.B) {
	c := openBenchClient(b, "1", "postgresql")
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		row, err := c.Account.FindUnique(ctx, query.Account.Id.Equals("c0001"))
		if err != nil || row == nil {
			b.Fatalf("row=%v err=%v", row, err)
		}
	}
}

func BenchmarkGeneratedCreateOne(b *testing.B) {
	c := openBenchClient(b, "1", "postgresql")
	ctx := context.Background()
	tags := []string{"go", "orm", "pg"}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		row, err := c.Account.Create().
			Set(
				query.Account.Email.Set("ada@example.com"),
				query.Account.Name.Set("Ada"),
				query.Account.Tags.Set(tags),
			).
			Do(ctx)
		if err != nil || row == nil {
			b.Fatalf("row=%v err=%v", row, err)
		}
	}
}

func BenchmarkGeneratedBulkCreate1000Postgres(b *testing.B) {
	c := openBenchClient(b, "1", "postgresql")
	ctx := context.Background()
	inputs := make([]query.ItemCreateInput, 1000)
	for i := range inputs {
		inputs[i] = query.ItemCreateInput{Id: i + 1, OwnerId: "u1", Title: "hello", Published: true}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := c.Item.BulkCreate(inputs).BatchSize(500).Do(ctx); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkGeneratedMySQLFixedBulk20000(b *testing.B) {
	c := openBenchClient(b, "mysql_1", "mysql")
	inputs := make([]query.ItemCreateInput, 20000)
	for i := range inputs {
		inputs[i] = query.ItemCreateInput{Id: i + 1, OwnerId: "u1", Title: "hello", Published: true}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := c.Item.BulkCreate(inputs).BatchSize(20000).Do(b.Context()); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkGeneratedBulkCreate1000SQLite(b *testing.B) {
	c := openBenchClient(b, "1", "sqlite")
	ctx := context.Background()
	inputs := make([]query.AccountCreateInput, 1000)
	score := 5
	for i := range inputs {
		inputs[i] = query.AccountCreateInput{
			Id:    fmt.Sprintf("id_%d", i),
			Email: fmt.Sprintf("u%d@example.com", i),
			Score: &score,
			Tags:  []string{"a", "b"},
		}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := c.Account.BulkCreate(inputs).BatchSize(500).Do(ctx); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkGeneratedUpdateOneUnique(b *testing.B) {
	c := openBenchClient(b, "1", "postgresql")
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		row, err := c.Account.Update().
			Where(query.Account.Id.Equals("c0001")).
			Set(query.Account.Name.Set("Ada Lovelace")).
			Do(ctx)
		if err != nil || row == nil {
			b.Fatalf("row=%v err=%v", row, err)
		}
	}
}

func BenchmarkGeneratedUpdateOneNonUnique(b *testing.B) {
	c := openBenchClient(b, "1", "postgresql")
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		row, err := c.Account.Update().
			Where(query.Account.Score.Equals(42)).
			Set(query.Account.Name.Set("Ada Lovelace")).
			Do(ctx)
		if err != nil || row == nil {
			b.Fatalf("row=%v err=%v", row, err)
		}
	}
}

func BenchmarkGeneratedUpdateMany(b *testing.B) {
	c := openBenchClient(b, "1", "postgresql")
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := c.Account.Update().
			Where(query.Account.Score.Gte(10)).
			Set(query.Account.Name.Set("Member")).
			DoMany(ctx); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkGeneratedDeleteOneUnique(b *testing.B) {
	c := openBenchClient(b, "1", "postgresql")
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		row, err := c.Account.Delete().
			Where(query.Account.Id.Equals("c0001")).
			Do(ctx)
		if err != nil || row == nil {
			b.Fatalf("row=%v err=%v", row, err)
		}
	}
}

func BenchmarkGeneratedUpsertOne(b *testing.B) {
	c := openBenchClient(b, "1", "postgresql")
	ctx := context.Background()
	tags := []string{"go", "orm"}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		row, err := c.Account.UpsertOne(ctx,
			query.Account.Email.Equals("ada@example.com"),
			[]query.AccountSetClause{
				query.Account.Id.Set("c0001"),
				query.Account.Email.Set("ada@example.com"),
				query.Account.Name.Set("Ada"),
				query.Account.Tags.Set(tags),
			},
			[]query.AccountSetClause{
				query.Account.Name.Set("Ada Lovelace"),
			},
		)
		if err != nil || row == nil {
			b.Fatalf("row=%v err=%v", row, err)
		}
	}
}

func BenchmarkGeneratedUpsertOneIf(b *testing.B) {
	c := openBenchClient(b, "1", "postgresql")
	ctx := context.Background()
	f := query.Account
	b.ReportAllocs()
	for b.Loop() {
		row, ok, err := c.Account.UpsertOneIf(ctx, f.Email.Equals("ada@example.com"),
			[]query.AccountSetClause{f.Id.Set("c0001"), f.Email.Set("ada@example.com"), f.Score.Set(42)},
			[]query.AccountSetClause{f.Score.SetExcluded()}, f.Score.LtExcluded())
		if err != nil || !ok || row == nil {
			b.Fatal(row, ok, err)
		}
	}
}

func BenchmarkGeneratedMySQLFindMany100Rows(b *testing.B) {
	c := openBenchClient(b, "mysql_100", "mysql")
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		rows, err := c.Account.Query().
			Where(query.Account.Score.Gte(10)).
			OrderBy(query.Account.CreatedAt.Desc()).
			Take(100).
			Do(ctx)
		if err != nil || len(rows) != 100 {
			b.Fatalf("len=%d err=%v", len(rows), err)
		}
	}
}

func BenchmarkGeneratedMySQLFindMany100RowsTextTime(b *testing.B) {
	c := openBenchClient(b, "mysql_100_text", "mysql")
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		rows, err := c.Account.Query().
			Where(query.Account.Score.Gte(10)).
			Take(100).
			Do(ctx)
		if err != nil || len(rows) != 100 {
			b.Fatalf("len=%d err=%v", len(rows), err)
		}
	}
}

func BenchmarkGeneratedMySQLCreateOne(b *testing.B) {
	c := openBenchClient(b, "mysql_1", "mysql")
	ctx := context.Background()
	tags := []string{"go", "orm", "mysql"}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		row, err := c.Account.Create().
			Set(
				query.Account.Email.Set("ada@example.com"),
				query.Account.Name.Set("Ada"),
				query.Account.Tags.Set(tags),
			).
			Do(ctx)
		if err != nil || row == nil {
			b.Fatalf("row=%v err=%v", row, err)
		}
	}
}

func BenchmarkGeneratedMySQLBulkCreate1000(b *testing.B) {
	c := openBenchClient(b, "mysql_1", "mysql")
	ctx := context.Background()
	inputs := make([]query.AccountCreateInput, 1000)
	score := 5
	for i := range inputs {
		inputs[i] = query.AccountCreateInput{
			Id:    fmt.Sprintf("id_%d", i),
			Email: fmt.Sprintf("u%d@example.com", i),
			Score: &score,
			Tags:  []string{"a", "b"},
		}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := c.Account.BulkCreate(inputs).BatchSize(500).Do(ctx); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkGeneratedMySQLUpdateOne(b *testing.B) {
	c := openBenchClient(b, "mysql_1", "mysql")
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := c.Account.Update().
			Where(query.Account.Id.Equals("c0001")).
			Set(query.Account.Name.Set("Ada Lovelace")).
			Do(ctx); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkGeneratedMySQLUpsertOne(b *testing.B) {
	c := openBenchClient(b, "mysql_1", "mysql")
	ctx := context.Background()
	tags := []string{"go", "orm"}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		row, err := c.Account.UpsertOne(ctx,
			query.Account.Email.Equals("ada@example.com"),
			[]query.AccountSetClause{
				query.Account.Id.Set("c0001"),
				query.Account.Email.Set("ada@example.com"),
				query.Account.Name.Set("Ada"),
				query.Account.Tags.Set(tags),
			},
			[]query.AccountSetClause{
				query.Account.Name.Set("Ada Lovelace"),
			},
		)
		if err != nil || row == nil {
			b.Fatalf("row=%v err=%v", row, err)
		}
	}
}

func BenchmarkGeneratedMySQLUpsertOneIf(b *testing.B) {
	c := openBenchClient(b, "mysql_1", "mysql")
	ctx := context.Background()
	f := query.Account
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		row, ok, err := c.Account.UpsertOneIf(ctx, f.Email.Equals("ada@example.com"),
			[]query.AccountSetClause{f.Id.Set("c0001"), f.Email.Set("ada@example.com"), f.Score.Set(42)},
			[]query.AccountSetClause{f.Score.Set(43)}, f.Score.Lt(43))
		if err != nil || !ok || row == nil {
			b.Fatal(row, ok, err)
		}
	}
}

func BenchmarkGeneratedMySQLFindManyIn128(b *testing.B) {
	c := openBenchClient(b, "mysql_1", "mysql")
	ctx := context.Background()
	ids := make([]string, 128)
	for i := range ids {
		ids[i] = fmt.Sprintf("c%04d", i)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		rows, err := c.Account.Query().
			Where(query.Account.Id.In(ids...)).
			Do(ctx)
		if err != nil || len(rows) != 1 {
			b.Fatalf("len=%d err=%v", len(rows), err)
		}
	}
}

func BenchmarkGeneratedGroupBy50Rows(b *testing.B) {
	c := openBenchClient(b, "group50", "mysql")
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		rows, err := c.Account.GroupBy(ctx, []string{query.AccountEmailColumn, query.AccountScoreColumn},
			query.AccountAggregateOption{Fn: "SUM", Field: query.AccountScoreColumn})
		if err != nil || len(rows) != 50 {
			b.Fatalf("len=%d err=%v", len(rows), err)
		}
	}
}

func BenchmarkGeneratedRawRead100(b *testing.B) {
	c := openBenchClient(b, "100", "postgresql")
	ctx := context.Background()
	const statement = "SELECT id, email, name, score, tags, created_at, updated_at FROM accounts"
	type projection struct {
		ID        string    "db:\"id\""
		Email     string    "db:\"email\""
		Name      string    "db:\"name\""
		Score     int       "db:\"score\""
		Tags      string    "db:\"tags\""
		CreatedAt time.Time "db:\"created_at\""
		UpdatedAt time.Time "db:\"updated_at\""
	}
	b.Run("RawRows", func(b *testing.B) {
		for b.Loop() {
			out, err := c.RawRows(ctx, statement)
			if err != nil || len(out) != 100 || out[0]["id"] != "c0000" {
				b.Fatal(len(out), err)
			}
		}
	})
	for _, mode := range []string{"Raw", "RawScan", "Direct"} {
		b.Run(mode, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				var out []projection
				scan := func(rows *sql.Rows) error {
					for rows.Next() {
						var p projection
						if err := rows.Scan(&p.ID, &p.Email, &p.Name, &p.Score, &p.Tags, &p.CreatedAt, &p.UpdatedAt); err != nil {
							return err
						}
						out = append(out, p)
					}
					return rows.Err()
				}
				var err error
				switch mode {
				case "Raw":
					out, err = client.Raw[projection](ctx, c, statement)
				case "RawScan":
					err = c.RawScan(ctx, statement, scan)
				case "Direct":
					rows, e := c.DB().QueryContext(ctx, statement)
					if e != nil {
						b.Fatal(e)
					}
					err = scan(rows)
					rows.Close()
				}
				if err != nil || len(out) != 100 || out[0].ID == "" || out[0].CreatedAt.IsZero() {
					b.Fatal(len(out), err)
				}
			}
		})
	}
}

func openRealSQLiteClient(b *testing.B) *client.Client {
	b.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		b.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	b.Cleanup(func() { _ = db.Close() })
	_, err = db.Exec("CREATE TABLE items (id INTEGER PRIMARY KEY, owner_id TEXT NOT NULL, title TEXT NOT NULL, published INTEGER NOT NULL)")
	if err != nil {
		b.Fatal(err)
	}
	return client.New(db, client.WithDialect("sqlite"))
}

func BenchmarkGeneratedSQLiteRealBulkCreate500(b *testing.B) {
	c := openRealSQLiteClient(b)
	ctx := context.Background()
	inputs := make([]query.ItemCreateInput, 500)
	for i := range inputs {
		inputs[i] = query.ItemCreateInput{Id: i + 1, OwnerId: "u1", Title: "hello", Published: true}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		b.StopTimer()
		if _, err := c.RawExec(ctx, "DELETE FROM items"); err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
		if _, err := c.Item.BulkCreate(inputs).BatchSize(500).Do(ctx); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkGeneratedSQLiteRealUpdateOneByPK(b *testing.B) {
	c := openRealSQLiteClient(b)
	ctx := context.Background()
	inputs := make([]query.ItemCreateInput, 500)
	for i := range inputs {
		inputs[i] = query.ItemCreateInput{Id: i + 1, OwnerId: "u1", Title: "hello", Published: true}
	}
	if _, err := c.Item.BulkCreate(inputs).BatchSize(500).Do(ctx); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	i := 1
	for b.Loop() {
		row, err := c.Item.Update().
			Where(query.Item.Id.Equals(i)).
			Set(query.Item.Title.Set("updated")).
			Do(ctx)
		if err != nil || row == nil {
			b.Fatalf("row=%v err=%v", row, err)
		}
		i++
		if i > 500 {
			i = 1
		}
	}
}

func BenchmarkGeneratedSQLiteRealFindMany100(b *testing.B) {
	c := openRealSQLiteClient(b)
	ctx := context.Background()
	inputs := make([]query.ItemCreateInput, 200)
	for i := range inputs {
		inputs[i] = query.ItemCreateInput{Id: i + 1, OwnerId: "u1", Title: strings.Repeat("x", 16), Published: true}
	}
	if _, err := c.Item.BulkCreate(inputs).BatchSize(200).Do(ctx); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		rows, err := c.Item.Query().
			Where(query.Item.OwnerId.Equals("u1")).
			OrderBy(query.Item.Id.Asc()).
			Take(100).
			Do(ctx)
		if err != nil || len(rows) != 100 {
			b.Fatalf("len=%d err=%v", len(rows), err)
		}
	}
}
`

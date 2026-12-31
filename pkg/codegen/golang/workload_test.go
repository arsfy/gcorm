package golang

import (
	"os"
	"testing"

	"github.com/arsfy/gcorm/pkg/schema/compiler"
)

func TestGeneratedClientWorkload(t *testing.T) {
	read := func(file string) []byte {
		t.Helper()
		src, err := os.ReadFile("testdata/" + file)
		if err != nil {
			t.Fatal(err)
		}
		return src
	}
	result := compiler.CompileFile("workload.gcorm", read("workload.gcorm"))
	if result.HasErrors() {
		t.Fatal(result.Errors)
	}
	testGeneratedClientFiles(t, result.Schema, map[string]string{
		"workload_test.go":        string(read("workload_test.go")),
		"workload_sqlite_test.go": string(read("workload_sqlite_test.go")),
		"optimized_test.go":       string(read("optimized_test.go")),
	})
}

func TestGeneratedBigIntPlaceholders(t *testing.T) {
	for _, variant := range []string{"mysql", "sqlite", "postgresql", "template", "template-postgresql", "split"} {
		t.Run(variant, func(t *testing.T) {
			dialect := variant
			if variant == "template" {
				dialect = "mysql"
			} else if variant == "template-postgresql" || variant == "split" {
				dialect = "postgresql"
			}
			if variant == "template" || variant == "template-postgresql" {
				oldQuery, oldClient := queryTmpl, clientTmpl
				queryTmpl += "\n"
				clientTmpl += "\n"
				defer func() { queryTmpl, clientTmpl = oldQuery, oldClient }()
			}
			src := `datasource db { provider = "` + dialect + `" url = "unused" }
model Item {
 id BigInt @id
 n BigInt
}`
			if variant == "split" {
				src += `
generator client {
 provider = "gco-go"
 features = ["crud"]
 splitClient = true
}`
			}
			result := compiler.CompileFile("in.gcorm", []byte(src))
			if result.HasErrors() {
				t.Fatal(result.Errors)
			}
			testGeneratedClient(t, result.Schema, bigIntPlaceholderTest)
		})
	}
}

const bigIntPlaceholderTest = `package client

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"reflect"
	"strings"
	"sync"
	"testing"

	"example.com/gentest/gen/query"
)

type recorder struct {
	querier
	stmt string
	args []any
}

func (r *recorder) ExecContext(_ context.Context, stmt string, args ...any) (sql.Result, error) {
	r.stmt, r.args = stmt, args
	return driver.RowsAffected(1), nil
}

func TestBigIntPlaceholders(t *testing.T) {
	c := New(nil)
	typed := c.dialect == "postgresql"
	if typed {
		c = New(nil, WithDialect("mysql"))
	}
	r := new(recorder)
	c.executor = r
	ctx := context.Background()
	f := query.Item
	ids := make([]int64, 1024)
	for i := range ids {
		ids[i] = int64(1_000_000 + i)
	}
	in, notIn := f.Id.In(ids...), f.Id.NotIn(ids...)
	clear(ids)
	for _, w := range []query.ItemWhereClause{in, notIn} {
		if _, err := c.Item.UpdateMany(ctx, []query.ItemWhereClause{w, f.N.Lt(9)}, f.N.Set(7)); err != nil {
			t.Fatal(err)
		}
		if strings.Count(r.stmt, "?") != 1026 || !strings.Contains(r.stmt, " "+w.Operator+" (") || len(r.args) != 1026 ||
			r.args[0] != int64(7) || r.args[1] != int64(1_000_000) || r.args[1024] != int64(1_001_023) || r.args[1025] != int64(9) {
			t.Fatal(r.stmt, r.args)
		}
	}
	measure := func(w query.ItemWhereClause) float64 {
		return testing.AllocsPerRun(10, func() {
			if _, err := c.Item.DeleteMany(ctx, w); err != nil {
				t.Fatal(err)
			}
		})
	}
	if short, long := measure(f.Id.In(1)), measure(in); long > short+5 {
		t.Fatalf("reused IN reboxed IDs: 1=%.0f 1024=%.0f", short, long)
	}
	pg := New(nil, WithDialect("postgresql"))
	pg.executor = r
	if _, err := pg.Item.DeleteMany(ctx, notIn); err != nil || !strings.Contains(r.stmt, "<> ALL($1::bigint[])") ||
		len(r.args) != 1 || !strings.HasPrefix(r.args[0].(string), "{1000000,1000001,") {
		t.Fatal(err, r.stmt, r.args)
	}
	if typed {
		return
	}
	// A mixed list must still use ordinary bindings, including SQL NULL.
	values := in.Value.([]any)
	values[1] = nil
	if _, err := pg.Item.DeleteMany(ctx, in); err != nil || len(r.args) != 1024 || r.args[1] != nil {
		t.Fatal(err, r.stmt, r.args)
	}
}

func TestShortenedInt64In(t *testing.T) {
	f := query.Item
	ids := make([]int64, 128)
	for i := range ids {
		ids[i] = int64(i + 1)
	}
	for _, dialect := range []string{"postgresql", "mysql", "sqlite"} {
		c := New(nil, WithDialect(dialect))
		r := new(recorder)
		c.executor = r
		for _, build := range []func(...int64) query.ItemWhereClause{f.Id.In, f.Id.NotIn} {
			w := build(ids...)
			snapshot, ok := w.Value.([]int64)
			if !ok {
				snapshot = ids // Also accept manually supplied typed slices.
			}
			run := func(clause query.ItemWhereClause) (string, []any) {
				t.Helper()
				if _, err := c.Item.DeleteMany(t.Context(), f.N.Gt(7), clause, f.N.Lt(9)); err != nil {
					t.Fatal(dialect, clause.Operator, err)
				}
				return r.stmt, r.args
			}
			for _, n := range []int{127, 1, 0} {
				w.Value = snapshot[:n]
				wantSQL, wantArgs := run(build(ids[:n]...))
				if sql, args := run(w); sql != wantSQL || !reflect.DeepEqual(args, wantArgs) {
					t.Fatal(dialect, w.Operator, n, sql, args)
				}
			}
		}
	}
}

func TestCrossDialectBindings(t *testing.T) {
	if New(nil).dialect != "postgresql" {
		return
	}
	f := query.Item
	ids := make([]int64, 1024)
	for i := range ids {
		ids[i] = int64(1_000_000 + i)
	}
	for _, dialect := range []string{"mysql", "sqlite"} {
		c := New(nil, WithDialect(dialect))
		r := new(recorder)
		c.executor = r
		in, out := f.Id.In(ids...), f.N.NotIn(ids...)
		snapshot := in.Value.([]int64)
		snapshot[512] = -1 << 63
		where := f.AND(f.Id.Gt(7), in, out, f.N.Lt(9))
		run := func() {
			if _, err := c.Item.DeleteMany(t.Context(), where); err != nil {
				t.Fatal(err)
			}
			if len(r.args) != 2050 || r.args[0] != int64(7) || r.args[513] != snapshot[512] ||
				r.args[1537] != ids[512] || r.args[2049] != int64(9) {
				t.Fatal(dialect, "incorrect or stale IN bindings")
			}
		}
		run()
		run()
		if n := testing.AllocsPerRun(10, run); n > 20 {
			t.Fatalf("%s: repeated predicates used %.0f allocations", dialect, n)
		}
		snapshot[512] = 1<<63 - 1
		run()
	}
}

func TestConcurrentInt64Bindings(t *testing.T) {
	c := New(nil, WithDialect("sqlite"))
	var wg sync.WaitGroup
	for k := range 6 {
		wg.Go(func() {
			ids := make([]int64, 256)
			ids[128] = int64(k + 1000)
			w := query.Item.Id.In(ids...)
			for range 32 {
				var b strings.Builder
				var args []any
				idx := 0
				if err := appendPredicate(&b, c, w, &idx, &args, quoteItemField, nil, false); err != nil ||
					len(args) != len(ids) || args[128] != ids[128] {
					t.Errorf("incorrect concurrent binding: %v", err)
					return
				}
			}
		})
	}
	wg.Wait()
}
`

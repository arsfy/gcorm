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
	for _, variant := range []string{"mysql", "sqlite", "template"} {
		t.Run(variant, func(t *testing.T) {
			dialect := variant
			if variant == "template" {
				dialect = "mysql"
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
	"strings"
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
	// A mixed list must still use ordinary bindings, including SQL NULL.
	values := in.Value.([]any)
	values[1] = nil
	if _, err := pg.Item.DeleteMany(ctx, in); err != nil || len(r.args) != 1024 || r.args[1] != nil {
		t.Fatal(err, r.stmt, r.args)
	}
}
`

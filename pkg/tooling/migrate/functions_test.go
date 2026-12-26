package migrate

import (
	"strings"
	"testing"

	"github.com/arsfy/gcorm/pkg/schema/ir"
)

func TestFunctionDiff(t *testing.T) {
	f := &ir.Function{Schema: "inbox", Name: "Test", DBName: "test", Body: "SELECT 'a  b';", Language: "sql", Returns: "text"}
	old := &ir.Schema{Functions: []*ir.Function{f}}
	edit := *f
	edit.Body = "SELECT 'a b';"
	next := &ir.Schema{Functions: []*ir.Function{&edit}}
	gen := DDLGenerator{Dialect: "postgresql", Schema: next}
	cs := Diff(old, next)
	if len(cs.Changes) != 1 || cs.Changes[0].Type != ReplaceFunction || !strings.Contains(gen.GenerateDown(cs), f.Body) {
		t.Fatal(cs, gen.GenerateDown(cs))
	}
	edit.Returns = "void"
	if cs := Diff(old, next); cs.Err == nil || gen.GenerateUp(cs) != "" {
		t.Fatal(cs)
	}
	edit.Returns = "text"
	edit.Parameters = []ir.Parameter{{Name: "x", Type: "bigint"}}
	if cs := Diff(old, next); len(cs.Changes) != 2 || !strings.Contains(gen.GenerateUp(cs), `DROP FUNCTION "inbox"."test"();`) {
		t.Fatal(cs)
	}
	f.External = true
	if cs := Diff(old, nil); len(cs.Changes) != 0 {
		t.Fatal(cs)
	}
}

func TestPostgresMigrationFunctionSnapshot(t *testing.T) {
	p := openPostgresMigrationDB(t)
	const source = `function Echo {
 schema="{{b}}"
 name="echo"
 parameters=[param("msg","text")]
 returns="text"
 language="plpgsql"
 body="BEGIN /* ; $gco$ */ PERFORM $$hi;$$; RETURN msg || 'a  b'; END;"
 }`
	a := p.schema(source)
	b := p.schema(strings.Replace(source, "a  b", "c", 1))
	apply := func(script string) {
		t.Helper()
		if err := applyMigrationSQL(t.Context(), p.db, "postgresql", script); err != nil {
			t.Fatal(err)
		}
	}
	gen := DDLGenerator{Dialect: "postgresql", Schema: a}
	apply(gen.GenerateUp(Diff(nil, a)))
	p.check("xa  b", "SELECT echo('x')")
	gen.Schema = b
	cs := Diff(a, b)
	apply(gen.GenerateUp(cs))
	p.check("xc", "SELECT echo('x')")
	apply(gen.GenerateDown(cs))
	p.check("xa  b", "SELECT echo('x')")
	p.exec("DROP FUNCTION echo(text)")
	p.exec("CREATE FUNCTION echo(msg text) RETURNS text LANGUAGE sql AS 'SELECT msg'")
	if err := applyMigrationSQL(t.Context(), p.db, "postgresql", gen.GenerateUp(cs)); err == nil {
		t.Fatal("replaced unowned function")
	}
	p.check("x", "SELECT echo('x')")
}

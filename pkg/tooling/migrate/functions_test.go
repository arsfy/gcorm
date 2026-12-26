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
	for _, alter := range []struct{ change, reset string }{
		{"COST 7", "COST 100"},
		{"SECURITY DEFINER", "SECURITY INVOKER"},
		{"SET search_path TO public", "RESET ALL"},
		{"STABLE", "VOLATILE"},
	} {
		p.exec("ALTER FUNCTION echo(text) " + alter.change)
		if err := applyMigrationSQL(t.Context(), p.db, "postgresql", gen.GenerateUp(cs)); err == nil || !strings.Contains(err.Error(), "echo") {
			t.Fatalf("migration should reject %s: %v", alter.change, err)
		}
		p.exec("ALTER FUNCTION echo(text) " + alter.reset)
		p.check("xa  b", "SELECT echo('x')")
	}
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

func TestFunctionDiffCheckDependency(t *testing.T) {
	f := &ir.Function{Name: "Allowed", Schema: "app", DBName: "is_valid", Language: "sql", Returns: "boolean", Body: "SELECT true"}
	c := &ir.Check{Name: "acceptable", Expression: "id > 0"}
	m := &ir.Model{Name: "Item", Fields: []*ir.Field{testField("id", "Int")}, Checks: []*ir.Check{c}}
	next := &ir.Schema{Models: []*ir.Model{m}, Functions: []*ir.Function{f}}
	for _, expr := range []string{`"app"."is_valid"()`, `app.IS_VALID ()`, `is_valid() AND id>0`} {
		c.Expression = expr
		cs := Diff(nil, next)
		if cs.Err == nil || !strings.Contains(cs.Err.Error(), "acceptable") || !strings.Contains(cs.Err.Error(), "is_valid") {
			t.Fatalf("unchecked function dependency %q: %v", expr, cs.Err)
		}
		if cs := Diff(&ir.Schema{Functions: next.Functions}, next); cs.Err != nil {
			t.Fatalf("existing function %q: %v", expr, cs.Err)
		}
	}
	c.Expression = `'is_valid()' <> '' AND id > 0`
	if cs := Diff(nil, next); cs.Err != nil {
		t.Fatalf("string literal confused with function: %v", cs.Err)
	}
}

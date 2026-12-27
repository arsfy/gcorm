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
	// Renaming a parameter while keeping input types identical cannot use CREATE OR REPLACE blindly.
	paramOld := &ir.Function{Schema: "inbox", Name: "ParamFn", DBName: "param_fn", Parameters: []ir.Parameter{{Name: "p_old", Type: "bigint"}}, Body: "SELECT p_old;", Language: "sql", Returns: "bigint"}
	paramNew := *paramOld
	paramNew.Parameters = []ir.Parameter{{Name: "p_new", Type: "bigint"}}
	paramNew.Body = "SELECT p_new;"
	if cs := Diff(&ir.Schema{Functions: []*ir.Function{paramOld}}, &ir.Schema{Functions: []*ir.Function{&paramNew}}); cs.Err == nil || !strings.Contains(cs.Err.Error(), "parameter names") || gen.GenerateUp(cs) != "" {
		t.Fatalf("expected parameter rename rejection, got %+v", cs)
	}
	// Multiple replaced functions restore in dependency order during down migration.
	depOld := &ir.Function{Schema: "inbox", Name: "Base", DBName: "base", Body: "SELECT 1;", Language: "sql", Returns: "integer"}
	depNew := *depOld
	depNew.Body = "SELECT 2;"
	useOld := &ir.Function{Schema: "inbox", Name: "Top", DBName: "top", Body: "SELECT inbox.base();", Language: "sql", Returns: "integer", DependsOn: []string{"Base"}}
	useNew := *useOld
	useNew.Body = "SELECT inbox.base() + 1;"
	downRepl := DDLGenerator{Dialect: "postgresql"}.GenerateDown(Diff(
		&ir.Schema{Functions: []*ir.Function{useOld, depOld}},
		&ir.Schema{Functions: []*ir.Function{&useNew, &depNew}},
	))
	requireOrder(t, downRepl, `CREATE OR REPLACE FUNCTION "inbox"."base"`, `CREATE OR REPLACE FUNCTION "inbox"."top"`)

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

func functionMigrationSchemas(origin, target string) (initial, old, next *ir.Schema) {
	helper := &ir.Function{
		Name: "Helper", DBName: "helper", Language: "sql", Returns: "boolean", Body: "SELECT true",
	}
	caller := &ir.Function{
		Name: "Caller", DBName: "caller", Language: "sql", Returns: "integer",
		Body: `SELECT n FROM "` + origin + `"."Item" WHERE helper()`, DependsOn: []string{"Helper"},
	}
	edited := *caller
	edited.Body, edited.DependsOn = "SELECT 1", nil
	seq := testFieldWithDefault("seq", "Int", &ir.DefaultValue{IsFunction: true, FuncName: "autoincrement"})
	before := &ir.Model{
		Name: "Item", Schema: origin, Fields: []*ir.Field{testField("n", "Int"), seq},
		Checks:           []*ir.Check{{Name: "valid", Expression: "helper()"}},
		UnmanagedIndexes: []string{"external"},
	}
	after := &ir.Model{
		Name: "Item", Schema: target, Fields: []*ir.Field{testField("n", "BigInt"), testFieldOptional("seq", "Int")},
		UnmanagedIndexes: []string{"external"},
	}
	initial = &ir.Schema{Functions: []*ir.Function{helper}}
	old = &ir.Schema{Functions: []*ir.Function{helper, caller}, Models: []*ir.Model{before}}
	next = &ir.Schema{Functions: []*ir.Function{&edited}, Models: []*ir.Model{after}}
	return initial, old, next
}

func TestFunctionMigrationDependencyOrder(t *testing.T) {
	_, old, next := functionMigrationSchemas("origin", "target")
	g := DDLGenerator{Dialect: "postgresql", Schema: next}
	cs := Diff(old, next)
	requireOrder(t, g.GenerateUp(cs), "DROP CONSTRAINT", "DROP FUNCTION", "CREATE OR REPLACE FUNCTION")
	requireOrder(t, g.GenerateDown(cs), `CREATE FUNCTION "helper"`, "TYPE ", `SET SCHEMA "origin"`, "CREATE OR REPLACE FUNCTION", old.Functions[1].Body)
	old.Models[0].UnmanagedIndexes = nil
	requireOrder(t, g.GenerateUp(Diff(old, nil)), "DROP TABLE", "DROP FUNCTION")
}

func TestPostgresMigrationFunctionDependencies(t *testing.T) {
	p := openPostgresMigrationDB(t)
	initial, old, next := functionMigrationSchemas(p.base, p.base+"_target")
	p.migrate(nil, initial)
	p.migrate(initial, old)
	p.exec(`INSERT INTO "Item"(n) VALUES (42)`)
	p.migrate(old, next)
	const registry = `SELECT ns FROM __gco_unmanaged_indexes WHERE tbl='Item' AND idx='external'`
	p.check(next.Models[0].Schema, registry)
	p.check("1", "SELECT caller()")
	p.down(old, next)
	p.check(p.base, registry)
	p.check("42", "SELECT caller()")
	p.check("YES", "SELECT is_identity FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='Item' AND column_name='seq'")
}

func TestFunctionOrderForIndexesAndDefaults(t *testing.T) {
	f := &ir.Function{Name: "Score", Schema: "app", DBName: "score", Language: "sql", Returns: "integer", Body: "SELECT 1"}
	model := func() *ir.Model { return testModel("Item", testField("id", "Int")) }
	for _, kind := range []string{"expression", "predicate", "default"} {
		m := model()
		switch kind {
		case "expression":
			m.Indexes = []*ir.Index{{Name: "by_score", Fields: []string{"id"}, Columns: []ir.IndexColumn{{Field: "id", Expression: `"app"."score"() + id`}}}}
		case "predicate":
			m.Indexes = []*ir.Index{{Name: "by_score", Fields: []string{"id"}, Where: "id > app.SCORE ()"}}
		case "default":
			m.Fields[0].Default = &ir.DefaultValue{IsFunction: true, FuncName: "dbgenerated", FuncArgs: []string{"app.score /* note */ ()"}}
		}
		next := testSchema(m)
		next.Functions = []*ir.Function{f}
		for _, prev := range []*ir.Schema{nil, testSchema(model()), testSchema(testModel("Item"))} {
			if cs := Diff(prev, next); cs.Err == nil || !strings.Contains(cs.Err.Error(), "new function score") {
				t.Fatalf("%s: %v", kind, cs.Err)
			}
		}
		if cs := Diff(&ir.Schema{Functions: next.Functions}, next); cs.Err != nil {
			t.Fatal(cs.Err)
		}
	}
}

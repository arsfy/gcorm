package migrate

import (
	"strings"
	"testing"

	"github.com/arsfy/gcorm/pkg/schema/ir"
)

func TestFunctionDiff(t *testing.T) {
	f := &ir.Function{Schema: "aux", Name: "Test", DBName: "test", Body: "SELECT 'a  b';", Language: "sql", Returns: "text"}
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
	paramOld := &ir.Function{Schema: "aux", Name: "ParamFn", DBName: "param_fn", Parameters: []ir.Parameter{{Name: "p_old", Type: "bigint"}}, Body: "SELECT p_old;", Language: "sql", Returns: "bigint"}
	paramNew := *paramOld
	paramNew.Parameters = []ir.Parameter{{Name: "p_new", Type: "bigint"}}
	paramNew.Body = "SELECT p_new;"
	if cs := Diff(&ir.Schema{Functions: []*ir.Function{paramOld}}, &ir.Schema{Functions: []*ir.Function{&paramNew}}); cs.Err == nil || !strings.Contains(cs.Err.Error(), "parameter names") || gen.GenerateUp(cs) != "" {
		t.Fatalf("expected parameter rename rejection, got %+v", cs)
	}
	// Multiple replaced functions restore in dependency order during down migration.
	depOld := &ir.Function{Schema: "aux", Name: "Base", DBName: "base", Body: "SELECT 1;", Language: "sql", Returns: "integer"}
	depNew := *depOld
	depNew.Body = "SELECT 2;"
	useOld := &ir.Function{Schema: "aux", Name: "Top", DBName: "top", Body: "SELECT aux.base();", Language: "sql", Returns: "integer", DependsOn: []string{"Base"}}
	useNew := *useOld
	useNew.Body = "SELECT aux.base() + 1;"
	downRepl := DDLGenerator{Dialect: "postgresql"}.GenerateDown(Diff(
		&ir.Schema{Functions: []*ir.Function{useOld, depOld}},
		&ir.Schema{Functions: []*ir.Function{&useNew, &depNew}},
	))
	requireOrder(t, downRepl, `CREATE OR REPLACE FUNCTION "aux"."base"`, `CREATE OR REPLACE FUNCTION "aux"."top"`)

	edit.Returns = "text"
	edit.Parameters = []ir.Parameter{{Name: "x", Type: "bigint"}}
	if cs := Diff(old, next); len(cs.Changes) != 2 || !strings.Contains(gen.GenerateUp(cs), `DROP FUNCTION "aux"."test"();`) {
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
		{"STRICT", "CALLED ON NULL INPUT"},
		{"PARALLEL SAFE", "PARALLEL UNSAFE"},
		{"PARALLEL RESTRICTED", "PARALLEL UNSAFE"},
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
		requireOrder(t, postgresUp(nil, next), "CREATE TABLE", "CREATE FUNCTION", "ADD CONSTRAINT", "CHECK ("+expr+")")
		requireOrder(t, postgresDown(nil, next), "DROP CONSTRAINT", "DROP FUNCTION", "DROP TABLE")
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
			if kind == "default" {
				requireOrder(t, postgresUp(prev, next), "CREATE FUNCTION", "DEFAULT app.score")
				continue
			}
			if cs := Diff(prev, next); cs.Err == nil || !strings.Contains(cs.Err.Error(), "new function score") {
				t.Fatalf("%s: %v", kind, cs.Err)
			}
		}
		if cs := Diff(&ir.Schema{Functions: next.Functions}, next); cs.Err != nil {
			t.Fatal(cs.Err)
		}
	}
}

func TestFunctionVolatilityDiff(t *testing.T) {
	f := &ir.Function{Schema: "aux", Name: "Score", DBName: "score", Language: "sql", Body: "SELECT 1", Returns: "integer"}
	before := &ir.Schema{Functions: []*ir.Function{f}}
	edit := *f
	after := &ir.Schema{Functions: []*ir.Function{&edit}}
	gen := DDLGenerator{Dialect: "postgresql", Schema: after}
	edit.Volatility = "Volatile"
	if cs := Diff(before, after); cs.Err != nil || len(cs.Changes) != 0 || gen.functionObject(f).digest != gen.functionObject(&edit).digest {
		t.Fatal("default changed", cs)
	}
	for _, v := range []string{"Stable", "Immutable"} {
		edit.Volatility = v
		cs := Diff(before, after)
		if cs.Err != nil || len(cs.Changes) != 1 || cs.Changes[0].Type != ReplaceFunction ||
			!strings.Contains(gen.GenerateUp(cs), "LANGUAGE sql "+strings.ToUpper(v)) || gen.functionObject(f).digest == gen.functionObject(&edit).digest {
			t.Fatal(cs)
		}
	}
	edit.Volatility = "invalid"
	if cs := Diff(before, after); cs.Err == nil || gen.GenerateUp(cs) != "" {
		t.Fatal(cs)
	}
}

func TestPostgresMigrationFunctionVolatility(t *testing.T) {
	const fn = `function Score {
 schema="{{b}}"
 name="score"
 parameters=[param("n","integer")]
 returns="integer"
 language="plpgsql"
 volatility=Immutable
 body="BEGIN RETURN n + 1; END;"
 }
 `
	const base = `model Item {
 id Int @id
 rank Int @map("rank_num")
 }`
	const indexed = `model Item {
 id Int @id
 rank Int @map("rank_num")
 @@index([rank],name:"by_score",expression:"{{b}}.score(rank_num)")
 @@index([rank],name:"high_scores",where:"{{b}}.score(rank_num) > 1")
 }`
	for _, existing := range []bool{false, true} {
		t.Run(map[bool]string{false: "new", true: "existing"}[existing], func(t *testing.T) {
			p := openPostgresMigrationDB(t)
			var old *ir.Schema
			if existing {
				old = p.schema(base)
				p.migrate(nil, old)
				p.exec(`INSERT INTO "Item" VALUES (1, 4)`)
			}
			next := p.schema(fn + indexed)
			cs := p.migrate(old, next)
			if cs.Err != nil {
				t.Fatal(cs.Err)
			}
			p.check("i", "SELECT provolatile FROM pg_proc WHERE oid='score(integer)'::regprocedure")
			p.check("2", "SELECT count(*) FROM pg_index WHERE indexrelid IN ('by_score'::regclass,'high_scores'::regclass)")
			parallel := p.schema(strings.Replace(fn, "volatility=Immutable", "volatility=Immutable\n parallel=Safe", 1) + indexed)
			p.migrate(next, parallel)
			p.check("s", "SELECT proparallel FROM pg_proc WHERE oid='score(integer)'::regprocedure")
			p.down(next, parallel)
			p.check("u", "SELECT proparallel FROM pg_proc WHERE oid='score(integer)'::regprocedure")
			// The replacement and both index rebuilds must also work in reverse.
			changed := p.schema(strings.NewReplacer("n + 1", "n + 2", "by_score", "by_score2", "high_scores", "high_scores2").Replace(fn + indexed))
			p.migrate(next, changed)
			p.check("6", "SELECT score(4)")
			p.down(next, changed)
			p.check("5", "SELECT score(4)")
			stable := p.schema(strings.Replace(fn, "Immutable", "Stable", 1) + base)
			p.migrate(next, stable)
			p.check("s", "SELECT provolatile FROM pg_proc WHERE oid='score(integer)'::regprocedure")
			p.down(next, stable)
			p.check("i", "SELECT provolatile FROM pg_proc WHERE oid='score(integer)'::regprocedure")
			p.down(old, next)
			p.check("true", "SELECT to_regprocedure('score(integer)') IS NULL")
			if existing {
				p.check("4", `SELECT rank_num FROM "Item"`)
			}
		})
	}
}

func TestPostgresMigrationIndexedFunctionDependency(t *testing.T) {
	p := openPostgresMigrationDB(t)
	const defs = `
function Adjust {
 schema="{{b}}"
 name="adjust"
 parameters=[param("n","integer")]
 returns="integer"
 language="sql"
 volatility=Immutable
 body="SELECT n + 1"
}
function Measure {
 schema="{{b}}"
 name="measure"
 parameters=[param("n","integer")]
 returns="integer"
 language="plpgsql"
 volatility=Immutable
 dependsOn=[Adjust]
 body="BEGIN RETURN {{b}}.adjust(n); END;"
}
`
	const table = `model Item {
 id Int @id
 @@index([id],name:"by_measure",expression:"{{b}}.measure(id)")
 }`
	before := p.schema(defs + table)
	p.migrate(nil, before)
	p.exec(`INSERT INTO "Item" VALUES (1)`)
	after := p.schema(strings.Replace(defs+table, "n + 1", "n + 2", 1))
	g := DDLGenerator{Dialect: "postgresql", Schema: after}
	err := applyMigrationSQL(t.Context(), p.db, "postgresql", g.GenerateUp(Diff(before, after)))
	if err == nil || !strings.Contains(err.Error(), "by_measure") {
		t.Fatalf("indexed caller did not block replacement: %v", err)
	}
	p.check("2", "SELECT measure(1)")
	rebuilt := p.schema(strings.NewReplacer("n + 1", "n + 2", "by_measure", "by_measure2").Replace(defs + table))
	p.migrate(before, rebuilt)
	p.check("3", "SELECT measure(1)")
	p.down(before, rebuilt)
	p.check("2", "SELECT measure(1)")
}

func TestPostgresFunctionExecutionOptions(t *testing.T) {
	p := openPostgresMigrationDB(t)
	const src = `function Zero {
 schema="{{b}}"
 name="zero_if_null"
 parameters=[param("n","integer")]
 returns="integer"
 language="sql"
 volatility=Immutable
 body="SELECT coalesce(n, 0)"
 }`
	before := p.schema(src)
	p.migrate(nil, before)
	const flags = "SELECT proisstrict::text || ':' || proparallel::text FROM pg_proc WHERE oid='zero_if_null(integer)'::regprocedure"
	p.check("false:u", flags)
	p.check("0", "SELECT zero_if_null(NULL)")
	gen := DDLGenerator{Dialect: "postgresql"}
	digest := gen.functionObject(before.Functions[0]).digest
	for _, tc := range []struct{ options, flags, value string }{
		{"strict=true", "true:u", "true"},
		{"parallel=Safe", "false:s", "false"},
		{"strict=true\n parallel=Restricted", "true:r", "true"},
		{"strict=false\n parallel=Unsafe", "false:u", "false"},
	} {
		after := p.schema(strings.Replace(src, " body=", tc.options+"\n body=", 1))
		cs := p.migrate(before, after)
		same := tc.flags == "false:u"
		if cs.Err != nil || same != (len(cs.Changes) == 0) || same != (gen.functionObject(after.Functions[0]).digest == digest) {
			t.Fatal(tc, cs)
		}
		p.check(tc.flags, flags)
		p.check(tc.value, "SELECT zero_if_null(NULL) IS NULL")
		if !same {
			p.down(before, after)
			p.check("false:u", flags)
			p.check("0", "SELECT zero_if_null(NULL)")
		}
	}
}

func TestPostgresFunctionTableExpressions(t *testing.T) {
	const defs = `
function Allowed {
 schema="{{b}}"
 name="allowed"
 parameters=[param("n","bigint")]
 returns="boolean"
 language="sql"
 strict=true
 parallel=Safe
 volatility=Immutable
 body="SELECT n > 0"
}
function Initial {
 schema="{{b}}"
 name="initial_value"
 parameters=[]
 returns="integer"
 language="sql"
 volatility=Stable
 parallel=Restricted
 dependsOn=[Item]
 body="SELECT coalesce(max(id), 0) + 7 FROM {{b}}.items"
}
`
	const target = `model Item {
 id Int @id
 score BigInt @map("item_score") @default(dbgenerated("{{b}}.initial_value()"))
 @@map("items")
 @@check(name:"valid_score",expression:"{{b}}.allowed(item_score)")
 @@index([score],name:"by_score")
 }`
	for _, tc := range []struct{ name, oldField string }{
		{"fresh", ""}, {"add", " "}, {"default", "score BigInt @map(\"item_score\") @default(3)"}, {"type", "score Int @map(\"item_score\") @default(3)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := openPostgresMigrationDB(t)
			var old *ir.Schema
			if tc.oldField != "" {
				old = p.schema("model Item {\n id Int @id\n " + tc.oldField + "\n @@map(\"items\")\n }")
				p.migrate(nil, old)
				p.exec("INSERT INTO items(id) VALUES(1)")
			}
			next := p.schema(target + defs)
			cs := p.migrate(old, next)
			if cs.Err != nil {
				t.Fatal(cs.Err)
			}
			if tc.name == "add" {
				p.check("8", "SELECT item_score FROM items WHERE id=1")
			}
			if tc.name == "default" || tc.name == "type" {
				p.check("3", "SELECT item_score FROM items WHERE id=1")
			}
			p.exec("INSERT INTO items(id) VALUES(2)")
			want := "8"
			if old == nil {
				want = "7"
			}
			p.check(want, "SELECT item_score FROM items WHERE id=2")
			p.expectError("23514", "INSERT INTO items VALUES(3,0)")
			switched := p.schema(strings.NewReplacer("initial_value", "next_value", "allowed", "accepted").Replace(target + defs))
			p.migrate(next, switched)
			p.check("true", "SELECT to_regprocedure('initial_value()') IS NULL AND to_regprocedure('allowed(bigint)') IS NULL")
			p.down(next, switched)
			p.expectError("23514", "INSERT INTO items VALUES(3,0)")
			p.exec("INSERT INTO items(id) VALUES(3)")
			p.check("9", "SELECT item_score FROM items WHERE id=3")
			p.down(old, next)
			p.check("true", "SELECT to_regprocedure('initial_value()') IS NULL AND to_regprocedure('allowed(bigint)') IS NULL")
			if tc.name == "default" || tc.name == "type" {
				p.exec("INSERT INTO items(id) VALUES(4)")
				p.check("3", "SELECT item_score FROM items WHERE id=4")
			}
		})
	}
}

func TestPostgresFunctionColumnOrdering(t *testing.T) {
	p := openPostgresMigrationDB(t)
	const base = `model Sample {
 id Int @id
 @@map("samples")
 }`
	const fn = `function ReadScore {
 schema="{{b}}"
 name="read_score"
 parameters=[]
 returns="integer"
 language="sql"
 dependsOn=[Sample]
 body="SELECT max(score + extra) FROM {{b}}.samples"
 }
 function StartScore {
 schema="{{b}}"
 name="start_score"
 parameters=[]
 returns="integer"
 language="sql"
 dependsOn=[Sample]
 body="SELECT max(id)+2 FROM {{b}}.samples"
 }
 `
	const columns = `score Int @default(dbgenerated("{{b}}.start_score()"))
 extra Int @default(dbgenerated("{{b}}.start_score()"))
 @@index([score],name:"by_score")
 @@check(name:"positive",expression:"score > 0")
 `
	a := p.schema(base)
	b := p.schema(fn + strings.Replace(base, "@@map", columns+"@@map", 1))
	p.migrate(nil, a)
	p.exec("INSERT INTO samples VALUES(7)")
	requireOrder(t, postgresUp(a, b), `."start_score"() RETURNS`, `ADD COLUMN "score"`, `."read_score"() RETURNS`)
	requireOrder(t, postgresDown(a, b), `."read_score"();`, `DROP COLUMN "score"`, `."start_score"();`)
	p.migrate(a, b)
	p.check("18", "SELECT read_score()")
	p.down(a, b)
	p.check("7", "SELECT id FROM samples")
	p.check("true", "SELECT to_regprocedure('read_score()') IS NULL AND to_regprocedure('start_score()') IS NULL")
}

func TestPostgresFunctionCheckRevalidation(t *testing.T) {
	p := openPostgresMigrationDB(t)
	const src = `function Valid {
 schema="{{b}}"
 name="valid"
 parameters=[param("n","integer")]
 returns="boolean"
 language="sql"
 body="SELECT n > 5"
 }
 model Sample {
 id Int @id
 @@map("samples")
 @@check(name:"acceptable",expression:"{{b}}.valid(id)")
 @@check(name:"unrelated",expression:"id < 100")
 }`
	a := p.schema(src)
	b := p.schema(strings.Replace(src, "n > 5", "n > 10", 1))
	p.migrate(nil, a)
	p.exec("INSERT INTO samples VALUES(9)")
	up := postgresUp(a, b)
	requireOrder(t, up, "DROP CONSTRAINT", "CREATE OR REPLACE FUNCTION", "ADD CONSTRAINT")
	requireOrder(t, postgresDown(a, b), "DROP CONSTRAINT", "CREATE OR REPLACE FUNCTION", "ADD CONSTRAINT")
	if strings.Contains(up, "unrelated") {
		t.Fatal(up)
	}
	p.expectError("23514", up)
	p.check("true", "SELECT valid(9)")
	p.exec("UPDATE samples SET id=11")
	p.migrate(a, b)
	p.expectError("23514", "INSERT INTO samples VALUES(9)")
	p.down(a, b)
	p.exec("INSERT INTO samples VALUES(9)")
}

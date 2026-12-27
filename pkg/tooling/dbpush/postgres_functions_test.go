package dbpush

import (
	"strings"
	"testing"
	"testing/fstest"
)

func TestPostgresPushFunctions(t *testing.T) {
	p := openPostgresPushDB(t)
	const schema = `model ImportRow {
 id BigInt @id @identity(Always)
 slot BigInt
 sourceKey BigInt @unique @map("source_key")
 @@schema("{{b}}_aux")
 @@map("import_row")
 }
 function Summary {
 schema="{{b}}_aux"
 name="summary"
 parameters=[]
 returns="bigint"
 language="sql"
 body="SELECT {{b}}_aux.put_row(1);"
 dependsOn=[ReadRow]
 }
 function PutRow {
 schema="{{b}}_aux"
 name="put_row"
 parameters=[param("p_slot","int8"),param("p_key","bigint")]
 returns="void"
 language="plpgsql"
 body=sqlFile("put_row.sql")
 dependsOn=[ImportRow]
 }
 function ReadRow {
 schema="{{b}}_aux"
 name="put_row"
 parameters=[param("slot","bigint")]
 returns="bigint"
 language="sql"
 body="SELECT slot;"
 }`
	const putRow = `BEGIN
 -- comment ; $$ $gco$
 PERFORM $msg$hello ' ;$msg$;
 INSERT INTO {{b}}_aux.import_row(slot,source_key) VALUES (p_slot,p_key) ON CONFLICT(source_key) DO NOTHING;
 END;`
	files := triggerFS(p.content(schema))
	ns := p.base + "_aux."
	files["put_row.sql"] = &fstest.MapFile{Data: []byte(strings.ReplaceAll(putRow, "{{b}}", p.base))}
	opts := Options{SchemaFS: files, DatabaseURL: p.dsn}
	push := func() *Result {
		t.Helper()
		result, err := Push(t.Context(), p.db, opts)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	push()
	if r := push(); !r.Noop {
		t.Fatal(r.Statements)
	}
	call := "SELECT " + ns + "put_row(7,42)"
	p.exec(call)
	p.exec(call)
	p.check("1", "SELECT count(*) FROM "+ns+"import_row")
	tx, err := p.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec("SELECT " + ns + "put_row(7,43)"); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	p.check("1", "SELECT count(*) FROM "+ns+"import_row")
	name := ns + "put_row(bigint,bigint)"
	p.exec("REVOKE EXECUTE ON FUNCTION " + name + " FROM PUBLIC")
	query := "SELECT oid::text||':'||proacl::text FROM pg_proc WHERE oid='" + name + "'::regprocedure"
	var before string
	if err := p.db.QueryRow(query).Scan(&before); err != nil {
		t.Fatal(err)
	}
	files["put_row.sql"].Data = []byte(strings.Replace(string(files["put_row.sql"].Data), "p_slot,p_key", "p_slot+1,p_key", 1))
	if r := push(); r.ChangeCount != 1 || strings.Count(strings.Join(r.Statements, " "), "CREATE OR REPLACE FUNCTION") != 1 {
		t.Fatal(r)
	}
	p.check(before, query)
	p.exec("SELECT " + ns + "put_row(7,43)")
	p.check("8", "SELECT slot FROM "+ns+"import_row WHERE source_key=43")
	p.check("1", "SELECT "+ns+"summary()")
	if !push().Noop {
		t.Fatal("did not converge")
	}
	files["schema.gcorm"].Data = []byte(p.content(schema[:strings.Index(schema, "function PutRow")] + schema[strings.Index(schema, "function ReadRow"):]))
	if _, err := Push(t.Context(), p.db, opts); err == nil || !strings.Contains(err.Error(), "DropFunction") {
		t.Fatal(err)
	}
	opts.AllowDestructive = true
	push()
	p.check("1", "SELECT "+ns+"summary()")
	p.check("true", "SELECT to_regprocedure('"+name+"') IS NULL")
}

func TestPostgresPushFunctionAdoption(t *testing.T) {
	p := openPostgresPushDB(t)
	const body = `function AddOne {
 schema="{{b}}"
 name="inc"
 parameters=[param("n","int")]
 returns="int4"
 language="sql"
 body="SELECT n+1"
 }`
	p.exec("CREATE FUNCTION inc(n integer) RETURNS int LANGUAGE sql AS 'SELECT n+1'")
	p.exec("CREATE FUNCTION inc() RETURNS int LANGUAGE sql AS 'SELECT 11'")
	opts := Options{DatabaseURL: p.dsn, SchemaFS: triggerFS(p.content(body)), AllowDestructive: true}
	refuse := func(want string) {
		t.Helper()
		if _, err := Push(t.Context(), p.db, opts); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("want %s, got %v", want, err)
		}
	}
	refuse("explicit adoption")
	opts.AdoptFunctions = []string{"AddOne"}
	p.exec("ALTER FUNCTION inc(int) IMMUTABLE")
	refuse("definitions must match")
	p.exec("ALTER FUNCTION inc(int) VOLATILE STRICT")
	refuse("definitions must match")
	p.exec("ALTER FUNCTION inc(int) CALLED ON NULL INPUT PARALLEL SAFE")
	refuse("definitions must match")
	p.exec("ALTER FUNCTION inc(int) PARALLEL UNSAFE VOLATILE")
	opts.DryRun = true
	result, err := Push(t.Context(), p.db, opts)
	if err != nil || !result.Noop || len(result.PlannedAdoptions) != 1 || len(result.AppliedAdoptions) != 0 {
		t.Fatal(result, err)
	}
	p.check("true", "SELECT to_regclass('__gco_objects') IS NULL")
	opts.DryRun = false
	result, err = Push(t.Context(), p.db, opts)
	if err != nil || !result.Noop || len(result.AppliedAdoptions) != 1 {
		t.Fatal(result, err)
	}
	opts.AdoptFunctions = nil
	p.requireNoop(body)
	p.exec("ALTER FUNCTION inc(int) SECURITY DEFINER")
	refuse("SECURITY DEFINER")
	p.exec("ALTER FUNCTION inc(int) SECURITY INVOKER")
	p.exec("ALTER FUNCTION inc(int) SET search_path TO public")
	refuse("custom SET")
	p.exec("ALTER FUNCTION inc(int) RESET ALL")
	p.exec("DROP FUNCTION inc(int)")
	p.exec("CREATE FUNCTION inc(n integer) RETURNS int LANGUAGE sql AS 'SELECT n+2'")
	refuse("explicit adoption")
	opts.AdoptFunctions = []string{"AddOne"}
	refuse("definitions must match")
	p.check("11", "SELECT inc()")
}

func TestPostgresPartitionTriggerDoesNotForceFunctionReview(t *testing.T) {
	p := openPostgresPushDB(t)
	p.exec("CREATE TABLE events(id int PRIMARY KEY) PARTITION BY RANGE(id)")
	p.exec("CREATE TABLE events_default PARTITION OF events DEFAULT")
	const source = `model Event {
 id Int @id
 @@map("events")
 @@trigger(name:"watch", timing:Before, event:Insert, function:Watch)
}
function Watch {
 schema="{{b}}"
 name="watch"
 parameters=[]
 returns="trigger"
 language="plpgsql"
 body="BEGIN RETURN NEW; END;"
}`
	p.push(source, false)
	p.check("1", "SELECT count(*) FROM pg_trigger WHERE tgfoid='watch()'::regprocedure AND tgparentid<>0")
	edit := strings.Replace(source, "RETURN NEW;", "PERFORM 1; RETURN NEW;", 1)
	if r := p.push(edit, false); r.ChangeCount != 1 {
		t.Fatal(r)
	}
	p.exec("CREATE TRIGGER outside BEFORE UPDATE ON events FOR EACH ROW EXECUTE FUNCTION watch()")
	if !p.introspect(edit).Functions[0].ExternalDependents {
		t.Fatal("ignored an external parent trigger")
	}
}

func TestPostgresFunctionPreservesUnsupportedReason(t *testing.T) {
	p := openPostgresPushDB(t)
	p.exec("CREATE FUNCTION inc(int) RETURNS int LANGUAGE sql SECURITY DEFINER AS 'SELECT $1+1'")
	live := p.introspect(`function Inc {
 schema="{{b}}"
 name="inc"
 parameters=[param("n","int")]
 returns="int"
 language="sql"
 body="SELECT n+1"
}`)
	if len(live.Functions) != 1 || live.Functions[0].Unsupported != "SECURITY DEFINER" {
		t.Fatal(live.Functions)
	}
}

func TestPostgresPushFunctionVolatility(t *testing.T) {
	p := openPostgresPushDB(t)
	const fn = `function Normalize {
 schema="{{b}}"
 name="normalize_key"
 parameters=[param("n","integer")]
 returns="integer"
 language="sql"
 volatility=Immutable
 body="SELECT n + 1"
 }`
	const table = `model Item {
 id Int @id
 @@index([id],name:"by_norm",expression:"{{b}}.normalize_key(id)")
 @@index([id],name:"by_pred",where:"{{b}}.normalize_key(id) > 10")
 }
 `
	p.exec("CREATE FUNCTION normalize_key(n integer) RETURNS integer LANGUAGE sql IMMUTABLE AS 'SELECT n + 1'")
	opts := Options{DatabaseURL: p.dsn, SchemaFS: triggerFS(p.content(fn)), AdoptFunctions: []string{"Normalize"}}
	if r, err := Push(t.Context(), p.db, opts); err != nil || len(r.AppliedAdoptions) != 1 {
		t.Fatal(r, err)
	}
	const query = "SELECT provolatile::text FROM pg_proc WHERE oid='normalize_key(integer)'::regprocedure"
	for _, tc := range []struct{ mode, code string }{{"Stable", "s"}, {"Volatile", "v"}, {"Immutable", "i"}} {
		src := strings.Replace(fn, "Immutable", tc.mode, 1)
		if r := p.push(src, false); r.ChangeCount != 1 {
			t.Fatal(r)
		}
		p.check(tc.code, query)
		p.requireNoop(src)
		if live := p.introspect(src); len(live.Functions) != 1 || live.Functions[0].EffectiveVolatility() != tc.mode {
			t.Fatal(live.Functions)
		}
	}
	p.exec("ALTER FUNCTION normalize_key(integer) STABLE")
	p.push(table+fn, false)
	p.check("i", query)
	p.requireNoop(table + fn)
	p.exec(`INSERT INTO "Item" VALUES (10), (11)`)
	for _, changed := range []string{strings.Replace(fn, "volatility=Immutable", "volatility=Immutable\n strict=true", 1), strings.Replace(fn, "+ 1", "+ 2", 1), strings.Replace(fn, "Immutable", "Stable", 1)} {
		opts = Options{DatabaseURL: p.dsn, SchemaFS: triggerFS(p.content(table + changed)), AllowDestructive: true}
		if _, err := Push(t.Context(), p.db, opts); err == nil || !strings.Contains(err.Error(), "dependent index") {
			t.Fatalf("expected index dependency error, got %v", err)
		}
		p.check("i", query)
		p.check("11", "SELECT normalize_key(10)")
	}
	p.requireNoop(table + fn)
}

func TestPostgresPushFunctionExecutionOptions(t *testing.T) {
	p := openPostgresPushDB(t)
	const src = `function Zero {
 schema="{{b}}"
 name="zero_if_null"
 parameters=[param("n","integer")]
 returns="integer"
 language="sql"
 strict=true
 parallel=Safe
 volatility=Immutable
 body="SELECT coalesce(n, 0)"
 }`
	p.exec("CREATE FUNCTION zero_if_null(n integer) RETURNS integer LANGUAGE sql IMMUTABLE STRICT PARALLEL SAFE AS 'SELECT coalesce(n, 0)'")
	opts := Options{DatabaseURL: p.dsn, SchemaFS: triggerFS(p.content(src)), AdoptFunctions: []string{"Zero"}}
	if r, err := Push(t.Context(), p.db, opts); err != nil || len(r.AppliedAdoptions) != 1 {
		t.Fatal(r, err)
	}
	p.requireNoop(src)
	p.check("true", "SELECT zero_if_null(NULL) IS NULL")
	edited := strings.NewReplacer("strict=true", "strict=false", "parallel=Safe", "parallel=Restricted").Replace(src)
	p.push(edited, false)
	p.requireNoop(edited)
	p.check("0", "SELECT zero_if_null(NULL)")
	p.check("r", "SELECT proparallel FROM pg_proc WHERE oid='zero_if_null(integer)'::regprocedure")
	defaults := strings.Replace(src, "strict=true\n parallel=Safe", "", 1)
	p.push(defaults, false)
	p.requireNoop(defaults)
	p.check("u", "SELECT proparallel FROM pg_proc WHERE oid='zero_if_null(integer)'::regprocedure")
}

func TestPostgresPushFunctionTableExpressions(t *testing.T) {
	p := openPostgresPushDB(t)
	const fn = `
function Adjust {
 schema="{{b}}"
 name="adjust"
 parameters=[param("n","integer")]
 returns="integer"
 language="sql"
 strict=true
 parallel=Safe
 volatility=Immutable
 body="SELECT n + 1"
}
`
	const base = `model Item {
 id Int @id
 score Int @default(1)
 @@map("items")
 }`
	const target = `model Item {
 id Int @id
 score Int @default(dbgenerated("{{b}}.adjust(4)"))
 extra Int @default(dbgenerated("{{b}}.adjust(7)"))
 @@check(name:"positive",expression:"{{b}}.adjust(score) > 1")
 @@index([extra],name:"by_extra")
 @@map("items")
 }` + fn
	p.push(base, false)
	p.exec("INSERT INTO items(id) VALUES(1)")
	// Failed CHECK validation must undo the new function, column and defaults.
	bad := strings.Replace(target, "adjust(score) > 1", "adjust(score) > 10", 1)
	_, err := Push(t.Context(), p.db, Options{DatabaseURL: p.dsn, SchemaFS: triggerFS(p.content(bad)), AllowDestructive: true})
	requirePGError(t, err, "23514", "positive")
	p.check("true", "SELECT to_regprocedure('adjust(integer)') IS NULL")
	p.requireNoop(base)
	p.push(target, true)
	p.requireNoop(target)
	p.check("1:8", "SELECT score || ':' || extra FROM items WHERE id=1")
	p.exec("INSERT INTO items(id) VALUES(2)")
	p.check("5", "SELECT score FROM items WHERE id=2")
	_, err = p.db.Exec("INSERT INTO items(id,score) VALUES(3,0)")
	requirePGError(t, err, "23514", "positive")
	edited := strings.Replace(target, "adjust(4)", "adjust(5)", 1)
	p.push(edited, true)
	p.requireNoop(edited)
	p.exec("INSERT INTO items(id) VALUES(4)")
	p.check("6", "SELECT score FROM items WHERE id=4")
	// Both expressions must release the old function before it is dropped.
	switched := strings.ReplaceAll(edited, "adjust", "increment_value")
	p.push(switched, true)
	p.requireNoop(switched)
	p.check("true", "SELECT to_regprocedure('adjust(integer)') IS NULL")
	p.exec("INSERT INTO items(id) VALUES(5)")
	p.check("6:8", "SELECT score || ':' || extra FROM items WHERE id=5")
	p.push(base, true)
	p.requireNoop(base)
	p.check("true", "SELECT to_regprocedure('increment_value(integer)') IS NULL")
}

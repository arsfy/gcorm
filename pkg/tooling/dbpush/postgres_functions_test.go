package dbpush

import (
	"strings"
	"testing"
	"testing/fstest"
)

func TestPostgresPushFunctions(t *testing.T) {
	p := openPostgresPushDB(t)
	const schema = `model Outbox {
 id BigInt @id @identity(Always)
 bid BigInt
 chapterId BigInt @unique @map("chapter_id")
 @@schema("{{b}}_inbox")
 @@map("outbox")
 }
 function Summary {
 schema="{{b}}_inbox"
 name="summary"
 parameters=[]
 returns="bigint"
 language="sql"
 body="SELECT {{b}}_inbox.chapter(1);"
 dependsOn=[ReadChapter]
 }
 function Chapter {
 schema="{{b}}_inbox"
 name="chapter"
 parameters=[param("p_bid","int8"),param("p_chapter","bigint")]
 returns="void"
 language="plpgsql"
 body=sqlFile("chapter.sql")
 dependsOn=[Outbox]
 }
 function ReadChapter {
 schema="{{b}}_inbox"
 name="chapter"
 parameters=[param("bid","bigint")]
 returns="bigint"
 language="sql"
 body="SELECT bid;"
 }`
	const chapter = `BEGIN
 -- comment ; $$ $gco$
 PERFORM $msg$hello ' ;$msg$;
 INSERT INTO {{b}}_inbox.outbox(bid,chapter_id) VALUES (p_bid,p_chapter) ON CONFLICT(chapter_id) DO NOTHING;
 END;`
	files := triggerFS(p.content(schema))
	ns := p.base + "_inbox."
	files["chapter.sql"] = &fstest.MapFile{Data: []byte(strings.ReplaceAll(chapter, "{{b}}", p.base))}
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
	call := "SELECT " + ns + "chapter(7,42)"
	p.exec(call)
	p.exec(call)
	p.check("1", "SELECT count(*) FROM "+ns+"outbox")
	tx, err := p.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec("SELECT " + ns + "chapter(7,43)"); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	p.check("1", "SELECT count(*) FROM "+ns+"outbox")
	name := ns + "chapter(bigint,bigint)"
	p.exec("REVOKE EXECUTE ON FUNCTION " + name + " FROM PUBLIC")
	query := "SELECT oid::text||':'||proacl::text FROM pg_proc WHERE oid='" + name + "'::regprocedure"
	var before string
	if err := p.db.QueryRow(query).Scan(&before); err != nil {
		t.Fatal(err)
	}
	files["chapter.sql"].Data = []byte(strings.Replace(string(files["chapter.sql"].Data), "p_bid,p_chapter", "p_bid+1,p_chapter", 1))
	if r := push(); r.ChangeCount != 1 || strings.Count(strings.Join(r.Statements, " "), "CREATE OR REPLACE FUNCTION") != 1 {
		t.Fatal(r)
	}
	p.check(before, query)
	p.exec("SELECT " + ns + "chapter(7,43)")
	p.check("8", "SELECT bid FROM "+ns+"outbox WHERE chapter_id=43")
	p.check("1", "SELECT "+ns+"summary()")
	if !push().Noop {
		t.Fatal("did not converge")
	}
	files["schema.gcorm"].Data = []byte(p.content(schema[:strings.Index(schema, "function Chapter")] + schema[strings.Index(schema, "function ReadChapter"):]))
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

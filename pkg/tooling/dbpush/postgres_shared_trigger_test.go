package dbpush

import (
	"fmt"
	"strings"
	"testing"
)

const sharedAudit = `model Audit {
 id Int @id @default(autoincrement())
 src String
 key BigInt
 op String
 arg String
 @@map("audit")
 @@schema("{{b}}_log")
 }
 function Watch {
 schema="{{b}}_log"
 name="watch"
 parameters=[]
 language="plpgsql"
 returns="trigger"
 body="DECLARE r jsonb; BEGIN IF TG_OP='DELETE' THEN r:=to_jsonb(OLD); ELSE r:=to_jsonb(NEW); END IF; INSERT INTO {{b}}_log.audit(src,key,op,arg) VALUES (TG_TABLE_NAME,(r->>TG_ARGV[0])::bigint,TG_OP,TG_ARGV[1]||TG_ARGV[2]); RETURN NULL; END;"
 dependsOn=[Audit]
 }
 `

func TestPostgresPushSharedTrigger(t *testing.T) {
	p := openPostgresPushDB(t)
	tables := []string{"source_a", "source_b", "source_c"}
	keys := []string{"a_key", "b_key", "c_key"}
	models := []string{"SourceA", "SourceB", "SourceC"}
	schema := func(first int) string {
		var b strings.Builder
		b.WriteString(sharedAudit)
		for i, table := range tables {
			fmt.Fprintf(&b, `model %s {
 %s BigInt @id
 payload String @map("body")
 version Int @default(0)
 @@map(%q)
`, models[i], keys[i], table)
			if i >= first {
				fmt.Fprintf(&b, ` @@trigger(name:"watch",timing:After,events:[Insert,Delete,Update],columns:[payload],function:Watch,args:[%q,"a'b",""])
`, keys[i])
			}
			b.WriteString("}\n")
		}
		return b.String()
	}
	p.push(schema(0), false)
	p.requireNoop(strings.ReplaceAll(schema(0), "Insert,Delete,Update", "Update,Insert,Delete"))
	audit := p.base + "_log.audit"
	for i, table := range tables {
		p.exec("INSERT INTO " + table + " (" + keys[i] + ",body) VALUES(7,'one')")
		p.exec("UPDATE " + table + " SET version=1")
		p.exec("UPDATE " + table + " SET body='two'")
		p.exec("DELETE FROM " + table)
		p.check("INSERT,UPDATE,DELETE", "SELECT string_agg(op,',' ORDER BY id) FROM "+audit+" WHERE src=$1 AND key=7 AND arg=$2", table, "a'b")
	}
	edit := strings.Replace(schema(0), "RETURN NULL;", "PERFORM 1; RETURN NULL;", 1)
	if result := p.push(edit, false); result.ChangeCount != 1 {
		t.Fatal(result)
	}
	p.push(schema(0), false)
	if result := p.push(schema(1), true); result.ChangeCount != 1 || strings.Contains(strings.Join(result.Statements, " "), "DROP FUNCTION") {
		t.Fatal(result)
	}
	p.requireNoop(schema(1))
	for i, table := range tables {
		p.exec("INSERT INTO " + table + " (" + keys[i] + ",body) VALUES(8,'three')")
	}
	p.check("2", "SELECT count(*) FROM "+audit+" WHERE key=8")
	p.push(schema(3), true)
	p.requireNoop(schema(3))
	p.check("true", "SELECT to_regprocedure('"+p.base+"_log.watch()') IS NOT NULL")
	p.exec("CREATE TRIGGER watch AFTER INSERT OR DELETE OR UPDATE OF body ON source_c FOR EACH ROW EXECUTE FUNCTION " + p.base + "_log.watch('c_key','a''b','')")
	opts := Options{SchemaFS: triggerFS(p.content(schema(2))), DatabaseURL: p.dsn, AllowDestructive: true}
	if _, err := Push(t.Context(), p.db, opts); err == nil || !strings.Contains(err.Error(), "external trigger") {
		t.Fatal(err)
	}
	opts.AdoptTriggers = []string{"SourceC.watch"}
	if result, err := Push(t.Context(), p.db, opts); err != nil || !result.Noop || len(result.AppliedAdoptions) != 1 {
		t.Fatal(result, err)
	}
	p.requireNoop(schema(2))
}

func TestPostgresPushTriggerNamespaces(t *testing.T) {
	p := openPostgresPushDB(t)
	p.db.SetMaxOpenConns(1)
	p.exec("SET standard_conforming_strings=off")
	const arg = `a\'b;\end`
	source := fmt.Sprintf(`function Here {
 schema="{{b}}"
 name="write_tag"
 parameters=[]
 returns="trigger"
 language="plpgsql"
 body="BEGIN NEW.tag := 'here:' || TG_ARGV[0] || TG_ARGV[1]; RETURN NEW; END;"
}
function There {
 schema="{{b}}_other"
 name="write_tag"
 parameters=[]
 returns="trigger"
 language="plpgsql"
 body="BEGIN NEW.tag := 'there:' || TG_ARGV[0] || TG_ARGV[1]; RETURN NEW; END;"
}
model Item {
 id Int @id
 tag String
 @@map("item")
 @@trigger(name:"tag",timing:Before,events:[Insert,Update],columns:[id],function:Here,args:[%q,""])
}
model Other {
 id Int @id
 tag String
 @@map("other")
 @@trigger(name:"tag",timing:Before,events:[Insert,Update],columns:[id],function:There,args:["",%q])
}`, arg, arg)
	p.push(source, false)
	p.requireNoop(source)
	p.exec("INSERT INTO item (id) VALUES (1)")
	p.exec("INSERT INTO other (id) VALUES (1)")
	p.check("here:"+arg, "SELECT tag FROM item")
	p.check("there:"+arg, "SELECT tag FROM other")
	rebound := strings.Replace(source, "function:Here", "function:There", 1)
	if r := p.push(rebound, true); r.ChangeCount != 2 || strings.Contains(strings.Join(r.Statements, " "), "DROP FUNCTION") {
		t.Fatalf("unexpected trigger rebind: %+v", r)
	}
	p.requireNoop(rebound)
	p.exec("UPDATE item SET id=2")
	p.check("there:"+arg, "SELECT tag FROM item")
}

func TestPostgresPushExternalTriggerDependencies(t *testing.T) {
	p := openPostgresPushDB(t)
	const keep = `model RunState { id Int @id }`
	const source = keep + `
model SourceA {
 id Int @id
 payload String? @map("body")
 version Int?
 @@map("source_a")
}`
	p.push(source, false)
	p.exec("CREATE FUNCTION outside() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NEW; END $$")
	p.exec("CREATE TRIGGER other BEFORE UPDATE OF body ON source_a FOR EACH ROW EXECUTE FUNCTION outside()")
	p.exec("CREATE TRIGGER statement AFTER TRUNCATE ON source_a FOR EACH STATEMENT EXECUTE FUNCTION outside()")
	p.requireNoop(source)
	withoutVersion := strings.Replace(source, "version Int?", "", 1)
	p.push(withoutVersion, true)
	for _, target := range []string{keep, strings.Replace(withoutVersion, `payload String? @map("body")`, "", 1)} {
		for _, dryRun := range []bool{true, false} {
			_, err := Push(t.Context(), p.db, Options{
				SchemaFS: triggerFS(p.content(target)), DatabaseURL: p.dsn, DryRun: dryRun, AllowDestructive: true,
			})
			if err == nil || !strings.Contains(err.Error(), "external trigger") || !strings.Contains(err.Error(), "source_a") {
				t.Fatal(err)
			}
		}
	}
	p.check("2", "SELECT count(*) FROM pg_trigger WHERE tgrelid='source_a'::regclass AND NOT tgisinternal")
	p.requireNoop(withoutVersion)
}

func TestPostgresPushDoesNotDropReboundSharedTrigger(t *testing.T) {
	p := openPostgresPushDB(t)
	var supported bool
	if err := p.db.QueryRow("SELECT current_setting('server_version_num')::int >= 140000").Scan(&supported); err != nil {
		t.Fatal(err)
	}
	if !supported {
		t.Skip("CREATE OR REPLACE TRIGGER requires PostgreSQL 14")
	}
	const source = `function First {
 schema="{{b}}"
 name="first_handler"
 parameters=[]
 returns="trigger"
 language="plpgsql"
 body="BEGIN RETURN NEW; END;"
}
function Second {
 schema="{{b}}"
 name="second_handler"
 parameters=[]
 returns="trigger"
 language="plpgsql"
 body="BEGIN RETURN NEW; END;"
}
model Item {
 id Int @id
 @@map("item")
 @@trigger(name:"watch",timing:Before,event:Insert,function:First)
}`
	p.push(source, false)
	p.exec("CREATE OR REPLACE TRIGGER watch BEFORE INSERT ON item FOR EACH ROW EXECUTE FUNCTION second_handler()")
	target := source[:strings.Index(source, "@@trigger")] + "}"
	_, err := Push(t.Context(), p.db, Options{SchemaFS: triggerFS(p.content(target)), DatabaseURL: p.dsn, AllowDestructive: true})
	if err == nil || !strings.Contains(err.Error(), "ownership") {
		t.Fatal(err)
	}
	p.check("true", "SELECT tgfoid='second_handler()'::regprocedure FROM pg_trigger WHERE tgrelid='item'::regclass AND tgname='watch'")
}

package migrate

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arsfy/gcorm/pkg/schema/ir"
)

func TestSQLiteTriggerMigrationRoundTrip(t *testing.T) {
	const base = `datasource db {
  provider = "sqlite"
  url = "local.db"
}
model Audit {
  item Int @id
  label String
  @@map("audit")
}
`
	schema := func(label string) string {
		src := base + "model Item {\n  id Int @id\n  @@map(\"items\")\n"
		if label != "" {
			src += `  @@trigger(name: "audit items", timing: After, event: Insert, body: "INSERT INTO audit VALUES (NEW.id, '` + label + `');")` + "\n"
		}
		return src + "}\n"
	}

	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	execSQL := func(query string) {
		t.Helper()
		if _, err := db.ExecContext(t.Context(), query); err != nil {
			t.Fatalf("execute %q: %v", query, err)
		}
	}
	checkLabel := func(id int, want string) {
		t.Helper()
		var label string
		err := db.QueryRowContext(t.Context(), "SELECT label FROM audit WHERE item = ?", id).Scan(&label)
		if want == "" && err == sql.ErrNoRows {
			return
		}
		if err != nil || label != want {
			t.Fatalf("audit label for %d = %q, error = %v, want %q", id, label, err, want)
		}
	}

	schemaDir := writeTestSchema(t, schema("first"))
	migrations := t.TempDir()
	diff := func(name, label string) (up, down string, manifest MigrationManifest) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(schemaDir, "schema.gcorm"), []byte(schema(label)), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := runDiff([]string{"--name", name, "--dir", migrations, "--schema", schemaDir}); err != nil {
			t.Fatal(err)
		}
		dirs, err := filepath.Glob(filepath.Join(migrations, "*_"+name+"*"))
		if err != nil || len(dirs) != 1 {
			t.Fatalf("migration dirs = %v, error = %v", dirs, err)
		}
		read := func(file string) []byte {
			t.Helper()
			content, err := os.ReadFile(filepath.Join(dirs[0], file))
			if err != nil {
				t.Fatal(err)
			}
			return content
		}
		if err := json.Unmarshal(read("manifest.json"), &manifest); err != nil {
			t.Fatal(err)
		}
		return string(read("up.sql")), string(read("down.sql")), manifest
	}

	initial, teardown, initialManifest := diff("init", "first")
	if len(initialManifest.Changes) != 3 || initialManifest.Changes[2].Type != string(AddTrigger) {
		t.Fatalf("unexpected initial changes: %+v", initialManifest.Changes)
	}
	execSQL(initial)
	execSQL("INSERT INTO items VALUES (1)")
	checkLabel(1, "first")

	up, down, manifest := diff("replace", "second")
	if len(manifest.Changes) != 2 || manifest.Changes[0].Type != string(DropTrigger) ||
		manifest.Changes[1].Type != string(AddTrigger) || !manifest.ReviewRequired {
		t.Fatalf("unexpected replacement manifest: %+v", manifest)
	}
	execSQL(up)
	execSQL("INSERT INTO items VALUES (2)")
	checkLabel(2, "second")
	execSQL(down)
	execSQL("INSERT INTO items VALUES (3)")
	checkLabel(3, "first")
	execSQL(up)

	up, down, _ = diff("remove", "")
	execSQL(up)
	execSQL("INSERT INTO items VALUES (4)")
	checkLabel(4, "")
	execSQL(down)
	execSQL("INSERT INTO items VALUES (5)")
	checkLabel(5, "second")
	execSQL(teardown)
}

func TestTriggerMigrationDialectSQL(t *testing.T) {
	for _, tt := range []struct {
		dialect, name, body string
		up, down            []string
	}{
		{
			dialect: "postgresql", name: `mixed"Case`, body: "BEGIN\nRAISE NOTICE '$gco$';\nRETURN OLD;\nEND;",
			up:   []string{"CREATE FUNCTION", "AS $gco1$", `CREATE TRIGGER "mixed""Case" BEFORE DELETE ON "items" FOR EACH ROW EXECUTE FUNCTION`},
			down: []string{`DROP TRIGGER IF EXISTS "mixed""Case" ON "items";`, "DROP FUNCTION IF EXISTS"},
		},
		{
			dialect: "mysql", name: "mixed`Case", body: "INSERT INTO audit VALUES ('//');\nSET @audited = OLD.id;",
			up:   []string{"DELIMITER ~gco1~", "CREATE TRIGGER `mixed``Case` BEFORE DELETE ON `items` FOR EACH ROW", "END~gco1~\nDELIMITER ;"},
			down: []string{"DROP TRIGGER IF EXISTS `mixed``Case`;"},
		},
	} {
		t.Run(tt.dialect, func(t *testing.T) {
			oldModel := testModel("items", testField("id", "Int"))
			newModel := *oldModel
			newModel.Triggers = []*ir.Trigger{{Name: tt.name, Timing: "BEFORE", Event: "DELETE", Body: tt.body}}
			newSchema := testSchema(&newModel)
			cs := Diff(testSchema(oldModel), newSchema)
			gen := DDLGenerator{Dialect: tt.dialect, Schema: newSchema}
			up, down := gen.GenerateUp(cs), gen.GenerateDown(cs)
			for _, want := range tt.up {
				if !strings.Contains(up, want) {
					t.Errorf("up SQL missing %q:\n%s", want, up)
				}
			}
			for _, want := range tt.down {
				if !strings.Contains(down, want) {
					t.Errorf("down SQL missing %q:\n%s", want, down)
				}
			}
		})
	}
}

func TestTriggerUpdateOfColumnsDDLAndDiff(t *testing.T) {
	price := testField("priceCents", "Int")
	price.DBName = "price_cents"
	model := func(columns ...string) *ir.Model {
		m := testModel("items", testField("id", "Int"), price, testField("status", "String"))
		m.Triggers = []*ir.Trigger{{Name: "price_audit", Timing: "AFTER", Event: "UPDATE", Columns: columns, Body: "SELECT 1;"}}
		return m
	}

	for dialect, want := range map[string]string{
		"postgresql": `CREATE TRIGGER "price_audit" AFTER UPDATE OF "price_cents", "status" ON "items" FOR EACH ROW EXECUTE FUNCTION`,
		"sqlite":     `CREATE TRIGGER "price_audit" AFTER UPDATE OF "price_cents", "status" ON "items" FOR EACH ROW`,
	} {
		newSchema := testSchema(model("priceCents", "status"))
		cs := Diff(testSchema(testModel("items", testField("id", "Int"), price, testField("status", "String"))), newSchema)
		if up := (DDLGenerator{Dialect: dialect, Schema: newSchema}).GenerateUp(cs); !strings.Contains(up, want) {
			t.Errorf("%s up SQL missing %q:\n%s", dialect, want, up)
		}
	}

	// Field names in the schema match column names from introspection, and
	// the order of the list does not matter.
	if cs := Diff(testSchema(model("status", "price_cents")), testSchema(model("priceCents", "status"))); len(cs.Changes) != 0 {
		t.Fatalf("equivalent column lists produced changes: %+v", cs.Changes)
	}
	cs := Diff(testSchema(model("priceCents")), testSchema(model("priceCents", "status")))
	if len(cs.Changes) != 2 || cs.Changes[0].Type != DropTrigger || cs.Changes[1].Type != AddTrigger {
		t.Fatalf("column set change = %+v, want drop and add", cs.Changes)
	}
	if cs := Diff(testSchema(model("priceCents")), testSchema(model())); len(cs.Changes) != 2 {
		t.Fatalf("removing the column list = %+v, want drop and add", cs.Changes)
	}
}

func TestTriggerReferenceDiff(t *testing.T) {
	schema := func(events, args []string, ns string) *ir.Schema {
		return &ir.Schema{Models: []*ir.Model{{Name: "Log", Triggers: []*ir.Trigger{{Name: "watch", Timing: "AFTER", Events: events, Function: "Watch", FunctionName: "watch", FunctionSchema: ns, Args: args}}}}}
	}
	a := schema([]string{"INSERT", "DELETE"}, []string{"a", "b"}, "one")
	b := schema([]string{"DELETE", "INSERT"}, []string{"a", "b"}, "one")
	if cs := Diff(a, b); len(cs.Changes) > 0 {
		t.Fatal(cs.Changes)
	}
	for _, next := range []*ir.Schema{schema([]string{"DELETE", "INSERT"}, []string{"b", "a"}, "one"), schema([]string{"INSERT", "DELETE"}, []string{"a", "b"}, "two")} {
		g := DDLGenerator{Dialect: "postgresql", Schema: next}
		cs := Diff(a, next)
		if len(cs.Changes) != 2 || strings.Contains(g.GenerateUp(cs), "DROP FUNCTION") || strings.Contains(g.GenerateDown(cs), "DROP FUNCTION") {
			t.Fatal(g.GenerateUp(cs))
		}
	}
	a.Models[0].Triggers[0].Event = "INSERT"
	a.Models[0].Triggers[0].Events = nil
	b.Models[0].Triggers[0].Events = []string{"INSERT"}
	if cs := Diff(a, b); len(cs.Changes) != 0 {
		t.Fatal(cs.Changes)
	}
}

func TestTriggerDownUsesExactDroppedTable(t *testing.T) {
	a := &ir.Model{Name: "First", DBName: "source_a", Schema: "s1", Triggers: []*ir.Trigger{{Name: "audit", Timing: "AFTER", Event: "INSERT", Body: "RETURN NEW;"}}}
	b := &ir.Model{Name: "Second", DBName: "source_a", Schema: "s2"}
	g := DDLGenerator{Dialect: "postgresql"}
	down := g.GenerateDown(Diff(testSchema(a, b), testSchema(b)))
	if !strings.Contains(down, "restore table") || strings.Contains(down, "CREATE TRIGGER") {
		t.Fatal(down)
	}
	down = g.GenerateDown(Diff(testSchema(a), testSchema(b)))
	if !strings.Contains(down, `CREATE TRIGGER "audit"`) || !strings.Contains(down, `ON "s1"."source_a"`) {
		t.Fatal(down)
	}
}

func TestGuardTriggerSortsUpdateColumns(t *testing.T) {
	g := DDLGenerator{Dialect: "postgresql"}
	tr := &ir.Trigger{
		Name: "watch", Timing: "AFTER", Events: []string{"UPDATE"},
		Columns: []string{"z_col", "a_col"}, Function: "Watch", FunctionSchema: "aux", FunctionName: "watch",
	}
	step := g.guardTrigger(g.triggerObject("public", "entry", tr), tr)
	if !strings.Contains(step.SQL, "ORDER BY a.attname") || !strings.Contains(step.SQL, "ARRAY['a_col', 'z_col']::text[]") {
		t.Fatalf("guardTrigger should compare UPDATE OF columns order-independently:\n%s", step.SQL)
	}
}

func TestPostgresMigrationRefusesReboundTrigger(t *testing.T) {
	p := openPostgresMigrationDB(t)
	if p.query("SELECT current_setting('server_version_num')::int >= 140000") != "true" {
		t.Skip("CREATE OR REPLACE TRIGGER requires PostgreSQL 14")
	}
	const source = `function Watch {
 schema="{{b}}"
 name="watch"
 parameters=[]
 returns="trigger"
 language="plpgsql"
 body="BEGIN RETURN NEW; END;"
}
model Entry {
 id Int @id
 @@map("entry")
 @@trigger(name:"watch", timing:Before, event:Insert, function:Watch, args:["old"])
}`
	before := p.schema(source)
	after := p.schema(strings.Replace(source, `@@trigger(name:"watch", timing:Before, event:Insert, function:Watch, args:["old"])`, "", 1))
	p.migrate(nil, before)
	script := DDLGenerator{Dialect: "postgresql", Schema: after}.GenerateUp(Diff(before, after))
	p.exec("CREATE FUNCTION other() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN RETURN NEW; END;'")
	const oid = "SELECT oid FROM pg_trigger WHERE tgrelid='entry'::regclass AND tgname='watch'"
	original := p.query(oid)
	for _, binding := range []string{"other('old')", "watch('new')"} {
		p.exec("CREATE OR REPLACE TRIGGER watch BEFORE INSERT ON entry FOR EACH ROW EXECUTE FUNCTION " + binding)
		p.check(original, oid)
		err := applyMigrationSQL(t.Context(), p.db, "postgresql", script)
		if err == nil || !strings.Contains(err.Error(), "ownership") {
			t.Fatalf("%s: %v", binding, err)
		}
		p.check(original, oid)
	}
	p.exec("CREATE OR REPLACE TRIGGER watch BEFORE INSERT ON entry FOR EACH ROW EXECUTE FUNCTION watch('old')")
	if err := applyMigrationSQL(t.Context(), p.db, "postgresql", script); err != nil {
		t.Fatal(err)
	}
}

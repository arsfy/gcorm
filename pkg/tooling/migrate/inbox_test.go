package migrate

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/arsfy/gcorm/pkg/schema/ir"
	"github.com/arsfy/gcorm/pkg/tooling/internal/schemautil"
	"github.com/arsfy/gcorm/testdata/inbox"
)

func TestInboxSnapshotSources(t *testing.T) {
	files := inbox.Project(t, "{{b}}")
	mem, err := schemautil.LoadFS(files, "")
	if err != nil {
		t.Fatal(err)
	}
	embedded, err := schemautil.LoadFS(inbox.Files, "schema")
	if err != nil {
		t.Fatal(err)
	}
	disk, err := schemautil.LoadFromConfig(inbox.Write(t, files), "")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(mem, disk) || !reflect.DeepEqual(embedded, mem) {
		t.Fatal("inconsistent inbox hash, sources or IR")
	}
	gen := DDLGenerator{Dialect: "postgresql", Schema: mem.Schema}
	changes := Diff(nil, mem.Schema)
	script := gen.GenerateUp(changes)
	for _, input := range []*schemautil.LoadedSchema{embedded, disk} {
		other := DDLGenerator{Dialect: "postgresql", Schema: input.Schema}
		if sql := other.GenerateUp(Diff(nil, input.Schema)); sql != script {
			t.Fatal("different DDL for the same input")
		}
	}
	requireOrder(t, script, "CREATE SCHEMA", "CREATE TABLE", "CREATE UNIQUE INDEX", "FOREIGN KEY", "CREATE FUNCTION", "CREATE TRIGGER", "INSERT INTO {{b}}_inbox.clock")
	if strings.Contains(script, "CREATE INDEX \"by_total\" ON \"{{b}}_inbox\"") || strings.Contains(script, SeedTable) {
		t.Fatal("unexpected external index or Once ledger")
	}
	if down := gen.GenerateDown(changes); !strings.Contains(down, "cannot be automatically reversed") || strings.Contains(down, "DELETE FROM {{b}}_inbox.clock") {
		t.Fatal(down)
	}
	snapshot, err := credentialFreeSchemaSnapshot(mem.Schema)
	if err != nil {
		t.Fatal(err)
	}
	if cs := Diff(snapshot, mem.Schema); cs.Err != nil || len(cs.Changes) != 0 || cs.OwnershipChanged || cs.SeedsChanged {
		t.Fatalf("snapshot churn %+v", cs)
	}
}

func TestPostgresMigrationInboxLifecycle(t *testing.T) {
	p := openPostgresMigrationDB(t)
	ns := p.base + "_inbox"
	dir := t.TempDir()
	files := inbox.Project(t, p.base)
	read := func(name, file string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(dir, name, file))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	diff := func(label string, expected int) string {
		t.Helper()
		path := inbox.Write(t, files)
		args := []string{"diff", "--name", label, "--dir", dir, "--schema", path}
		if err := Run(args); err != nil {
			t.Fatal(err)
		}
		if err := Run(args); err != nil {
			t.Fatal(err)
		}
		migrations, err := loadLocalMigrations(dir)
		if err != nil || len(migrations) != expected {
			t.Fatalf("expected %d migrations, got %d (%v)", expected, len(migrations), err)
		}
		id := migrations[len(migrations)-1].ID
		if expected == 1 {
			m := migrations[0].Manifest
			if !m.ReviewRequired || len(m.IndexOwnership) != 1 || m.IndexOwnership[0].String() != "protect "+ns+".notification.by_total" {
				t.Fatal(m.IndexOwnership)
			}
		}
		source := read(id, "manifest.json")
		for _, bad := range []string{path, "DATABASE_URL", "VALUES (true, 0)", "revision=17"} {
			if strings.Contains(source, bad) {
				t.Fatal("unexpected path, credential or seed SQL in manifest")
			}
		}
		// The deploy path must be entirely independent of the working tree.
		if err := os.Rename(path, filepath.Join(t.TempDir(), "offline")); err != nil {
			t.Fatal(err)
		}
		return id
	}
	deploy := func() {
		t.Helper()
		if err := Run([]string{"deploy", "--dir", dir, "--provider", "postgresql", "--url", p.dsn}); err != nil {
			t.Fatal(err)
		}
	}
	first := diff("a_init", 1)
	if !strings.Contains(read(first, "up.sql"), "don't split ; $$ $gco$") {
		t.Fatal("SQL body missing")
	}
	deploy()
	p.check(ns, "SELECT ns FROM __gco_unmanaged_indexes WHERE tbl='notification' AND idx='by_total'")
	p.exec("CREATE INDEX by_total ON " + ns + ".notification(total)")
	p.check("0", "SELECT revision FROM "+ns+".clock")
	p.exec("INSERT INTO app_user VALUES(9)")
	p.exec("SELECT " + ns + ".chapter(7,42)")
	p.check("7", "SELECT bid FROM "+ns+".outbox")
	p.expectError("428C9", "INSERT INTO "+ns+".outbox(id,bid,chapter_id) VALUES (71,1,71)")
	p.expectError("23514", "INSERT INTO "+ns+".broadcast(kind,audience) VALUES ('announcement','members')")
	// Compare canonical catalog definitions, excluding object OIDs that
	// legitimately change on a drop/create of the predicate, CHECK or trigger.
	definition := func() string {
		return p.query(`SELECT concat_ws('|',
    pg_get_indexdef(($1||'.one_open_book')::regclass),
    pg_get_indexdef(($1||'.by_total')::regclass),
    (SELECT pg_get_constraintdef(oid) FROM pg_constraint WHERE conrelid=($1||'.broadcast')::regclass AND conname='broadcast_audience'),
    (SELECT attidentity FROM pg_attribute WHERE attrelid=($1||'.outbox')::regclass AND attname='id'),
    pg_get_functiondef(($1||'.chapter(bigint,bigint)')::regprocedure),
    (SELECT pg_get_triggerdef(oid) FROM pg_trigger WHERE tgrelid='comment'::regclass AND tgname='inbox_comment'))`, ns)
	}
	before := definition()
	changeInbox(files)
	second := diff("b_edit", 2)
	deploy()
	if definition() == before {
		t.Fatal("no schema changes")
	}
	p.check("17", "SELECT revision FROM "+ns+".clock")
	p.exec("UPDATE " + ns + ".clock SET revision=31")
	deploy()
	p.check("31", "SELECT revision FROM "+ns+".clock")
	p.exec("SELECT " + ns + ".chapter(7,43)")
	p.check("8", "SELECT bid FROM "+ns+".outbox WHERE chapter_id=43")
	p.exec("INSERT INTO " + ns + ".outbox(id,bid,chapter_id) VALUES (71,1,71)")
	p.exec("INSERT INTO " + ns + ".broadcast(kind,audience) VALUES ('announcement','members')")
	p.exec("DELETE FROM " + ns + ".broadcast")
	p.exec("INSERT INTO comment(cid,content) VALUES(10,'new')")
	p.check("10", "SELECT source_id FROM "+ns+".audit")
	down := read(second, "down.sql")
	if !strings.Contains(down, "cannot be automatically reversed") {
		t.Fatal(down)
	}
	if err := applyMigrationSQL(t.Context(), p.db, "postgresql", down); err != nil {
		t.Fatalf("down: %v\n%s", err, down)
	}
	if after := definition(); after != before {
		t.Fatalf("definition mismatch\nA: %s\nrestored: %s", before, after)
	}
	p.check("31", "SELECT revision FROM "+ns+".clock")
	p.exec("SELECT " + ns + ".chapter(7,44)")
	p.check("7", "SELECT bid FROM "+ns+".outbox WHERE chapter_id=44")
	p.expectError("428C9", "INSERT INTO "+ns+".outbox(id,bid,chapter_id) VALUES(72,1,72)")
	p.expectError("23514", "INSERT INTO "+ns+".broadcast(kind,audience) VALUES ('announcement','members')")
	p.exec("INSERT INTO " + ns + ".notification(uid,bid,kind) VALUES(9,7,'comic_update')")
	p.expectError("23505", "INSERT INTO "+ns+".notification(uid,bid,kind) VALUES(9,7,'comic_update')")
	p.exec("UPDATE comment SET content='restored' WHERE cid=10")
	p.check("2", "SELECT count(*) FROM "+ns+".audit")
}

func changeInbox(files fstest.MapFS) {
	for _, e := range []struct{ file, old, new string }{
		{"main.gcorm", "kind = 'comic_update'", "kind = 'post_reply'"},
		{"main.gcorm", "@identity(Always)", "@identity(ByDefault)"},
		{"main.gcorm", `args: ["cid"]`, `args: ["cid","x'y",""]`},
		{"main.gcorm", "'all', 'uids'", "'all', 'uids', 'members'"},
		{"functions/chapter.sql", "p_bid, p_chapter", "p_bid+1, p_chapter"},
		{"seeds/inbox_clock.sql", "DO NOTHING", "DO UPDATE SET revision=17"},
	} {
		file := files[e.file]
		file.Data = bytes.Replace(file.Data, []byte(e.old), []byte(e.new), 1)
	}
}

// The deploy URL can omit the namespace even when the data source names one.
// The history and all unqualified objects must stay in the declared schema.
func TestPostgresMigrationInboxNamespace(t *testing.T) {
	p := openPostgresMigrationDB(t)
	p.db.SetMaxOpenConns(1)
	target := p.base + "_project"
	files := inbox.Project(t, target)
	files["sql.gcorm"].Data = bytes.Replace(files["sql.gcorm"].Data, []byte("Idempotent"), []byte("Once"), 1)
	files["seeds/inbox_clock.sql"].Data = append(files["seeds/inbox_clock.sql"].Data, []byte("INSERT INTO app_user VALUES(73);\n")...)
	dir := t.TempDir()
	if err := Run([]string{"diff", "--dir", dir, "--schema", inbox.Write(t, files)}); err != nil {
		t.Fatal(err)
	}
	result, err := Deploy(t.Context(), p.db, "postgresql", dir)
	if err != nil || len(result.Applied) != 1 {
		t.Fatal(result, err)
	}
	p.check(p.base, "SELECT current_schema()")
	for _, table := range []string{"app_user", "__gco_migrations", "__gco_objects", "__gco_seeds"} {
		p.check("true", "SELECT to_regclass($1) IS NULL AND to_regclass($2) IS NOT NULL", p.base+"."+table, target+"."+table)
	}
	p.check("73", "SELECT uid FROM "+target+".app_user")
	if err := Resolve(t.Context(), p.db, "postgresql", dir, result.Applied[0], "applied"); err != nil {
		t.Fatal(err)
	}
	statuses, err := Status(t.Context(), p.db, "postgresql", dir)
	if err != nil || len(statuses) != 1 || statuses[0].State != "applied" {
		t.Fatal(statuses, err)
	}
	result, err = Deploy(t.Context(), p.db, "postgresql", dir)
	if err != nil || len(result.Skipped) != 1 {
		t.Fatal(result, err)
	}
	p.check(p.base, "SELECT current_schema()")
	p.check("true", "SELECT to_regclass('__gco_migrations') IS NULL")
}

func TestPostgresMigrationNamespaceRestore(t *testing.T) {
	p := openPostgresMigrationDB(t)
	p.db.SetMaxOpenConns(1)
	local := func(schema string) localMigration {
		return localMigration{ID: "m", Manifest: MigrationManifest{SchemaSnapshot: &ir.Schema{Datasource: &ir.Datasource{Schema: schema}}}}
	}
	ctx := t.Context()
	path := p.query("SHOW search_path")
	name := p.base + `_A,"tenant`
	session, err := openMigrationSession(ctx, p.db, "postgresql", []localMigration{local(name)})
	if err != nil {
		t.Fatal(err)
	}
	var current string
	err = session.pg.QueryRowContext(ctx, "SELECT current_schema()").Scan(&current)
	if err == nil {
		err = applyPostgresScript(ctx, session.pg, "SELECT 1/0", nil)
	}
	session.close()
	if current != name || err == nil || !strings.Contains(err.Error(), "22012") {
		t.Fatal(current, err)
	}
	p.check(path, "SHOW search_path")
	for _, pair := range [][2]string{{p.base, name}, {"", name}, {name, ""}} {
		if _, err := openMigrationSession(ctx, p.db, "postgresql", []localMigration{local(pair[0]), local(pair[1])}); err == nil || !strings.Contains(err.Error(), "default PostgreSQL schema") {
			t.Fatal(pair, err)
		}
	}
}

func TestInboxSnapshotSeedLifecycle(t *testing.T) {
	compile := func(mode, file, statement string) *ir.Schema {
		t.Helper()
		source := `datasource db { provider="postgresql" url="unused" }
model Clock {
 id Int @id
 @@map("clock")
}
seed Fill {
 mode=` + mode + `
 source=sqlFile("` + file + `")
 dependsOn=[Clock]
}`
		project, err := schemautil.LoadFS(fstest.MapFS{"schema.gcorm": {Data: []byte(source)}, file: {Data: []byte(statement)}}, "")
		if err != nil {
			t.Fatal(err)
		}
		return project.Schema
	}
	const initial = "INSERT INTO clock VALUES (1) ON CONFLICT DO NOTHING;"
	const edited = "INSERT INTO clock VALUES (2) ON CONFLICT DO NOTHING;"
	old := compile("Idempotent", "one.sql", initial)
	snapshot, err := credentialFreeSchemaSnapshot(old)
	if err != nil || len(snapshot.Seeds[0].Statements) != 0 {
		t.Fatal(snapshot, err)
	}
	g := DDLGenerator{Dialect: "postgresql", Schema: old}
	pathOnly := Diff(snapshot, compile("Idempotent", "two.sql", initial))
	if pathOnly.Err != nil || !pathOnly.SeedsChanged || len(pathOnly.Seeds) != 0 || g.GenerateUp(pathOnly) != "" {
		t.Fatalf("file-only handoff executed DML: %+v", pathOnly)
	}
	changed := Diff(snapshot, compile("Idempotent", "one.sql", edited))
	if changed.Err != nil || !changed.SeedsChanged || len(changed.Seeds) != 1 || len(changed.Changes) != 0 || !strings.Contains(g.GenerateUp(changed), strings.TrimSuffix(edited, ";")) || strings.Contains(g.GenerateDown(changed), "DELETE FROM") {
		t.Fatalf("seed-only diff: %+v", changed)
	}
	removed := Diff(snapshot, &ir.Schema{Datasource: old.Datasource, Models: old.Models})
	if !removed.SeedsChanged || len(removed.Seeds) > 0 || g.GenerateUp(removed) != "" || g.GenerateDown(removed) != "" {
		t.Fatalf("seed removal: %+v", removed)
	}
	once := Diff(compile("Once", "one.sql", initial), compile("Once", "one.sql", edited))
	if once.Err == nil || !strings.Contains(once.Err.Error(), "new logical ID") || g.GenerateUp(once) != "" {
		t.Fatalf("changed Once seed accepted: %+v", once)
	}
}

func TestPostgresScriptEnumMarkers(t *testing.T) {
	script := requiresCommitStartComment + "\nALTER TYPE tier ADD VALUE 'b';\n" + requiresCommitEndComment + "\nINSERT INTO t VALUES ('b');"
	for _, prefix := range []string{"", "-- REVIEW REQUIRED\n/* note */\n"} {
		for _, nl := range []string{"\n", "\r\n"} {
			statements, commit, err := postgresScript(strings.ReplaceAll(prefix+script, "\n", nl))
			if err != nil || len(statements) != 2 || commit != 1 {
				t.Fatal(statements, commit, err)
			}
		}
	}
	for _, src := range []string{"SELECT 1;\n" + script, "SELECT $$" + script + "$$;\n" + requiresCommitEndComment} {
		if _, commit, err := postgresScript(src); err != nil || commit != 0 {
			t.Fatal(commit, err)
		}
	}
}

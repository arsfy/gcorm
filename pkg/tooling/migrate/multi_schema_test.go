package migrate

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/arsfy/gcorm/internal/pgsql"
	"github.com/arsfy/gcorm/pkg/schema/ir"
	"github.com/arsfy/gcorm/pkg/tooling/internal/schemautil"
	"github.com/arsfy/gcorm/testdata/multischema"
)

func TestMultiSchemaSnapshotSources(t *testing.T) {
	files := multischema.Project(t, "{{b}}")
	mem, err := schemautil.LoadFS(files, "")
	if err != nil {
		t.Fatal(err)
	}
	embedded, err := schemautil.LoadFS(multischema.Files, "schema")
	if err != nil {
		t.Fatal(err)
	}
	disk, err := schemautil.LoadFromConfig(multischema.Write(t, files), "")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(mem, disk) || !reflect.DeepEqual(embedded, mem) {
		t.Fatal("inconsistent project hash, sources or IR")
	}
	// Keep the benchmark workload stable when editing the shared fixture.
	s := mem.Schema
	namespaces := make(map[string]bool)
	triggers := 0
	for _, model := range s.Models {
		namespaces[model.Schema] = true
		triggers += len(model.Triggers)
	}
	if len(s.Models) != 10 || len(namespaces) != 2 || len(s.Functions) != 3 || triggers != 3 || len(s.Seeds) != 1 {
		t.Fatalf("multi-schema fixture changed: %d models, %d schemas, %d functions, %d triggers, %d seeds",
			len(s.Models), len(namespaces), len(s.Functions), triggers, len(s.Seeds))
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
	requireOrder(t, script, "CREATE SCHEMA", "CREATE TABLE", "CREATE UNIQUE INDEX", "FOREIGN KEY", "CREATE FUNCTION", "CREATE TRIGGER", "INSERT INTO {{b}}_aux.run_state")
	if strings.Contains(script, "CREATE INDEX \"by_total\" ON \"{{b}}_aux\"") || strings.Contains(script, SeedTable) {
		t.Fatal("unexpected external index or Once ledger")
	}
	if down := gen.GenerateDown(changes); !strings.Contains(down, "cannot be automatically reversed") || strings.Contains(down, "DELETE FROM {{b}}_aux.run_state") {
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

func TestPostgresMigrationMultiSchemaLifecycle(t *testing.T) {
	p := openPostgresMigrationDB(t)
	ns := p.base + "_aux"
	dir := t.TempDir()
	files := multischema.Project(t, p.base)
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
		path := multischema.Write(t, files)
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
			if !m.ReviewRequired || len(m.IndexOwnership) != 1 || m.IndexOwnership[0].String() != "protect "+ns+".sample.by_total" {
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
	p.check(ns, "SELECT ns FROM __gco_unmanaged_indexes WHERE tbl='sample' AND idx='by_total'")
	p.exec("CREATE INDEX by_total ON " + ns + ".sample(total)")
	p.check("0", "SELECT revision FROM "+ns+".run_state")
	p.exec("INSERT INTO dataset VALUES(9)")
	p.exec("SELECT " + ns + ".put_row(7,42)")
	p.check("7", "SELECT slot FROM "+ns+".import_row")
	p.expectError("428C9", "INSERT INTO "+ns+".import_row(id,slot,source_key) VALUES (71,1,71)")
	p.expectError("23514", "INSERT INTO "+ns+".tree_node(kind,encoding) VALUES ('root','json')")
	// Compare canonical catalog definitions, excluding object OIDs that
	// legitimately change on a drop/create of the predicate, CHECK or trigger.
	definition := func() string {
		return p.query(`SELECT concat_ws('|',
    pg_get_indexdef(($1||'.one_active_sample')::regclass),
    pg_get_indexdef(($1||'.by_total')::regclass),
    (SELECT pg_get_constraintdef(oid) FROM pg_constraint WHERE conrelid=($1||'.tree_node')::regclass AND conname='node_encoding'),
    (SELECT attidentity FROM pg_attribute WHERE attrelid=($1||'.import_row')::regclass AND attname='id'),
    pg_get_functiondef(($1||'.put_row(bigint,bigint)')::regprocedure),
    (SELECT pg_get_triggerdef(oid) FROM pg_trigger WHERE tgrelid='source_a'::regclass AND tgname='audit_a'))`, ns)
	}
	before := definition()
	changeMultiSchema(t, files)
	second := diff("b_edit", 2)
	deploy()
	if definition() == before {
		t.Fatal("no schema changes")
	}
	p.check("17", "SELECT revision FROM "+ns+".run_state")
	p.exec("UPDATE " + ns + ".run_state SET revision=31")
	deploy()
	p.check("31", "SELECT revision FROM "+ns+".run_state")
	p.exec("SELECT " + ns + ".put_row(7,43)")
	p.check("8", "SELECT slot FROM "+ns+".import_row WHERE source_key=43")
	p.exec("INSERT INTO " + ns + ".import_row(id,slot,source_key) VALUES (71,1,71)")
	p.exec("INSERT INTO " + ns + ".tree_node(kind,encoding) VALUES ('root','json')")
	p.exec("DELETE FROM " + ns + ".tree_node")
	p.exec("INSERT INTO source_a(a_key,payload) VALUES(10,'new')")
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
	p.check("31", "SELECT revision FROM "+ns+".run_state")
	p.exec("SELECT " + ns + ".put_row(7,44)")
	p.check("7", "SELECT slot FROM "+ns+".import_row WHERE source_key=44")
	p.expectError("428C9", "INSERT INTO "+ns+".import_row(id,slot,source_key) VALUES(72,1,72)")
	p.expectError("23514", "INSERT INTO "+ns+".tree_node(kind,encoding) VALUES ('root','json')")
	p.exec("INSERT INTO " + ns + ".sample(dataset_id,slot,kind) VALUES(9,7,'primary')")
	p.expectError("23505", "INSERT INTO "+ns+".sample(dataset_id,slot,kind) VALUES(9,7,'primary')")
	p.exec("UPDATE source_a SET payload='restored' WHERE a_key=10")
	p.check("2", "SELECT count(*) FROM "+ns+".audit")
}

func changeMultiSchema(t *testing.T, files fstest.MapFS) {
	t.Helper()
	for _, e := range []struct{ file, old, new string }{
		{"main.gcorm", "kind = 'primary'", "kind = 'secondary'"},
		{"main.gcorm", "@identity(Always)", "@identity(ByDefault)"},
		{"main.gcorm", `args: ["a_key"]`, `args: ["a_key","x'y",""]`},
		{"main.gcorm", "'plain', 'binary'", "'plain', 'binary', 'json'"},
		{"functions/put_row.sql", "p_slot, p_key", "p_slot+1, p_key"},
		{"seeds/init_revision.sql", "DO NOTHING", "DO UPDATE SET revision=17"},
	} {
		file := files[e.file]
		if file == nil || !bytes.Contains(file.Data, []byte(e.old)) {
			t.Fatalf("%s missing migration input %q", e.file, e.old)
		}
		file.Data = bytes.Replace(file.Data, []byte(e.old), []byte(e.new), 1)
	}
}

// The deploy URL can omit the namespace even when the data source names one.
// The history and all unqualified objects must stay in the declared schema.
func TestPostgresMigrationMultiSchemaNamespace(t *testing.T) {
	p := openPostgresMigrationDB(t)
	p.db.SetMaxOpenConns(1)
	target := p.base + "_project"
	files := multischema.Project(t, target)
	files["sql.gcorm"].Data = bytes.Replace(files["sql.gcorm"].Data, []byte("Idempotent"), []byte("Once"), 1)
	files["seeds/init_revision.sql"].Data = append(files["seeds/init_revision.sql"].Data, []byte("INSERT INTO dataset VALUES(73);\n")...)
	dir := t.TempDir()
	if err := Run([]string{"diff", "--dir", dir, "--schema", multischema.Write(t, files)}); err != nil {
		t.Fatal(err)
	}
	result, err := Deploy(t.Context(), p.db, "postgresql", dir)
	if err != nil || len(result.Applied) != 1 {
		t.Fatal(result, err)
	}
	p.check(p.base, "SELECT current_schema()")
	for _, table := range []string{"dataset", "__gco_migrations", "__gco_objects", "__gco_seeds"} {
		p.check("true", "SELECT to_regclass($1) IS NULL AND to_regclass($2) IS NOT NULL", p.base+"."+table, target+"."+table)
	}
	p.check("73", "SELECT dataset_id FROM "+target+".dataset")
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
	err = session.conn.QueryRowContext(ctx, "SELECT current_schema()").Scan(&current)
	if err == nil {
		err = applyPostgresScript(ctx, session.conn, "SELECT 1/0", nil)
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

func TestMultiSchemaSnapshotSeedLifecycle(t *testing.T) {
	compile := func(mode, file, statement string) *ir.Schema {
		t.Helper()
		source := `datasource db { provider="postgresql" url="unused" }
model RunState {
 id Int @id
 @@map("run_state")
}
seed Fill {
 mode=` + mode + `
 source=sqlFile("` + file + `")
 dependsOn=[RunState]
}`
		project, err := schemautil.LoadFS(fstest.MapFS{"schema.gcorm": {Data: []byte(source)}, file: {Data: []byte(statement)}}, "")
		if err != nil {
			t.Fatal(err)
		}
		return project.Schema
	}
	const initial = "INSERT INTO run_state VALUES (1) ON CONFLICT DO NOTHING;"
	const edited = "INSERT INTO run_state VALUES (2) ON CONFLICT DO NOTHING;"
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

func TestPostgresStandalone(t *testing.T) {
	for _, q := range []string{"CREATE DATABASE d", "DROP DATABASE d", "CREATE TABLESPACE t LOCATION '/tmp/a'", "DROP TABLESPACE t", "ALTER /* x */ SYSTEM RESET ALL", "DISCARD ALL", "VACUUM t", "REINDEX (VERBOSE) INDEX CONCURRENTLY i", "DROP INDEX /*note*/ CONCURRENTLY i", "ALTER TYPE public.t ADD VALUE 'x'"} {
		if !postgresStandalone(q) {
			t.Error(q)
		}
	}
	for _, q := range []string{"DISCARD TEMP", "ALTER TABLE t ADD i int", "CREATE INDEX i ON t(a)", "CREATE FUNCTION f() RETURNS void AS $$ VACUUM $$ LANGUAGE SQL", "ALTER TYPE t RENAME VALUE 'a' TO 'b'", "SELECT 'VACUUM'"} {
		if postgresStandalone(q) {
			t.Error(q)
		}
	}
}

func TestLockedMigrationRejectsDiscardAll(t *testing.T) {
	err := applyPostgresScript(t.Context(), nil, "SELECT 1; DISCARD /* session */ ALL", func(migrationRunner, string) error { t.Fatal("wrote history"); return nil })
	if err == nil || !strings.Contains(err.Error(), "migration lock") {
		t.Fatal(err)
	}
}

func TestRelationPhysicalNameUsesLocalSchema(t *testing.T) {
	a, b := testModel("PrimaryUser", testField("id", "Int")), testModel("AuxUser", testField("id", "Int"))
	a.DBName, b.DBName, b.Schema = "users", "users", "aux"
	b.Fields[0].DBName = "aux_id"
	child := testModel("Child", testField("owner", "Int"))
	child.Schema = "aux"
	rel := testRelation("Child", "users", []string{"owner"}, []string{"id"})
	child.Relations = []*ir.Relation{rel}
	s := testSchema(a, b, child)
	for _, tc := range []struct{ target, ns, col string }{{"users", "aux", "aux_id"}, {"PrimaryUser", "", "id"}} {
		rel.ToModel = tc.target
		for _, fk := range mapFKRelations(s, child, child.Relations) {
			if fk.ToSchema != tc.ns || fk.References[0] != tc.col {
				t.Fatalf("wrong target: %+v %v", fk, fk.References)
			}
		}
	}
}

func TestPostgresLockedScriptSessionCommands(t *testing.T) {
	for _, stmt := range []string{
		"SELECT pg_advisory_unlock_all()", "select pg_catalog.PG_ADVISORY_UNLOCK_ALL /* x */ ()",
		`WITH x AS (SELECT "pg_catalog"."pg_advisory_unlock_all"()) SELECT * FROM x`,
		"SELECT pg_advisory_unlock(2824262875)", "RESET /* settings */ ALL",
		"SET ROLE other", "SET LOCAL ROLE other", "SET SESSION ROLE other", "RESET ROLE",
		"SET SESSION AUTHORIZATION other",
		"DO $$ BEGIN PERFORM pg_advisory_unlock_all(); END $$",
		`do language plpgsql $body$ BEGIN IF true THEN PERFORM pg_catalog."pg_advisory_unlock"(2824262875); END IF; END $body$`,
		"DO 'BEGIN PERFORM pg_advisory_unlock_all /* comment */ (); END' LANGUAGE plpgsql",
		`DO E'BEGIN PERFORM pg_advisory_unlock_all(); END';`,
		`DO e'BEGIN PERFORM pg_advisory_unlock_all(); END';`,
		`DO E'BEGIN RESET ALL; END';`,
		`DO E'BEGIN -- comment\nPERFORM pg_advisory_unlock_all(); END'`,
		`DO E'BEGIN PERFORM pg_advisory_\x75\156\u006cock_all(); END'`,
		"DO 'BEGIN RESET ALL;'\n' END'",
		"DO 'BEGIN RE'\r\n'SET ALL; END'",
		"DO 'BEGIN PERFORM pg_advisory_' -- continuation\n'unlock_all(); END'",
		`DO LANGUAGE E'plpg'
'sql' e'BEGIN PERFORM pg_advisory_'
'unlock_all(); END'`,
		"DO $$ BEGIN SET ROLE other; END $$",
		"DO $$ BEGIN NULL; RESET ALL; END $$",
		"DO $$ BEGIN IF true THEN DISCARD ALL; END IF; END $$",
	} {
		if _, _, err := splitPostgresScript("VACUUM; "+stmt, true); err == nil {
			t.Errorf("accepted %s", stmt)
		}
	}
	for _, stmt := range []string{
		"SELECT 'pg_advisory_unlock_all()'", "SELECT $$RESET ALL; SET ROLE other$$",
		"SELECT 1 /* pg_advisory_unlock_all() */", "SET LOCAL lock_timeout = '1s'",
		"ALTER SYSTEM RESET ALL", "SELECT pg_advisory_unlock_all FROM logs",
		"CREATE FUNCTION f() RETURNS text AS $$SELECT 'SET ROLE'$$ LANGUAGE sql",
		"DO $$ BEGIN RAISE NOTICE 'pg_advisory_unlock_all()'; /* SET ROLE other */ END $$",
		"DO $fn$ BEGIN PERFORM $q$pg_advisory_unlock_all()$q$; END $fn$ LANGUAGE plpgsql",
		"DO 'BEGIN RAISE NOTICE ''RESET ALL''; END'",
		`DO E'BEGIN RAISE NOTICE \'pg_advisory_unlock_all()\\\'; END'`,
		`DO e'BEGIN RAISE NOTICE ''RESET ALL''; END' LANGUAGE plpgsql`,
		`DO 'BEGIN RAISE NOTICE ''pg_advisory_'
'unlock_all()''; END'`,
		`DO E'BEGIN -- pg_advisory_unlock_all()\nNULL; END'`,
		"DO $$ BEGIN UPDATE t SET role = 'admin'; END $$",
		"DO $$ BEGIN -- pg_advisory_unlock_all()\n NULL; END $$",
		"DO $$ # don't parse as SQL $$ LANGUAGE plpython3u",
	} {
		if _, _, err := splitPostgresScript(stmt, true); err != nil {
			t.Errorf("%s: %v", stmt, err)
		}
	}
}

func TestPostgresRestoreDeploymentSession(t *testing.T) {
	p := openPostgresMigrationDB(t)
	p.db.SetMaxOpenConns(1)
	path := p.query("SHOW search_path")
	for _, role := range []string{"none", p.query("SELECT session_user")} {
		p.exec("SELECT pg_catalog.set_config('role', $1, false)", role)
		pid := p.query("SELECT pg_backend_pid()")
		conn, release, err := lockDeployment(t.Context(), p.db, "")
		if err != nil {
			t.Fatal(err)
		}
		_, err = conn.ExecContext(t.Context(), "SELECT set_config('search_path','public',false), set_config('role',CASE WHEN current_setting('role')='none' THEN session_user::text ELSE 'none' END,false)")
		release()
		if err != nil {
			t.Fatal(err)
		}
		p.check(pid, "SELECT pg_backend_pid()")
		p.check(role, "SHOW role")
		p.check(path, "SHOW search_path")
		p.check("0", "SELECT count(*) FROM pg_locks WHERE pid=pg_backend_pid() AND locktype='advisory'")
	}
}

func TestPostgresMigrationDOUnlockPreflight(t *testing.T) {
	p := openPostgresMigrationDB(t)
	ctx := t.Context()
	conn, release, err := lockDeployment(ctx, p.db, "")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	for _, stmt := range []string{
		"DO $$ BEGIN PERFORM pg_advisory_unlock_all(); END $$",
		`DO E'BEGIN PERFORM pg_advisory_unlock_all(); END'`,
		`DO e'BEGIN -- note\nPERFORM pg_advisory_' -- continuation
'unlock_all(); END'`,
		"DO 'BEGIN PERFORM pg_advisory_unlock_all();'\n' END'",
	} {
		script := "CREATE TABLE started(id int); VACUUM started; " + stmt
		err = applyPostgresScript(ctx, conn, script, func(migrationRunner, string) error {
			t.Fatal("history written before preflight completed")
			return nil
		})
		if err == nil || !strings.Contains(err.Error(), "migration lock") {
			t.Fatalf("%s: expected lock guard, got %v", stmt, err)
		}
	}
	p.check("true", "SELECT (to_regclass('started') IS NULL)::text")
	p.check("false", "SELECT pg_try_advisory_xact_lock(2824262875)::text")
}

func TestPostgresDOStringBoundaries(t *testing.T) {
	const stmt = `DO E'BEGIN ' -- continuation
'RAISE NOTICE \'ok; pg_advisory_unlock_all()\'; END'`
	for _, locked := range []bool{false, true} {
		got, _, err := splitPostgresScript(stmt+"; SELECT 1;", locked)
		if err != nil || !reflect.DeepEqual(got, []string{stmt, "SELECT 1"}) {
			t.Fatalf("locked=%t: %q, %v", locked, got, err)
		}
	}
}

func TestPostgresMigrationLiteralDecoding(t *testing.T) {
	p := openPostgresMigrationDB(t)
	for _, literal := range []string{
		`E'it\'s ''quoted'' \\ \b\f\n\r\t\v \x \a'`,
		`e'\x41\101\x7\77\7\u0041\U0001F642\uD83D\uDE42'`,
		`E'begin ' -- newline
'\'escaped; quotes\''
'\nend'`,
		"'with ''quotes'' and '\n'plain \\n'",
		`$tag$'no escapes' \n$tag$`,
	} {
		var b strings.Builder
		err := pgsql.Scan(literal, func(tok pgsql.Token) error {
			if tok.Comment {
				return nil
			}
			v, err := tok.StringValue()
			b.WriteString(v)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		if want := p.query("SELECT " + literal); b.String() != want {
			t.Errorf("%s: decoded %q, PostgreSQL returned %q", literal, b.String(), want)
		}
	}
}

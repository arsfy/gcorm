package migrate

import (
	"database/sql"
	"fmt"
	"strings"
	"testing"

	"github.com/arsfy/gcorm/pkg/schema/compiler"
	"github.com/arsfy/gcorm/pkg/schema/ir"
)

func TestSQLiteRebuildMigrationUpAndDown(t *testing.T) {
	oldSchema := compileSQLiteRebuildSchema(t, "label String?", "old", true)
	newSchema := compileSQLiteRebuildSchema(t, `label String @default("new")`, "changed", true)
	db := openSQLiteMigrationDB(t)
	applySQLiteMigration(t, db, (DDLGenerator{Dialect: "sqlite", Schema: oldSchema}).GenerateUp(Diff(nil, oldSchema)))
	applySQLiteMigration(t, db, `INSERT INTO parents (id, label) VALUES (1, 'original'), (50, 'retired');
DELETE FROM parents WHERE id = 50;
INSERT INTO children (id, parent_id) VALUES (1, 1);
CREATE VIEW parent_ids AS SELECT id FROM parents;`)

	gen := DDLGenerator{Dialect: "sqlite", Schema: newSchema}
	changes := Diff(oldSchema, newSchema)
	applySQLiteMigration(t, db, gen.GenerateUp(changes))
	applySQLiteMigration(t, db, "INSERT INTO parents DEFAULT VALUES;")
	checkSQLiteMigrationString(t, db, "SELECT marker FROM audit WHERE id = 51", "changed")
	checkSQLiteMigrationString(t, db, "SELECT label FROM parents WHERE id = 51", "new")
	checkSQLiteMigrationString(t, db, "SELECT count(*) FROM children WHERE parent_id = 1", "1")
	checkSQLiteMigrationString(t, db, "SELECT max(id) FROM parent_ids", "51")
	checkSQLiteMigrationString(t, db, "PRAGMA foreign_keys", "1")

	applySQLiteMigration(t, db, gen.GenerateDown(changes))
	applySQLiteMigration(t, db, "INSERT INTO parents DEFAULT VALUES;")
	checkSQLiteMigrationString(t, db, "SELECT marker FROM audit WHERE id = 52", "old")
	checkSQLiteMigrationString(t, db, "SELECT count(*) FROM parents WHERE id = 52 AND label IS NULL", "1")
	checkSQLiteMigrationString(t, db, "SELECT count(*) FROM children WHERE parent_id = 1", "1")
	checkSQLiteMigrationString(t, db, "SELECT max(id) FROM parent_ids", "52")
	checkSQLiteMigrationString(t, db, "PRAGMA foreign_keys", "1")
}

func TestSQLiteRebuildMigrationAbortsOnForeignKeyViolation(t *testing.T) {
	old := compileSQLiteRebuildSchema(t, "label String?", "old", false)
	newSchema := compileSQLiteRebuildSchema(t, "label String?", "old", true)
	db := openSQLiteMigrationDB(t)
	applySQLiteMigration(t, db, (DDLGenerator{Dialect: "sqlite", Schema: old}).GenerateUp(Diff(nil, old)))
	applySQLiteMigration(t, db, "INSERT INTO children VALUES (1, 999);")

	sqlText := (DDLGenerator{Dialect: "sqlite", Schema: newSchema}).GenerateUp(Diff(old, newSchema))
	if _, err := db.Exec(sqlText); err == nil || !strings.Contains(err.Error(), "CHECK constraint failed: foreign_key_check") {
		t.Fatalf("rebuild returned %v, want foreign key failure", err)
	}
	checkSQLiteMigrationString(t, db, "SELECT parent_id FROM children WHERE id = 1", "999")
	checkSQLiteMigrationString(t, db, "SELECT count(*) FROM pragma_foreign_key_list('children')", "0")
	checkSQLiteMigrationString(t, db, "SELECT count(*) FROM main.sqlite_schema WHERE name = '__gco_new_children'", "0")
}

func compileSQLiteRebuildSchema(t *testing.T, field, marker string, hasForeignKey bool) *ir.Schema {
	t.Helper()
	var relation string
	if hasForeignKey {
		relation = "parent Parent @relation(fields: [parentId], references: [id], onDelete: Cascade)"
	}
	src := fmt.Sprintf(`datasource db { provider = "sqlite" url = "unused" }
model Parent {
  id Int @id @default(autoincrement())
  %s
  @@map("parents")
  @@trigger(name: "audit_parent", timing: After, event: Insert, body: "INSERT INTO audit VALUES (NEW.id, '%s');")
}
model Child {
  id Int @id
  parentId Int @map("parent_id")
  %s
  @@map("children")
}
model Audit {
  id Int @id
  marker String
  @@map("audit")
}`, field, marker, relation)
	result := compiler.CompileFile("schema.gcorm", []byte(src))
	if result.HasErrors() {
		t.Fatal(result.Errors)
	}
	return result.Schema
}

func openSQLiteMigrationDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	db.SetMaxOpenConns(1)
	applySQLiteMigration(t, db, "PRAGMA foreign_keys = ON")
	return db
}

func applySQLiteMigration(t *testing.T, db *sql.DB, sqlText string) {
	t.Helper()
	if _, err := db.Exec(sqlText); err != nil {
		t.Fatalf("exec: %v\n%s", err, sqlText)
	}
}

func checkSQLiteMigrationString(t *testing.T, db *sql.DB, query, want string) {
	t.Helper()
	var got string
	if err := db.QueryRow(query).Scan(&got); err != nil || got != want {
		t.Fatalf("%s returned %q, error = %v, want %q", query, got, err, want)
	}
}

func TestSQLiteForeignKeyDown(t *testing.T) {
	schema := compileSQLiteRebuildSchema(t, "label String?", "old", true)
	gen := DDLGenerator{Dialect: "sqlite", Schema: schema}
	for _, old := range []*ir.Schema{nil, compileSQLiteRebuildSchema(t, "label String?", "old", false)} {
		db := openSQLiteMigrationDB(t)
		if old != nil {
			applySQLiteMigration(t, db, (DDLGenerator{Dialect: "sqlite", Schema: old}).GenerateUp(Diff(nil, old)))
		}
		cs := Diff(old, schema)
		applySQLiteMigration(t, db, gen.GenerateUp(cs))
		checkSQLiteMigrationString(t, db, "SELECT count(*) FROM pragma_foreign_key_list('children')", "1")
		applySQLiteMigration(t, db, gen.GenerateDown(cs))
		checkSQLiteMigrationString(t, db, "SELECT count(*) FROM pragma_foreign_key_list('children')", "0")
		want := "0"
		if old != nil {
			want = "1"
		}
		checkSQLiteMigrationString(t, db, "SELECT count(*) FROM sqlite_schema WHERE name='children'", want)
	}
}

func TestSQLiteRebuildRetainsExternalIndexes(t *testing.T) {
	old := compileSQLiteRebuildSchema(t, "label String?", "old", true)
	next := compileSQLiteRebuildSchema(t, `label String @default("new")`, "old", true)
	old.Models[0].Indexes = []*ir.Index{{Name: "remove_me", Fields: []string{"id"}}}
	db := openSQLiteMigrationDB(t)
	applySQLiteMigration(t, db, (DDLGenerator{Dialect: "sqlite", Schema: old}).GenerateUp(Diff(nil, old)))
	const index = `CREATE UNIQUE INDEX "ext;idx" ON parents(lower(label) DESC) WHERE label != 'a;b'`
	applySQLiteMigration(t, db, index)
	applySQLiteMigration(t, db, "INSERT INTO parents (label) VALUES ('test'); CREATE VIEW labels AS SELECT label FROM parents")
	gen := DDLGenerator{Dialect: "sqlite", Schema: next}
	cs := Diff(old, next)
	up := gen.GenerateUp(cs)
	if _, err := db.Exec(up); err == nil || !strings.Contains(err.Error(), "__gco_external_indexes") {
		t.Fatalf("standalone script did not protect external index: %v", err)
	}
	checkSQLiteMigrationString(t, db, "SELECT sql FROM sqlite_schema WHERE name='ext;idx'", index)
	applySQLiteMigration(t, db, "PRAGMA legacy_alter_table=OFF; PRAGMA foreign_keys=ON")
	if _, err := Deploy(t.Context(), db, "sqlite", singleMigrationDir(t, up)); err != nil {
		t.Fatal(err)
	}
	checkSQLiteMigrationString(t, db, "SELECT sql FROM sqlite_schema WHERE name='ext;idx'", index)
	checkSQLiteMigrationString(t, db, "SELECT count(*) FROM sqlite_schema WHERE name='remove_me'", "0")
	checkSQLiteMigrationString(t, db, "SELECT label FROM labels", "test")
	if _, err := db.Exec("INSERT INTO parents (label) VALUES ('TEST')"); err == nil {
		t.Fatal("lost external unique index")
	}
	if err := applyMigrationSQL(t.Context(), db, "sqlite", gen.GenerateDown(cs)); err != nil {
		t.Fatal(err)
	}
	checkSQLiteMigrationString(t, db, "SELECT sql FROM sqlite_schema WHERE name='ext;idx'", index)
	checkSQLiteMigrationString(t, db, "SELECT count(*) FROM sqlite_schema WHERE name='remove_me'", "1")
}

func TestSQLiteRebuildRollsBackBrokenDependencies(t *testing.T) {
	for _, dep := range []string{"CREATE INDEX external ON parents(label)", "CREATE VIEW external AS SELECT label FROM parents"} {
		t.Run(dep, func(t *testing.T) {
			old := compileSQLiteRebuildSchema(t, "label String?", "old", true)
			next := compileSQLiteRebuildSchema(t, "note String?", "old", true)
			db := openSQLiteMigrationDB(t)
			applySQLiteMigration(t, db, (DDLGenerator{Dialect: "sqlite", Schema: old}).GenerateUp(Diff(nil, old)))
			applySQLiteMigration(t, db, "INSERT INTO parents (label) VALUES ('test'); "+dep)
			up := (DDLGenerator{Dialect: "sqlite", Schema: next}).GenerateUp(Diff(old, next))
			if _, err := Deploy(t.Context(), db, "sqlite", singleMigrationDir(t, up)); err == nil || !strings.Contains(err.Error(), "external") {
				t.Fatalf("expected dependency failure, got %v", err)
			}
			checkSQLiteMigrationString(t, db, "SELECT status FROM __gco_migrations", "failed")
			checkSQLiteMigrationString(t, db, "SELECT label FROM parents", "test")
			checkSQLiteMigrationString(t, db, "SELECT count(*) FROM sqlite_schema WHERE name='external'", "1")
			checkSQLiteMigrationString(t, db, "PRAGMA foreign_keys", "1")
		})
	}
}

func TestSQLiteLegacyRebuildRejectsSilentIndexLoss(t *testing.T) {
	db := openSQLiteMigrationDB(t)
	applySQLiteMigration(t, db, "CREATE TABLE t(id INTEGER); CREATE INDEX manual ON t(id)")
	dir := sqliteRebuildDir(t, `CREATE TABLE "__gco_new_t" (id INTEGER);
DROP TABLE "t";
ALTER TABLE "__gco_new_t" RENAME TO "t";`)
	if _, err := Deploy(t.Context(), db, "sqlite", dir); err == nil || !strings.Contains(err.Error(), "manual") {
		t.Fatalf("expected index loss warning, got %v", err)
	}
	checkSQLiteMigrationString(t, db, "SELECT count(*) FROM sqlite_schema WHERE name='manual'", "1")
}

func TestSQLiteReplayIndexPrefix(t *testing.T) {
	db := openSQLiteMigrationDB(t)
	conn, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err = conn.ExecContext(t.Context(), "CREATE TEMP TABLE __gco_external_indexes(ddl TEXT)"); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{"create  INDEX i ON t(x)", "CREATE\nUnique\tINDEX i ON t(y)", "CREATE TABLE t(x)", "CREATE INDEX i ON t(x); DROP TABLE t"} {
		if _, err = conn.ExecContext(t.Context(), "DELETE FROM __gco_external_indexes; INSERT INTO __gco_external_indexes VALUES(?)", stmt); err != nil {
			t.Fatal(err)
		}
		got, err := sqliteExternalIndexes(t.Context(), conn)
		valid := strings.HasPrefix(stmt, "create") || strings.Contains(stmt, "Unique")
		if valid && (err != nil || len(got) != 1 || got[0] != stmt) || !valid && err == nil {
			t.Fatalf("%q: %v %v", stmt, got, err)
		}
	}
}

func TestSQLiteCheckRebuild(t *testing.T) {
	plain := testSchema(testModel("items", testField("id", "Int")))
	checked := testSchema(testModel("items", testField("id", "Int")))
	checked.Models[0].Checks = []*ir.Check{{Name: "positive", Expression: "id > 0"}}
	for _, add := range []bool{true, false} {
		before, after := plain, checked
		if !add {
			before, after = checked, plain
		}
		db := openSQLiteMigrationDB(t)
		gen := DDLGenerator{Dialect: "sqlite", Schema: before}
		applySQLiteMigration(t, db, gen.GenerateUp(Diff(nil, before)))
		applySQLiteMigration(t, db, "INSERT INTO items VALUES (1)")
		cs := Diff(before, after)
		gen.Schema = after
		check := func(script string, enforced bool) {
			t.Helper()
			applySQLiteMigration(t, db, script)
			checkSQLiteMigrationString(t, db, "SELECT count(*) FROM items WHERE id = 1", "1")
			_, err := db.Exec("INSERT INTO items VALUES (-1)")
			if (err != nil) != enforced || err != nil && !strings.Contains(err.Error(), "positive") {
				t.Fatalf("expected positive check enforced=%t, got %v", enforced, err)
			}
			applySQLiteMigration(t, db, "DELETE FROM items WHERE id = -1")
		}
		check(gen.GenerateUp(cs), add)
		check(gen.GenerateDown(cs), !add)
	}
}

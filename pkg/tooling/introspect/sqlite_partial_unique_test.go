package introspect

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arsfy/gcorm/pkg/schema/compiler"
	"github.com/arsfy/gcorm/pkg/tooling/dbpush"
)

func TestIntrospectSQLitePartialUniqueRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "samples.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE samples (
      id INTEGER PRIMARY KEY AUTOINCREMENT, dataset_id INTEGER NOT NULL, slot INTEGER NOT NULL, state TEXT NOT NULL
    );
    CREATE UNIQUE INDEX "one WHERE (open)" ON samples ("dataset_id","slot")
      WHERE state = 'open; (where)';
    INSERT INTO samples(dataset_id,slot,state) VALUES(1,2,'closed'),(1,2,'closed'),(1,2,'open; (where)');`); err != nil {
		t.Fatal(err)
	}
	output := t.TempDir()
	if err := Run([]string{"--url", path, "--output", output}); err != nil {
		t.Fatal(err)
	}
	src, err := os.ReadFile(filepath.Join(output, "schema.gcorm"))
	if err != nil {
		t.Fatal(err)
	}
	r := compiler.CompileFile("schema.gcorm", src)
	if r.HasErrors() {
		t.Fatalf("%v\n%s", r.Errors, src)
	}
	m := r.Schema.Models[0]
	if len(m.UniqueConstraints) != 0 || len(m.Indexes) != 1 || m.Indexes[0].Where != `state = 'open; (where)'` || m.Indexes[0].Name != "one WHERE (open)" || !m.Indexes[0].IsUnique {
		t.Fatalf("lost partial unique semantics:\n%s", src)
	}
	if result, err := dbpush.Push(t.Context(), db, dbpush.Options{SchemaFS: os.DirFS(output), DatabaseURL: path}); err != nil || !result.Noop {
		t.Fatalf("push of introspection: %v, %+v\n%s", err, result, src)
	}
	if _, err := db.Exec(`INSERT INTO samples(dataset_id,slot,state) VALUES(1,2,'open; (where)')`); err == nil || !strings.Contains(err.Error(), "UNIQUE") {
		t.Fatalf("duplicate after export: %v", err)
	}
	for _, option := range []string{"COLLATE NOCASE", "DESC"} {
		if _, err := db.Exec("CREATE UNIQUE INDEX special ON samples(state " + option + ") WHERE dataset_id=0"); err != nil {
			t.Fatal(err)
		}
		if err := Run([]string{"--url", path, "--output", output}); err == nil || !strings.Contains(err.Error(), "special") {
			t.Fatalf("silently weakened %s: %v", option, err)
		}
		if _, err := db.Exec("DROP INDEX special"); err != nil {
			t.Fatal(err)
		}
	}
}

func TestIntrospectSQLiteForeignKeyRoundTrip(t *testing.T) {
	source := filepath.Join(t.TempDir(), "source.db")
	db, err := sql.Open("sqlite", source)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE parents(id INTEGER PRIMARY KEY);
CREATE TABLE children(id INTEGER PRIMARY KEY, parent_id INTEGER REFERENCES parents(id) ON DELETE SET NULL ON UPDATE NO ACTION);`); err != nil {
		t.Fatal(err)
	}
	output := t.TempDir()
	if err := Run([]string{"--url", source, "--output", output}); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "target.db")
	fresh, err := sql.Open("sqlite", target)
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Close()
	for _, noop := range []bool{false, true} {
		result, err := dbpush.Push(t.Context(), fresh, dbpush.Options{SchemaFS: os.DirFS(output), DatabaseURL: target})
		if err != nil || result.Noop != noop {
			t.Fatalf("push: %+v, %v", result, err)
		}
	}
	var del, update string
	if err := fresh.QueryRow(`SELECT on_delete, on_update FROM pragma_foreign_key_list('children')`).Scan(&del, &update); err != nil || del != "SET NULL" || update != "NO ACTION" {
		t.Fatal(del, update, err)
	}
}

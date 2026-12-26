package dbpush

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPostgresPushUnmanagedIndex(t *testing.T) {
	p := openPostgresPushDB(t)
	const managed = `model Entry {
 id Int @id
 uid Int
 done Boolean
 @@map("entry")
 @@index([uid],name:"shared",where:"NOT done")
 }
 model Other {
 id Int @id
 @@map("entry")
 @@schema("{{b}}_other")
 }`
	protected := strings.Replace(managed, `@@index([uid],name:"shared",where:"NOT done")`, `@@unmanagedIndex("shared")`, 1)
	p.push(managed, false)
	p.exec("CREATE INDEX shared ON " + p.base + "_other.entry(id)")
	var oid string
	if err := p.db.QueryRow("SELECT 'shared'::regclass::oid").Scan(&oid); err != nil {
		t.Fatal(err)
	}
	opts := Options{SchemaFS: triggerFS(p.content(protected)), DatabaseURL: p.dsn, AllowDestructive: true, DryRun: true}
	result, err := Push(t.Context(), p.db, opts)
	if err != nil || result.ChangeCount != 1 || !strings.Contains(result.Statements[0], "_other") {
		t.Fatalf("%+v %v", result, err)
	}
	path := filepath.Join(t.TempDir(), "test.gcorm")
	if err := os.WriteFile(path, []byte(p.content(protected)), 0600); err != nil {
		t.Fatal(err)
	}
	args := []string{"--schema", path, "--url", p.dsn, "--force"}
	if err := Run(append(args, "--dry-run")); err != nil {
		t.Fatal(err)
	}
	p.check("2", "SELECT count(*) FROM pg_indexes WHERE indexname='shared' AND schemaname IN ($1,$2)", p.base, p.base+"_other")
	if err := Run(args); err != nil {
		t.Fatal(err)
	}
	p.check("1", "SELECT count(*) FROM pg_indexes WHERE indexname='shared' AND schemaname IN ($1,$2)", p.base, p.base+"_other")
	p.requireNoop(protected)
	for _, bad := range []string{strings.Replace(protected, "uid Int", "", 1), strings.Replace(protected, "done Boolean", "", 1), protected[strings.Index(protected, "model Other"):]} {
		opts.SchemaFS = triggerFS(p.content(bad))
		opts.DryRun = false
		if _, err := Push(t.Context(), p.db, opts); err == nil || !strings.Contains(err.Error(), "protected index") {
			t.Fatalf("expected protection: %v", err)
		}
	}
	if r := p.push(managed, false); !r.Noop || len(r.AppliedIndexOwnership) != 1 || r.AppliedIndexOwnership[0].String() != "release "+p.base+".entry.shared" {
		t.Fatal(r)
	}
	p.requireNoop(managed)
	p.requireNoop(protected)
	p.check(oid, "SELECT 'shared'::regclass::oid")
	opts.SchemaFS = triggerFS(p.content(strings.Replace(protected, `@@unmanagedIndex("shared")`, "", 1)))
	opts.AllowDestructive = false
	if _, err := Push(t.Context(), p.db, opts); err == nil || !strings.Contains(err.Error(), "DropIndex entry.shared") {
		t.Fatalf("expected review: %v", err)
	}
	p.exec("DROP INDEX shared")
	for range 2 {
		if result := p.push(protected, false); !result.Noop || len(result.Warnings) != 1 || !strings.Contains(result.Warnings[0], "missing") {
			t.Fatalf("%+v", result)
		}
	}
	p.exec("ALTER TABLE entry RENAME CONSTRAINT entry_pkey TO shared")
	opts.SchemaFS = triggerFS(p.content(protected))
	opts.AllowDestructive = true
	if _, err := Push(t.Context(), p.db, opts); err == nil || !strings.Contains(err.Error(), "primary key") {
		t.Fatalf("expected protected PK error: %v", err)
	}
}

func TestPostgresPushPreservesUnsupportedIndexes(t *testing.T) {
	p := openPostgresPushDB(t)
	const body = `model Item {
 id Int @id
 value String
 @@map("items")
 }`
	p.push(body, false)
	p.exec("CREATE INDEX extra ON items(id) INCLUDE(value)")
	p.exec("CREATE INDEX custom ON items USING hash(value)")
	p.exec("CREATE UNIQUE INDEX descending ON items(value DESC) WHERE id > 0")
	p.exec("CREATE UNIQUE INDEX prefixed ON items(value text_pattern_ops)")
	p.exec(`CREATE UNIQUE INDEX collated ON items(value COLLATE "C") WHERE id > 0`)
	result := p.push(body, true)
	if !result.Noop || len(result.Warnings) != 5 {
		t.Fatal(result)
	}
	simple := strings.Replace(body, `@@map("items")`, `@@map("items") @@unique([value], name:"descending", where:"id > 0")`, 1)
	_, err := Push(t.Context(), p.db, Options{SchemaFS: triggerFS(p.content(simple)), DatabaseURL: p.dsn, AllowDestructive: true})
	if err == nil || !strings.Contains(err.Error(), "items.descending") {
		t.Fatal(err)
	}
	p.check("5", "SELECT count(*) FROM pg_indexes WHERE schemaname=current_schema() AND indexname IN ('extra','custom','descending','prefixed','collated')")
}

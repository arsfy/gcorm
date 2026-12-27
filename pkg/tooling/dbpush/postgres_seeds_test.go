package dbpush

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/arsfy/gcorm/pkg/tooling/internal/schemautil"
	"github.com/arsfy/gcorm/pkg/tooling/migrate"
)

const seedSchema = `model RunState {
 singleton Boolean @id @default(true)
 revision BigInt @default(0)
 updates Int @default(0)
 @@check(name:"singleton_only",expression:"singleton")
 @@map("run_state")
}
seed EnsureRunState {
 mode=Idempotent
 source=sqlFile("init.sql")
 dependsOn=[RunState]
}
seed Count {
 mode=Once
 source=sqlFile("count.sql")
 dependsOn=[RunState]
}`

func runStateSeedFiles(p *postgresPushDB) fstest.MapFS {
	files := triggerFS(p.content(seedSchema))
	files["init.sql"] = &fstest.MapFile{Data: []byte("INSERT INTO run_state DEFAULT VALUES ON CONFLICT(singleton) DO NOTHING;")}
	files["count.sql"] = &fstest.MapFile{Data: []byte("/* marker */ UPDATE run_state SET updates=updates+1 WHERE $$a;b$$='a;b';")}
	return files
}

func TestPostgresPushSeedRace(t *testing.T) {
	p := openPostgresPushDB(t)
	files := runStateSeedFiles(p)
	opts := Options{SchemaFS: files, DatabaseURL: p.dsn, DryRun: true}
	ctx := t.Context()
	result, err := Push(ctx, p.db, opts)
	if err != nil || len(result.PlannedSeeds) != 2 || len(result.AppliedSeeds) != 0 || strings.Contains(fmt.Sprint(result), "a;b") {
		t.Fatal(result, err)
	}
	p.check("true", "SELECT to_regclass('run_state') IS NULL AND to_regclass('__gco_seeds') IS NULL AND to_regclass('__gco_schema_pushes') IS NULL")
	opts.DryRun = false
	opts.DisableLock = true // A seed project must still serialize its Once check.
	type response struct {
		r   *Result
		err error
	}
	ch := make(chan response, 2)
	for range 2 {
		db, err := sql.Open("pgx", p.dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		go func() { r, err := Push(ctx, db, opts); ch <- response{r, err} }()
	}
	total := 0
	for range 2 {
		r := <-ch
		if r.err != nil {
			t.Fatal(r.err)
		}
		total += len(r.r.AppliedSeeds)
	}
	if total != 3 {
		t.Fatal(total)
	}
	p.check("1", "SELECT updates FROM run_state")
	p.check("1", "SELECT count(*) FROM __gco_seeds")
	p.exec("UPDATE run_state SET revision=99")
	result, err = Push(ctx, p.db, opts)
	if err != nil || !result.Noop || result.ChangeCount != 0 || len(result.Statements) != 0 || len(result.AppliedSeeds) != 1 || result.AppliedSeeds[0].Mode != "Idempotent" {
		t.Fatal(result, err)
	}
	p.check("99", "SELECT revision FROM run_state")
	p.exec("DELETE FROM run_state")
	if _, err := Push(ctx, p.db, opts); err != nil {
		t.Fatal(err)
	}
	p.check("0:0", "SELECT revision||':'||updates FROM run_state")
	opts.DryRun = true
	opts.SkipIntrospection = true
	if r, err := Push(ctx, p.db, opts); err != nil || len(r.PlannedSeeds) != 1 || strings.Contains(fmt.Sprint(r), "a;b") {
		t.Fatal(r, err)
	}
	if _, err := Push(ctx, nil, opts); err == nil {
		t.Fatal("offline preview bypassed history")
	}
	t.Setenv("GCORM_SEED_TEST_DSN", p.dsn)
	files["schema.gcorm"].Data = []byte(strings.Replace(p.content(seedSchema), "\"unused\"", "env(\"GCORM_SEED_TEST_DSN\")", 1))
	opts.DatabaseURL = ""
	if r, err := Push(ctx, p.db, opts); err != nil || len(r.PlannedSeeds) != 1 {
		t.Fatal(r, err)
	}
	files["count.sql"].Data = []byte("UPDATE run_state SET updates=2")
	for _, skip := range []bool{true, false} {
		opts.SkipIntrospection = skip
		if _, err := Push(ctx, p.db, opts); err == nil || !strings.Contains(err.Error(), "checksum") {
			t.Fatal(err)
		}
	}
}

func TestPostgresPushSeedRollback(t *testing.T) {
	p := openPostgresPushDB(t)
	files := runStateSeedFiles(p)
	opts := Options{SchemaFS: files, DatabaseURL: p.dsn}
	original := files["count.sql"].Data
	files["count.sql"].Data = []byte("UPDATE run_state SET updates=1; INSERT INTO run_state(singleton) VALUES(false) /*secret-text*/;")
	_, err := Push(t.Context(), p.db, opts)
	if err == nil || !strings.Contains(err.Error(), "23514") || strings.Contains(err.Error(), "secret-text") {
		t.Fatal(err)
	}
	p.check("true", "SELECT to_regclass('run_state') IS NULL AND to_regclass('__gco_seeds') IS NULL")
	files["count.sql"].Data = original
	if _, err := Push(t.Context(), p.db, opts); err != nil {
		t.Fatal(err)
	}
	p.check("1", "SELECT updates FROM run_state")
}

func TestPostgresPushSeedWithDeploy(t *testing.T) {
	p := openPostgresPushDB(t)
	files := runStateSeedFiles(p)
	opts := Options{SchemaFS: files, DatabaseURL: p.dsn}
	// Give Push and a seed-only migration the same Once ID and checksum.
	p.push(strings.Split(seedSchema, "seed EnsureRunState")[0], false)
	result, err := Push(t.Context(), p.db, opts)
	if err != nil || !result.Noop {
		t.Fatal(result, err)
	}

	dir := t.TempDir()
	writeSeedMigration(t, dir, "001", files)
	for range 2 {
		if _, err := migrate.Deploy(t.Context(), p.db, "postgresql", dir); err != nil {
			t.Fatal(err)
		}
	}
	p.check("1", "SELECT updates FROM run_state")
}

func writeSeedMigration(t *testing.T, dir, id string, files fstest.MapFS) {
	t.Helper()
	project, err := schemautil.LoadFS(files, "")
	if err != nil {
		t.Fatal(err)
	}
	before := *project.Schema
	before.Seeds = nil
	writeMigration(t, dir, id, migrate.DDLGenerator{Schema: project.Schema, Dialect: "postgresql"}, migrate.Diff(&before, project.Schema))
}
func writeMigration(t *testing.T, dir, id string, gen migrate.DDLGenerator, cs *migrate.Changeset) {
	t.Helper()
	if cs.Err != nil {
		t.Fatal(cs.Err)
	}
	if down := gen.GenerateDown(cs); !strings.Contains(down, "cannot be automatically reversed") || strings.Contains(down, "DELETE FROM") {
		t.Fatal(down)
	}
	path := filepath.Join(dir, id)
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{"manifest.json": "{}", "up.sql": gen.GenerateUp(cs)} {
		if err := os.WriteFile(filepath.Join(path, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPostgresPushSeedEnumCommit(t *testing.T) {
	const old = "enum Status {\n PENDING\n}\nmodel Item {\n id Int @id\n status Status @default(PENDING)\n}\n"
	const next = `enum Status {
 PENDING
 DONE
}
model Item {
 id Int @id
 status Status @default(PENDING)
 final Status @default(DONE)
}
seed Finish {
 mode=Once
 source=sqlFile("finish.sql")
 dependsOn=[Item]
}`
	for _, mode := range []string{"push", "deploy"} {
		t.Run(mode, func(t *testing.T) {
			p := openPostgresPushDB(t)
			p.push(old, false)
			p.exec(`INSERT INTO "Item"(id) VALUES (2)`)
			files := triggerFS(p.content(next))
			files["finish.sql"] = &fstest.MapFile{Data: []byte(`INSERT INTO "Item"(id) VALUES (1); INSERT INTO "Item"(id) VALUES (2);`)}
			opts := Options{SchemaFS: files, DatabaseURL: p.dsn, AllowDestructive: true}
			run := func() error { _, err := Push(t.Context(), p.db, opts); return err }
			dir := t.TempDir()
			if mode == "deploy" {
				project, err := schemautil.LoadFS(files, "")
				if err != nil {
					t.Fatal(err)
				}
				gen := migrate.DDLGenerator{Schema: project.Schema, Dialect: "postgresql"}
				writeMigration(t, dir, "001", gen, migrate.Diff(compileTestContent(t, p.content(old)), project.Schema))
				run = func() error { _, err := migrate.Deploy(t.Context(), p.db, "postgresql", dir); return err }
			}
			err := run()
			if err == nil || !strings.Contains(err.Error(), "enum changes were already committed") || !strings.Contains(err.Error(), "23505") {
				t.Fatal(err)
			}
			p.check("{PENDING,DONE}", `SELECT enum_range(NULL::"Status")::text`)
			p.check("2", `SELECT string_agg(id::text,',') FROM "Item"`)
			p.check("true", `SELECT to_regclass('__gco_seeds') IS NULL AND NOT EXISTS (SELECT FROM pg_attribute WHERE attrelid='"Item"'::regclass AND attname='final')`)
			if mode == "deploy" {
				p.check("failed", `SELECT status FROM __gco_migrations`)
				if err := migrate.Resolve(t.Context(), p.db, "postgresql", dir, "001", "rolled_back"); err != nil {
					t.Fatal(err)
				}
			}
			p.exec(`DELETE FROM "Item" WHERE id=2`)
			if err := run(); err != nil {
				t.Fatal(err)
			}
			p.check("2", `SELECT count(*) FROM "Item" WHERE final='DONE'`)
			p.check("1", `SELECT count(*) FROM __gco_seeds`)
			result, err := Push(t.Context(), p.db, opts)
			if err != nil || !result.Noop || len(result.PlannedSeeds) != 0 {
				t.Fatal(result, err)
			}
		})
	}
}

func TestPostgresPushSeedAfterDeploy(t *testing.T) {
	p := openPostgresPushDB(t)
	p.push(strings.Split(seedSchema, "seed EnsureRunState")[0], false)
	files := runStateSeedFiles(p)
	files["init.sql"].Data = []byte(`INSERT INTO run_state DEFAULT VALUES ON CONFLICT(singleton) DO UPDATE SET revision=run_state.revision+1;`)
	dir := t.TempDir()
	writeSeedMigration(t, dir, "001", files)
	errs := make(chan error, 2)
	for range 2 {
		go func() { _, err := migrate.Deploy(t.Context(), p.db, "postgresql", dir); errs <- err }()
	}
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	p.check("0:1", "SELECT revision||':'||updates FROM run_state")
	result, err := Push(t.Context(), p.db, Options{SchemaFS: files, DatabaseURL: p.dsn})
	if err != nil || !result.Noop || len(result.AppliedSeeds) != 1 {
		t.Fatal(result, err)
	}
	p.check("1:1", "SELECT revision||':'||updates FROM run_state")
}

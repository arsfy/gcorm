package introspect

import (
	"bytes"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arsfy/gcorm/pkg/tooling/dbpush"
	"github.com/arsfy/gcorm/pkg/tooling/internal/schemautil"
	"github.com/arsfy/gcorm/pkg/tooling/migrate"
	"github.com/arsfy/gcorm/testdata/inbox"
)

var introspectPostgresSeq atomic.Int64

func postgresIntrospectTestURL() string {
	if raw := os.Getenv("GCO_TEST_POSTGRES_URL"); raw != "" {
		return raw
	}
	return os.Getenv("GCORM_TEST_POSTGRES_URL")
}

func TestIntrospectPostgresInboxRoundTrip(t *testing.T) {
	raw := postgresIntrospectTestURL()
	if raw == "" {
		t.Skip("set GCO_TEST_POSTGRES_URL to test PostgreSQL introspection")
	}
	for _, existing := range []bool{false, true} {
		label := "fresh"
		if existing {
			label = "existing"
		}
		t.Run(label, func(t *testing.T) {
			base := fmt.Sprintf("gco_intro_%d_%d", time.Now().UnixNano(), introspectPostgresSeq.Add(1))
			dsn := withQueryParam(t, raw, "search_path", base)
			db, err := sql.Open("pgx", dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			defer func() {
				if _, err := db.Exec("DROP SCHEMA IF EXISTS " + base + "_inbox, " + base + " CASCADE"); err != nil {
					t.Error(err)
				}
			}()
			files := inbox.Project(t, base)
			pushOpts := dbpush.Options{SchemaFS: files, DatabaseURL: dsn}
			if existing {
				if _, err := db.Exec("CREATE SCHEMA " + base); err != nil {
					t.Fatal(err)
				}
				if _, err := db.Exec(inbox.Existing(base)); err != nil {
					t.Fatal(err)
				}
				pushOpts.AdoptFunctions = []string{"InboxChapter", "InboxSignalUser", "InboxSourceChange"}
				pushOpts.AdoptTriggers = []string{"Comment.inbox_comment", "Reply.inbox_reply", "SystemMessage.inbox_message"}
			}
			if _, err := dbpush.Push(t.Context(), db, pushOpts); err != nil {
				t.Fatal(err)
			}
			if !existing {
				if _, err := db.Exec("CREATE INDEX by_total ON " + base + "_inbox.notification(total DESC)"); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := db.Exec("CREATE UNIQUE INDEX by_likes ON comment(likes DESC) WHERE likes > 0"); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(`CREATE FUNCTION external_watch() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NEW; END $$;
CREATE TRIGGER native_watch BEFORE UPDATE OF likes ON comment FOR EACH ROW EXECUTE FUNCTION external_watch()`); err != nil {
				t.Fatal(err)
			}
			original, output := inbox.Write(t, files), t.TempDir()
			args := []string{"--url", dsn, "--output", output, "--schema", original}
			for range 2 {
				if err := Run(args); err != nil {
					t.Fatal(err)
				}
			}
			data, err := os.ReadFile(filepath.Join(output, "schema.gcorm"))
			if err != nil {
				t.Fatal(err)
			}
			src := string(data)
			for _, want := range []string{`WARNING: index "by_likes" cannot be represented`, `@@unmanagedIndex("by_likes")`, `WARNING: external trigger "native_watch" not exported`, `@@unmanagedIndex("by_total")`, "@@unique(", "where: ", `name: "one_open_book"`, "@@check(", "@identity(Always)", "@identity(ByDefault)", "function InboxChapter", "sqlFile(\"functions/chapter.sql\")", "function: InboxSourceChange", `args: ["rid"]`, "seed InboxClock", `sqlFile("seeds/inbox_clock.sql")`} {
				if !strings.Contains(src, want) {
					t.Errorf("missing %s in export\n%s", want, src)
				}
			}
			if strings.Contains(src, `WARNING: index "one_open_book"`) || strings.Contains(src, `name: "by_likes"`) || strings.Contains(src, "__gco_") || strings.Contains(src, "VALUES (true, 0)") {
				t.Fatal(src)
			}
			for name, file := range files {
				if !strings.HasSuffix(name, ".sql") {
					continue
				}
				exported, err := os.ReadFile(filepath.Join(output, name))
				if err != nil || !bytes.Equal(exported, file.Data) {
					t.Fatal(name, err)
				}
			}
			compiled, err := schemautil.LoadFromConfig(output, "")
			if err != nil {
				t.Fatal(err)
			}
			live, err := dbpush.IntrospectDatabase(t.Context(), db, "postgresql", compiled.Schema, dsn)
			if err != nil {
				t.Fatal(err)
			}
			cs := migrate.Diff(live, compiled.Schema)
			if cs.Err != nil || len(cs.Changes) > 0 {
				t.Fatalf("catalog diff %v: %+v\n%s", cs.Err, cs.Changes, src)
			}
			result, err := dbpush.Push(t.Context(), db, dbpush.Options{SchemaFS: os.DirFS(output), DatabaseURL: dsn, DryRun: true})
			if err != nil || !result.Noop || len(result.PlannedSeeds) != 1 || len(result.Statements) != 0 {
				t.Fatal(result, err)
			}

			// A bare catalog has no way to infer a project's initialization DML.
			bare := t.TempDir()
			if err := Run([]string{"--url", dsn, "--output", bare}); err != nil {
				t.Fatal(err)
			}
			standalone, err := schemautil.LoadFromConfig(bare, "")
			if err != nil || len(standalone.Schema.Seeds) != 0 {
				t.Fatal(standalone, err)
			}
			// A key constraint cannot be represented by @@unmanagedIndex. Refuse
			// to overwrite the existing export with a weaker constraint.
			if _, err := db.Exec("ALTER TABLE comment ADD CONSTRAINT manual UNIQUE NULLS NOT DISTINCT (content)"); err != nil {
				t.Fatal(err)
			}
			if err := Run(args); err == nil || !strings.Contains(err.Error(), "comment.manual") || !strings.Contains(err.Error(), "NULLS NOT DISTINCT") {
				t.Fatal(err)
			}
			if after, err := os.ReadFile(filepath.Join(output, "schema.gcorm")); err != nil || !bytes.Equal(data, after) {
				t.Fatal("existing export was modified", err)
			}
		})
	}
}

func TestIntrospectPreservesSQLSources(t *testing.T) {
	const content = `datasource db {
 provider="postgresql"
 url=env("DATABASE_URL")
}
model Item {
 id Int @id
}
seed Init {
 mode=Once
 source=sqlFile("sql/init.sql")
 dependsOn=[Item]
}`
	const file = "sql/init.sql"
	sources := map[string][]byte{file: []byte(`INSERT INTO "Item" VALUES (1);`), "unused.sql": []byte("unused")}
	dir := t.TempDir()
	if err := writeProject(dir, content, sources); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "unused.sql")); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	edited := []byte("local edits")
	dst := filepath.Join(dir, file)
	if err := os.WriteFile(dst, edited, 0600); err != nil {
		t.Fatal(err)
	}
	if err := writeProject(dir, content, sources); err == nil || !strings.Contains(err.Error(), "overwrite") {
		t.Fatal(err)
	}
	data, err := os.ReadFile(dst)
	if err != nil || !bytes.Equal(data, edited) {
		t.Fatal(string(data), err)
	}
	dir = t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, "sql")); err == nil {
		if err := writeProject(dir, content, sources); err == nil {
			t.Fatal("followed symlink")
		}
		if _, err := os.Stat(filepath.Join(outside, "init.sql")); !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
}

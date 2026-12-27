package dbpush

import (
	"strings"
	"testing"
)

func TestPostgresPushChecks(t *testing.T) {
	p := openPostgresPushDB(t)
	const base = `model Broadcast {
 id BigInt @id @default(autoincrement())
 kind String @db.Text
 audience String @db.Text
 postId BigInt? @map("post_id")
 @@map("broadcast")
 @@check(name:"valid_kind",expression:"kind IN ('announcement','post_announcement')")
 @@check(name:"valid_audience",expression:"audience IN ('all','uids')")
 @@check(name:"valid_post",expression:"(kind = 'post_announcement') = (post_id IS NOT NULL)")
 @@check(name:"valid_id",expression:"post_id > 0")
 }
 model Clock {
 singleton Boolean @id @default(true)
 @@check(name:"clock_true",expression:"singleton")
 @@map("clock")
 }`
	p.push(base, false)
	p.requireNoop(base)
	const insert = "INSERT INTO broadcast(kind,audience,post_id) VALUES "
	p.exec(insert + "('announcement','all',NULL),('post_announcement','uids',1)")
	for values, name := range map[string]string{
		"('announcement','all',1)":          "valid_post",
		"('post_announcement','uids',NULL)": "valid_post",
		"('other','all',NULL)":              "valid_kind",
		"('announcement','bad',NULL)":       "valid_audience",
		"('post_announcement','uids',-2)":   "valid_id",
	} {
		_, err := p.db.Exec(insert + values)
		requirePGError(t, err, "23514", name)
	}
	_, err := p.db.Exec(insert + "(NULL,'all',NULL)")
	requirePGError(t, err, "23502", "")
	_, err = p.db.Exec("INSERT INTO clock VALUES(false)")
	requirePGError(t, err, "23514", "clock_true")
	p.exec("INSERT INTO clock DEFAULT VALUES")
	_, err = p.db.Exec("INSERT INTO clock DEFAULT VALUES")
	requirePGError(t, err, "23505", "clock_pkey")
	change := func(to string) string { return strings.Replace(base, "post_id > 0", to, 1) }
	opts := Options{SchemaFS: triggerFS(p.content(change("post_id > 1"))), DatabaseURL: p.dsn}
	if _, err := Push(t.Context(), p.db, opts); err == nil || !strings.Contains(err.Error(), "broadcast.valid_id") {
		t.Fatal(err)
	}
	opts.AllowDestructive = true
	_, err = Push(t.Context(), p.db, opts)
	requirePGError(t, err, "23514", "valid_id")
	p.requireNoop(base)
	result := p.push(change("post_id >= 0"), true)
	if result.ChangeCount != 2 {
		t.Fatal(result)
	}
	p.requireNoop(change("post_id >= 0"))
	p.push(base, true)
	p.exec("ALTER TABLE broadcast DROP CONSTRAINT valid_id, ADD CONSTRAINT valid_id CHECK(post_id>0) NOT VALID")
	if _, err := Push(t.Context(), p.db, opts); err == nil || !strings.Contains(err.Error(), "NOT VALID") {
		t.Fatal(err)
	}
	p.check("false", "SELECT convalidated::text FROM pg_constraint WHERE conrelid='broadcast'::regclass AND conname='valid_id'")
}

func TestPostgresPushPreservesUnsupportedChecks(t *testing.T) {
	p := openPostgresPushDB(t)
	const keep = `model Clock { id Int @id }`
	const base = keep + `
model Entry {
 id Int @id
 postId Int? @map("post_id")
 extra Int?
 @@map("entry")
}`
	p.push(base, false)
	p.exec("ALTER TABLE entry ADD CONSTRAINT manual CHECK (post_id > 0) NOT VALID")
	// Dropping an independent column is still allowed after review.
	after := strings.Replace(base, "extra Int?", "", 1)
	result := p.push(after, true)
	if !strings.Contains(strings.Join(result.Warnings, " "), "entry.manual") {
		t.Fatal(result.Warnings)
	}
	for _, target := range []string{keep, strings.Replace(after, `postId Int? @map("post_id")`, "", 1)} {
		for _, preview := range []bool{true, false} {
			_, err := Push(t.Context(), p.db, Options{
				SchemaFS: triggerFS(p.content(target)), DatabaseURL: p.dsn, DryRun: preview, AllowDestructive: true,
			})
			if err == nil || !strings.Contains(err.Error(), "manual") || !strings.Contains(err.Error(), "NOT VALID") {
				t.Fatal(err)
			}
		}
	}
	p.check("false", "SELECT convalidated::text FROM pg_constraint WHERE conrelid='entry'::regclass AND conname='manual'")
	_, err := p.db.Exec("INSERT INTO entry VALUES(1,-1)")
	requirePGError(t, err, "23514", "manual")
}

func TestPostgresPreviewUsesProjectNamespaceAndIsolatesProbes(t *testing.T) {
	p := openPostgresPushDB(t)
	p.db.SetMaxOpenConns(1)
	const body = `model Item {
 id Int @id
 kind String
 at DateTime @db.Timestamp(6)
 @@check(name:"valid_kind",expression:"kind IN ('a','b')")
 @@check(name:"valid_id",expression:"id > 0")
 @@unique([at], name:"idx_at", where:"at > '2020-01-01'")
}`
	// The embedded pool points at p.base, while the project uses a different schema.
	src := strings.Replace(p.content(body), `url      = "unused"`, `url = "unused"
 schema = "`+p.base+`_custom"`, 1)
	push := func(source string, preview, force bool) *Result {
		t.Helper()
		res, err := Push(t.Context(), p.db, Options{SchemaFS: triggerFS(source), DryRun: preview, AllowDestructive: force})
		if err != nil {
			t.Fatal(err)
		}
		p.check(p.base, "SELECT current_schema()")
		return res
	}
	push(src, true, false)
	p.check("true", "SELECT to_regnamespace('"+p.base+"_custom') IS NULL")
	push(src, false, false)
	if r := push(src, true, false); !r.Noop {
		t.Fatal(r.Statements)
	}
	more := strings.Replace(src, "kind String", "kind String\n extra Int?", 1)
	for _, preview := range []bool{true, false} {
		r := push(more, preview, false)
		if r.ChangeCount != 1 || !strings.Contains(strings.Join(r.Statements, " "), "ADD COLUMN") {
			t.Fatal(r.Statements)
		}
	}
	next := strings.NewReplacer("extra Int?", "extra Int?\n other Int?", "id > 0", "other > 0").Replace(more)
	for _, preview := range []bool{true, false} {
		r := push(next, preview, true)
		if r.ChangeCount != 3 || strings.Contains(strings.Join(r.Statements, " "), "valid_kind") {
			t.Fatal(r.Statements)
		}
	}
	if r := push(next, true, false); !r.Noop {
		t.Fatal(r.Statements)
	}
}

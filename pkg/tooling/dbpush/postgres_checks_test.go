package dbpush

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestPostgresPushChecks(t *testing.T) {
	p := openPostgresPushDB(t)
	const base = `model TreeNode {
 id BigInt @id @default(autoincrement())
 kind String @db.Text
 encoding String @db.Text
 parentId BigInt? @map("parent_id")
 @@map("tree_node")
 @@check(name:"valid_kind",expression:"kind IN ('root','child')")
 @@check(name:"valid_encoding",expression:"encoding IN ('plain','binary')")
 @@check(name:"valid_parent",expression:"(kind = 'child') = (parent_id IS NOT NULL)")
 @@check(name:"valid_id",expression:"parent_id > 0")
 }
 model RunState {
 singleton Boolean @id @default(true)
 @@check(name:"singleton_only",expression:"singleton")
 @@map("run_state")
 }`
	p.push(base, false)
	p.requireNoop(base)
	const insert = "INSERT INTO tree_node(kind,encoding,parent_id) VALUES "
	p.exec(insert + "('root','plain',NULL),('child','binary',1)")
	for values, name := range map[string]string{
		"('root','plain',1)":      "valid_parent",
		"('child','binary',NULL)": "valid_parent",
		"('other','plain',NULL)":  "valid_kind",
		"('root','bad',NULL)":     "valid_encoding",
		"('child','binary',-2)":   "valid_id",
	} {
		_, err := p.db.Exec(insert + values)
		requirePGError(t, err, "23514", name)
	}
	_, err := p.db.Exec(insert + "(NULL,'plain',NULL)")
	requirePGError(t, err, "23502", "")
	_, err = p.db.Exec("INSERT INTO run_state VALUES(false)")
	requirePGError(t, err, "23514", "singleton_only")
	p.exec("INSERT INTO run_state DEFAULT VALUES")
	_, err = p.db.Exec("INSERT INTO run_state DEFAULT VALUES")
	requirePGError(t, err, "23505", "run_state_pkey")
	change := func(to string) string { return strings.Replace(base, "parent_id > 0", to, 1) }
	opts := Options{SchemaFS: triggerFS(p.content(change("parent_id > 1"))), DatabaseURL: p.dsn}
	if _, err := Push(t.Context(), p.db, opts); err == nil || !strings.Contains(err.Error(), "tree_node.valid_id") {
		t.Fatal(err)
	}
	opts.AllowDestructive = true
	_, err = Push(t.Context(), p.db, opts)
	requirePGError(t, err, "23514", "valid_id")
	p.requireNoop(base)
	result := p.push(change("parent_id >= 0"), true)
	if result.ChangeCount != 2 {
		t.Fatal(result)
	}
	p.requireNoop(change("parent_id >= 0"))
	p.push(base, true)
	p.exec("ALTER TABLE tree_node DROP CONSTRAINT valid_id, ADD CONSTRAINT valid_id CHECK(parent_id>0) NOT VALID")
	if _, err := Push(t.Context(), p.db, opts); err == nil || !strings.Contains(err.Error(), "NOT VALID") {
		t.Fatal(err)
	}
	p.check("false", "SELECT convalidated::text FROM pg_constraint WHERE conrelid='tree_node'::regclass AND conname='valid_id'")
}

func TestPostgresPushPreservesUnsupportedChecks(t *testing.T) {
	p := openPostgresPushDB(t)
	const keep = `model RunState { id Int @id }`
	const base = keep + `
model Entry {
 id Int @id
 parentId Int? @map("parent_id")
 extra Int?
 @@map("entry")
}`
	p.push(base, false)
	p.exec("ALTER TABLE entry ADD CONSTRAINT manual CHECK (parent_id > 0) NOT VALID")
	// Dropping an independent column is still allowed after review.
	after := strings.Replace(base, "extra Int?", "", 1)
	result := p.push(after, true)
	if !strings.Contains(strings.Join(result.Warnings, " "), "entry.manual") {
		t.Fatal(result.Warnings)
	}
	for _, target := range []string{keep, strings.Replace(after, `parentId Int? @map("parent_id")`, "", 1)} {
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

type failedCheckProbe struct {
	stubRunner
	statements []string
	code       string
}

func (p *failedCheckProbe) ExecContext(_ context.Context, stmt string, _ ...any) (sql.Result, error) {
	p.statements = append(p.statements, stmt)
	if strings.HasPrefix(stmt, "CREATE TEMP TABLE") {
		return nil, &pgconn.PgError{Code: p.code}
	}
	return stubResult{}, nil
}

func TestPostgresSingleCheckProbeFailure(t *testing.T) {
	probe := &failedCheckProbe{code: "42703"}
	if err := probeChecks(t.Context(), probe, "items", nil, map[string]string{"positive": "new_column > 0"}); err != nil {
		t.Fatal(err)
	}
	got := probe.statements
	if len(got) != 4 || got[0] != "SAVEPOINT gco_check_probe" || !strings.HasPrefix(got[1], "CREATE TEMP TABLE") ||
		got[2] != "ROLLBACK TO SAVEPOINT gco_check_probe" || got[3] != "RELEASE SAVEPOINT gco_check_probe" {
		t.Fatalf("unexpected probe statements: %v", got)
	}
}

func TestPostgresSingleCheckProbeSetupError(t *testing.T) {
	for _, code := range []string{"42P01", "42501", "25006", "57014"} {
		probe := &failedCheckProbe{code: code}
		if err := probeChecks(t.Context(), probe, "items", nil, map[string]string{"positive": "id > 0"}); err == nil || !strings.Contains(err.Error(), code) {
			t.Errorf("SQLSTATE %s: %v", code, err)
		}
	}
}

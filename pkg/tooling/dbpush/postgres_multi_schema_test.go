package dbpush

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/arsfy/gcorm/testdata/multischema"
)

func TestPostgresPushMultiSchemaRoundTrip(t *testing.T) {
	for _, existing := range []bool{false, true} {
		label := "empty"
		if existing {
			label = "existing"
		}
		t.Run(label, func(t *testing.T) {
			p := openPostgresPushDB(t)
			ns := p.base + "_aux"
			files := multischema.Project(t, p.base)
			path := multischema.Write(t, files)
			opts := Options{SchemaFS: files, DatabaseURL: p.dsn, DryRun: true}
			args := []string{"--url", p.dsn, "--schema", path}
			push := func() *Result {
				t.Helper()
				r, err := Push(t.Context(), p.db, opts)
				if err != nil {
					t.Fatal(err)
				}
				if len(r.PlannedSeeds) != 1 || r.PlannedSeeds[0].ID != "InitRevision" || strings.Contains(fmt.Sprint(r), "VALUES (true, 0)") {
					t.Fatal(r)
				}
				return r
			}
			var objects string
			if existing {
				p.exec(multischema.Existing(p.base))
				objects = p.catalogObjects()
				if _, err := Push(t.Context(), p.db, opts); err == nil || !strings.Contains(err.Error(), "adopt") {
					t.Fatalf("expected adoption requirement, got %v", err)
				}
				opts.AdoptFunctions = []string{"PutRow", "LogScan", "AuditChange"}
				opts.AdoptTriggers = []string{"SourceA.audit_a", "SourceB.audit_b", "SourceC.audit_c"}
				for _, name := range opts.AdoptFunctions {
					args = append(args, "--adopt-function", name)
				}
				for _, name := range opts.AdoptTriggers {
					args = append(args, "--adopt-trigger", name)
				}
			}
			preview := push()
			if len(preview.AppliedSeeds)+len(preview.AppliedAdoptions)+len(preview.AppliedIndexOwnership) != 0 {
				t.Fatal(preview)
			}
			if len(preview.PlannedIndexOwnership) != 1 || preview.PlannedIndexOwnership[0].String() != "protect "+ns+".sample.by_total" {
				t.Fatal(preview.PlannedIndexOwnership)
			}
			if err := Run(append(args, "--dry-run")); err != nil {
				t.Fatal(err)
			}
			p.check("true", `SELECT to_regclass('__gco_objects') IS NULL AND to_regclass('__gco_schema_pushes') IS NULL AND to_regclass('__gco_unmanaged_indexes') IS NULL`)
			if existing {
				if !preview.Noop || len(preview.PlannedAdoptions) != 6 || len(preview.Statements) != 0 || p.catalogObjects() != objects {
					t.Fatal(preview)
				}
			} else {
				if preview.Noop || len(preview.Warnings) == 0 || !strings.Contains(fmt.Sprint(preview.Warnings), "by_total") {
					t.Fatal(preview)
				}
				p.check("true", "SELECT to_regnamespace($1) IS NULL AND to_regclass('dataset') IS NULL", ns)
			}
			opts.DryRun = false
			result := push()
			if len(result.AppliedSeeds) != 1 || !slices.Equal(preview.Statements, result.AppliedStatements) || !slices.Equal(preview.PlannedAdoptions, result.AppliedAdoptions) || !slices.Equal(preview.PlannedIndexOwnership, result.AppliedIndexOwnership) {
				t.Fatal(preview, result)
			}
			if existing {
				if p.catalogObjects() != objects {
					t.Fatalf("objects or grants changed\n%s\n%s", objects, p.catalogObjects())
				}
				p.check("3", "SELECT count(*) FROM "+ns+".sample")
				p.check("1", "SELECT count(*) FROM "+ns+".audit")
				p.check("99", "SELECT revision FROM "+ns+".run_state")
				p.check("10", "SELECT "+ns+".put_row(7)")
			} else {
				p.check("0", "SELECT revision FROM "+ns+".run_state")
				p.exec("CREATE INDEX by_total ON " + ns + ".sample(total)")
				p.exec("INSERT INTO dataset VALUES(7)")
			}
			p.check("6", "SELECT count(*) FROM __gco_objects")
			p.check("true", "SELECT to_regclass('__gco_seeds') IS NULL")
			p.check("2", "SELECT count(*) FROM pg_indexes WHERE schemaname IN ($1,$2) AND indexname='by_total'", p.base, ns)
			objects = p.catalogObjects()
			opts.AdoptFunctions, opts.AdoptTriggers = nil, nil
			for range 2 {
				r := push()
				if !r.Noop || r.ChangeCount != 0 || len(r.Statements)+len(r.AppliedAdoptions)+len(r.AppliedIndexOwnership) != 0 || len(r.AppliedSeeds) != 1 {
					t.Fatal(r)
				}
			}
			if err := Run(args); err != nil {
				t.Fatal(err)
			}
			if p.catalogObjects() != objects {
				t.Fatal("repeat Push changed catalog objects")
			}
			p.exec("INSERT INTO source_a(a_key,payload) VALUES (101,'hello')")
			p.check("source_a:101:INSERT", "SELECT source_table||':'||source_id||':'||op FROM "+ns+".audit WHERE source_id=101")
			p.exec("SELECT " + ns + ".put_row(7,42)")
			p.exec("SELECT " + ns + ".put_row(7,42)")
			p.check("1", "SELECT count(*) FROM "+ns+".import_row")
			p.exec("SELECT " + ns + ".log_scan(7)")
			p.check("7", "SELECT dataset_id FROM "+ns+".scan_log")
		})
	}
}

// Compare OIDs and ACLs of all application relations, functions, triggers
// and constraints. Exclude gcorm's own bookkeeping tables and indexes.
func (p *postgresPushDB) catalogObjects() string {
	p.t.Helper()
	const stmt = `WITH ns AS (SELECT oid FROM pg_namespace WHERE nspname IN ($1,$2)),
 rel AS (SELECT oid,relacl FROM pg_class WHERE relnamespace IN (SELECT oid FROM ns) AND NOT starts_with(relname,'__gco_'))
 SELECT string_agg(info,',' ORDER BY info) FROM (
 SELECT 'r'||oid||':'||coalesce(relacl::text,'') AS info FROM rel
 UNION ALL SELECT 'p'||oid||':'||coalesce(proacl::text,'') FROM pg_proc WHERE pronamespace IN (SELECT oid FROM ns)
 UNION ALL SELECT 't'||oid FROM pg_trigger WHERE tgrelid IN (SELECT oid FROM rel)
 UNION ALL SELECT 'c'||oid FROM pg_constraint WHERE conrelid IN (SELECT oid FROM rel)
 ) objects`
	var text string
	if err := p.db.QueryRow(stmt, p.base, p.base+"_aux").Scan(&text); err != nil {
		p.t.Fatal(err)
	}
	return text
}

func TestPostgresPushMultiSchemaEdits(t *testing.T) {
	p := openPostgresPushDB(t)
	files := multischema.Project(t, p.base)
	opts := Options{SchemaFS: files, DatabaseURL: p.dsn}
	if _, err := Push(t.Context(), p.db, opts); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		file, old, new, ddl string
		changes             int
		review              bool
	}{
		{"main.gcorm", "kind = 'primary'", "kind = 'secondary'", "CREATE UNIQUE INDEX", 2, true},
		{"functions/put_row.sql", "p_slot, p_key", "p_slot + 1, p_key", "CREATE OR REPLACE FUNCTION", 1, false},
		{"main.gcorm", "@identity(Always)", "@identity(ByDefault)", "SET GENERATED BY DEFAULT", 1, true},
		{"main.gcorm", `args: ["a_key"]`, `args: ["a_key","extra"]`, "CREATE TRIGGER", 2, true},
		{"main.gcorm", `'plain', 'binary'`, `'plain', 'binary', 'json'`, "ADD CONSTRAINT", 2, true},
	} {
		t.Run(tc.ddl, func(t *testing.T) {
			f := files[tc.file]
			f.Data = bytes.Replace(f.Data, []byte(tc.old), []byte(tc.new), 1)
			opts.AllowDestructive = false
			if tc.review {
				if _, err := Push(t.Context(), p.db, opts); err == nil {
					t.Fatal("unapproved change accepted")
				}
				opts.AllowDestructive = true
			}
			r, err := Push(t.Context(), p.db, opts)
			if err != nil || r.ChangeCount != tc.changes || !strings.Contains(strings.Join(r.Statements, "\n"), tc.ddl) {
				t.Fatal(r, err)
			}
			r, err = Push(t.Context(), p.db, opts)
			if err != nil || !r.Noop {
				t.Fatal(r, err)
			}
		})
	}
}

package pgsql

import (
	"strings"
	"testing"
)

func TestSeedStatements(t *testing.T) {
	src := `-- COMMIT;
/* a /* nested */ ; */
INSERT INTO sample VALUES ($tag$it's ; good$tag$);
WITH delta AS (SELECT 'x;') UPDATE sample SET val = E'foo\'bar;';
DELETE FROM sample WHERE "odd;name" IS NULL; -- end`
	stmts, err := SeedStatements(src)
	if err != nil || len(stmts) != 3 || !strings.Contains(stmts[0], "it's ; good") {
		t.Fatal(stmts, err)
	}
	for _, s := range []string{"/* nothing */", "CREATE TABLE a(id int);", "SELECT 1", "INSERT INTO x VALUES (1); /* outer /* x */ */ COMMIT;", "ROLLBACK", "BEGIN;", "INSERT INTO x VALUES ('x'); END;", "COPY t FROM STDIN;", "WITH a AS (SELECT 1) SELECT 1", "UPDATE x SET a='", "DO $$BEGIN END;$$;"} {
		if _, err := SeedStatements(s); err == nil {
			t.Errorf("accepted %q", s)
		}
	}
}

func TestSeedCommandAfterCTEs(t *testing.T) {
	for _, name := range []string{"insert", "update", "delete", "merge", "values"} {
		prefix := "WITH " + name + " AS (SELECT 1) "
		if _, err := SeedStatements(prefix + "SELECT * FROM " + name); err == nil {
			t.Errorf("accepted SELECT after CTE %s", name)
		}
		if _, err := SeedStatements(prefix + "INSERT INTO t SELECT * FROM " + name); err != nil {
			t.Errorf("rejected INSERT after CTE %s: %v", name, err)
		}
	}
	for _, prefix := range []string{
		`WITH values(a) AS NOT MATERIALIZED (SELECT 1), "delete" AS MATERIALIZED (SELECT (2)) `,
		`WITH RECURSIVE update(id) AS (SELECT 1) SEARCH DEPTH FIRST BY id SET insert CYCLE id SET merge TO true DEFAULT false USING delete `,
		`WITH RECURSIVE t AS (SELECT 1) CYCLE id, value SET update USING insert, values AS (SELECT 2) `,
	} {
		if _, err := SeedStatements(prefix + "SELECT 1"); err == nil {
			t.Errorf("accepted SELECT after %s", prefix)
		}
		if _, err := SeedStatements(prefix + "DELETE FROM t"); err != nil {
			t.Errorf("%s: %v", prefix, err)
		}
	}
}

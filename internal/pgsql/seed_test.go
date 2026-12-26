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

package dbpush

import (
	"slices"
	"testing"
)

// COLUMN_TYPE uses catalog escaping independently of the session SQL parser.
func TestPushMySQLEnumCatalogEscaping(t *testing.T) {
	db, _ := openTestMySQLPushDB(t)
	conn := mysqlPushConn(t, db)
	ctx := t.Context()
	for _, stmt := range []string{"SET SESSION sql_mode='NO_BACKSLASH_ESCAPES'", `CREATE TABLE items(role ENUM('a\b','c\\d','e''s'))`} {
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	for _, mode := range []string{"NO_BACKSLASH_ESCAPES", "STRICT_TRANS_TABLES"} {
		if _, err := conn.ExecContext(ctx, "SET SESSION sql_mode=?", mode); err != nil {
			t.Fatal(err)
		}
		var typ string
		if err := conn.QueryRowContext(ctx, "SELECT column_type FROM information_schema.columns WHERE table_schema=database() AND table_name='items' AND column_name='role'").Scan(&typ); err != nil {
			t.Fatal(err)
		}
		if got := parseMySQLEnumValues(typ); !slices.Equal(got, []string{`a\b`, `c\\d`, "e's"}) {
			t.Fatalf("%s: %q => %q", mode, typ, got)
		}
	}
}

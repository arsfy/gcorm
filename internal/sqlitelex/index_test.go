package sqlitelex

import "testing"

func TestPredicates(t *testing.T) {
	for _, expr := range []string{"[weird;name] = 'it''s;here'", "`x;)` IN ('a','b')", "qty/2 - 1 >= 0", `"name)" = '--'`} {
		if err := CheckPredicate(expr); err != nil {
			t.Error(err)
		}
		ddl := `CREATE UNIQUE INDEX [a WHERE;] ON items ("foo)", id) /* WHERE */ WhErE ` + expr + ";"
		if got := IndexPredicate(ddl); got != expr {
			t.Errorf("extracted %q, want %q", got, expr)
		}
	}
	for _, expr := range []string{"a; END", "a /* comment */", "id --", "x=$tag$; SELECT 1; $tag$", "a=')", "[x", "x)", "(a", "x\x00"} {
		if err := CheckPredicate(expr); err == nil {
			t.Errorf("accepted %q", expr)
		}
	}
}

func TestSQLiteWhereBoundary(t *testing.T) {
	const prefix = "CREATE INDEX ix ON t(value)"
	for _, tail := range []string{" WHERE_X > 0", " WHERE1", " WHERE$var", " WHERE变量"} {
		if got := IndexPredicate(prefix + tail); got != "" {
			t.Fatalf("%q: %q", tail, got)
		}
	}
	if got := IndexPredicate(prefix + "\u2003WHERE\u00a0(value > 1);"); got != "(value > 1)" {
		t.Fatal(got)
	}
	for _, expr := range []string{"'a\x00b'", "[x\x00]", "\"x\x00\"", "`x\x00`"} {
		if err := CheckPredicate(expr); err == nil {
			t.Errorf("accepted %q", expr)
		}
	}
}

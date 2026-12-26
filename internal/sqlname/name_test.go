package sqlname

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestSnakeCase(t *testing.T) {
	for input, want := range map[string]string{
		"": "", "chapter_id": "chapter_id", "chapterID": "chapter_i_d",
		"Id": "id", "myÉvent": "my_évent", "数量Total": "数量_total", "ÜserID": "üser_i_d",
	} {
		if got := SnakeCase(input); got != want {
			t.Errorf("SnakeCase(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestIndexIdentifierLimits(t *testing.T) {
	table := strings.Repeat("项", 19)
	cols := []string{"owner_id", "book_id"}
	full := "uq_" + table + "_owner_id_book_id"
	pg := Index("postgresql", table, cols, true)
	if len(pg) > MaxIdentifierBytes || !utf8.ValidString(pg) || pg != Index("", table, cols, true) {
		t.Fatal(pg)
	}
	if pg == Index("postgresql", table, []string{"owner_id", "bid"}, true) {
		t.Fatal("lost the distinct suffix")
	}
	if got := PrimaryKey(table + "测试"); got != table+"_pkey" {
		t.Fatal(got)
	}
	for _, provider := range []string{"mysql", "sqlite"} {
		if got := Index(provider, table, cols, true); got != full {
			t.Errorf("%s: %q", provider, got)
		}
	}
	if got := Index("postgresql", "items", cols, false); got != "idx_items_owner_id_book_id" {
		t.Fatal(got)
	}
}

func TestInternalTableScope(t *testing.T) {
	for _, provider := range []string{"", "postgresql", "mysql", "sqlite"} {
		for _, name := range []string{MigrationsTable, PushesTable} {
			if !IsInternalTable(provider, name) {
				t.Errorf("%s missed %s", provider, name)
			}
			if IsInternalTable(provider, strings.ToUpper(name)) != (provider == "sqlite") {
				t.Errorf("%s case folding for %s", provider, name)
			}
		}
		for _, name := range []string{SeedTable, ObjectRegistry, IndexRegistry} {
			if IsInternalTable(provider, name) != (provider == "" || provider == "postgresql") {
				t.Errorf("%s unexpected metadata scope for %s", provider, name)
			}
		}
		if IsInternalTable(provider, "__gco_orders") {
			t.Error("matched unrelated table name")
		}
	}
}

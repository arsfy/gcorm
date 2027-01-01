package sqlbuilder

import (
	"reflect"
	"strings"
	"testing"
)

func TestBuilderInlineBufAndArgsSpillBoundaries(t *testing.T) {
	// Test exact boundaries around inlineBuf (192 bytes) and inlineArgs (8 args).
	for _, nCols := range []int{1, 5, 8, 9, 15, 30, 80} {
		cols := make([]string, nCols)
		vals := make([]any, nCols)
		for i := 0; i < nCols; i++ {
			cols[i] = "column_name_long_" + string(rune('a'+(i%26)))
			vals[i] = i + 1
		}

		b := New("postgresql").Insert("wide_table").Columns(cols...).Values(vals...)
		q1, args1 := b.Build()
		if err := b.Err(); err != nil {
			t.Fatalf("nCols=%d: unexpected Err() = %v", nCols, err)
		}
		if len(args1) != nCols {
			t.Fatalf("nCols=%d: len(args) = %d, want %d", nCols, len(args1), nCols)
		}
		if !strings.Contains(q1, "$1") || !strings.Contains(q1, "$"+itoa(nCols)) {
			t.Fatalf("nCols=%d: missing expected placeholders in %q", nCols, q1)
		}

		// Mutate returned args and call Build() again to verify immutability.
		args1[0] = "mutated"
		q2, args2 := b.Build()
		if q1 != q2 {
			t.Fatalf("nCols=%d: repeated Build() SQL changed:\n1: %q\n2: %q", nCols, q1, q2)
		}
		if args2[0] != 1 {
			t.Fatalf("nCols=%d: mutating returned args corrupted builder: got %v, want 1", nCols, args2[0])
		}
	}
}

func TestBuilderSpillOnSingleByteAndExact192(t *testing.T) {
	// Construct a SELECT statement whose length before ")" or space is exactly 192.
	pad := strings.Repeat("a", 180)
	b := New("postgresql").Select(pad).From("tbl").Limit(10).Offset(20).Returning("id")
	q, args := b.Build()
	if len(args) != 0 {
		t.Fatalf("expected 0 args, got %d", len(args))
	}
	want := "SELECT " + pad + " FROM tbl LIMIT 10 OFFSET 20 RETURNING id"
	if q != want {
		t.Fatalf("got %q\nwant %q", q, want)
	}
}

func TestBuilderAppendArgSpillBoundary(t *testing.T) {
	// Hit exact 8 -> 9 transition via Set() (appendArg) and Where() (appendArgs).
	b := New("postgresql").Update("items")
	for i := 1; i <= 10; i++ {
		b.Set("c"+itoa(i), i)
	}
	b.Where("id = ? AND tenant = ?", 100, "t1")
	q, args := b.Build()
	if err := b.Err(); err != nil {
		t.Fatalf("unexpected Err() = %v", err)
	}
	if !strings.Contains(q, "c8 = $8, c9 = $9, c10 = $10 WHERE id = $11 AND tenant = $12") {
		t.Fatalf("unexpected SQL: %q", q)
	}
	wantArgs := []any{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 100, "t1"}
	if !reflect.DeepEqual(args, wantArgs) {
		t.Fatalf("args = %#v, want %#v", args, wantArgs)
	}
}

func TestBuilderZeroValueWorks(t *testing.T) {
	var b Builder
	q, args := b.Select("id").From("users").Where("id = ?", 42).Limit(1).Build()
	if q != "SELECT id FROM users WHERE id = ? LIMIT 1" {
		t.Fatalf("got %q", q)
	}
	if !reflect.DeepEqual(args, []any{42}) {
		t.Fatalf("args = %#v", args)
	}
}

func TestPostgresQuestionOperatorAfterCommentOrStrings(t *testing.T) {
	tests := []struct {
		name    string
		cond    string
		args    []any
		wantSQL string
		wantErr bool
	}{
		{
			name:    "line comment ending with equals before jsonb ?",
			cond:    "data -- comment =\n? 'key'",
			args:    nil,
			wantSQL: "SELECT * FROM t WHERE data -- comment =\n? 'key'",
		},
		{
			name:    "line comment ending with lparen before jsonb ?|",
			cond:    "data -- comment (\n?| ARRAY['a','b']",
			args:    nil,
			wantSQL: "SELECT * FROM t WHERE data -- comment (\n?| ARRAY['a','b']",
		},
		{
			name:    "block comment ending with equals before jsonb ?",
			cond:    "data /* = */ ? 'key'",
			args:    nil,
			wantSQL: "SELECT * FROM t WHERE data /* = */ ? 'key'",
		},
		{
			name:    "placeholder after equals and newline",
			cond:    "a =\n?",
			args:    []any{1},
			wantSQL: "SELECT * FROM t WHERE a =\n$1",
		},
		{
			name:    "placeholder after arithmetic operators",
			cond:    "a + ? > b * ?",
			args:    []any{1, 2},
			wantSQL: "SELECT * FROM t WHERE a + $1 > b * $2",
		},
		{
			name:    "jsonb ? followed by AND placeholder",
			cond:    "meta ? 'k' AND active = ? AND tags ?& ARRAY['x']",
			args:    []any{true},
			wantSQL: "SELECT * FROM t WHERE meta ? 'k' AND active = $1 AND tags ?& ARRAY['x']",
		},
		{
			name:    "quoted identifier ending in equals before jsonb ?",
			cond:    `"col=" ? 'key'`,
			args:    nil,
			wantSQL: `SELECT * FROM t WHERE "col=" ? 'key'`,
		},
		{
			name:    "prefix operator @? preserved",
			cond:    "doc @? '$.a'",
			args:    nil,
			wantSQL: "SELECT * FROM t WHERE doc @? '$.a'",
		},
		{
			name:    "leading placeholder at start of condition",
			cond:    "? = id",
			args:    []any{7},
			wantSQL: "SELECT * FROM t WHERE $1 = id",
		},
		{
			name:    "placeholder mismatch after line comment",
			cond:    "a = ? -- ? in comment\nAND b = ?",
			args:    []any{1},
			wantSQL: "SELECT * FROM t WHERE a = $1 -- ? in comment\nAND b = ?",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := New("postgresql").Select("*").From("t").Where(tt.cond, tt.args...)
			q, args := b.Build()
			if tt.wantErr {
				if b.Err() == nil {
					t.Fatalf("expected Err() != nil for %q", tt.cond)
				}
			} else if b.Err() != nil {
				t.Fatalf("unexpected Err() = %v for %q", b.Err(), tt.cond)
			}
			if q != tt.wantSQL {
				t.Fatalf("SQL =\n%q\nwant\n%q", q, tt.wantSQL)
			}
			if len(args) != len(tt.args) {
				t.Fatalf("len(args) = %d, want %d", len(args), len(tt.args))
			}
		})
	}
}

func TestGroupConditionPrefixes(t *testing.T) {
	for _, dialect := range []string{"postgresql", "mysql", "sqlite"} {
		t.Run(dialect, func(t *testing.T) {
			b := New(dialect).Select("id").From("items").WhereGroup(func(g *Builder) {
				g.Or("a = ?", 1).Where("b = ?", 2).Where("c = ?", 3)
				g.OrGroup(func(sub *Builder) {
					sub.And("d = ?", 4).WhereIn("e", 5, 6)
				})
				g.WhereGroup(func(sub *Builder) {
					sub.OrGroup(func(inner *Builder) { inner.AndNotIn("f", 7) }).Or("g = ?", 8)
				})
			}).And("h = ?", 9)
			want := "SELECT id FROM items WHERE (a = ? AND b = ? AND c = ? OR (d = ? AND e IN (?, ?)) AND ((f NOT IN (?)) OR g = ?)) AND h = ?"
			if dialect == "postgresql" {
				want = "SELECT id FROM items WHERE (a = $1 AND b = $2 AND c = $3 OR (d = $4 AND e IN ($5, $6)) AND ((f NOT IN ($7)) OR g = $8)) AND h = $9"
			}
			q, args := b.Build()
			if b.Err() != nil || q != want || !reflect.DeepEqual(args, []any{1, 2, 3, 4, 5, 6, 7, 8, 9}) {
				t.Fatalf("got %q, args %v, err %v, want %q", q, args, b.Err(), want)
			}
		})
	}
}

func TestBuilderUpsertAndGroupEdgeCases(t *testing.T) {
	// PostgreSQL OnConflictDoUpdate + >8 args spill across group and HAVING.
	b := New("postgresql").
		Insert("users").
		Columns("id", "email", "name").
		Values("u1", "a@b.com", "Alice").
		OnConflictDoUpdate([]string{"id"}, "email = ?, name = ?", "a2@b.com", "Alice2").
		Returning("id", "email")
	q, args := b.Build()
	if err := b.Err(); err != nil {
		t.Fatalf("Err() = %v", err)
	}
	wantQ := "INSERT INTO users (id, email, name) VALUES ($1, $2, $3) ON CONFLICT (id) DO UPDATE SET email = $4, name = $5 RETURNING id, email"
	if q != wantQ {
		t.Fatalf("got %q\nwant %q", q, wantQ)
	}
	if !reflect.DeepEqual(args, []any{"u1", "a@b.com", "Alice", "a2@b.com", "Alice2"}) {
		t.Fatalf("args = %#v", args)
	}

	// MySQL OnDuplicateKeyUpdate + hash comment inside condition.
	bm := New("mysql").
		Insert("users").
		Columns("id", "name").
		Values("u1", "Alice").
		OnDuplicateKeyUpdate("name = ? # ? comment", "Bob")
	qm, argsm := bm.Build()
	if err := bm.Err(); err != nil {
		t.Fatalf("mysql Err() = %v", err)
	}
	if qm != "INSERT INTO users (id, name) VALUES (?, ?) ON DUPLICATE KEY UPDATE name = ? # ? comment" {
		t.Fatalf("mysql got %q", qm)
	}
	if !reflect.DeepEqual(argsm, []any{"u1", "Alice", "Bob"}) {
		t.Fatalf("mysql args = %#v", argsm)
	}

	// Empty WhereGroup is a no-op; nested AndGroup/OrGroup numbers placeholders accurately.
	bg := New("postgresql").
		Select("id").
		From("events").
		WhereGroup(func(sub *Builder) {}).
		WhereIn("status", "a", "b", "c").
		AndNotIn("kind").
		OrGroup(func(sub *Builder) {
			sub.Where("x = ?", 1).And("y = ?", 2)
		}).
		GroupBy("id").
		Having("COUNT(*) > ?", 5).
		Limit(0).
		Offset(0)
	qg, argsg := bg.Build()
	if err := bg.Err(); err != nil {
		t.Fatalf("group Err() = %v", err)
	}
	wantG := "SELECT id FROM events WHERE status IN ($1, $2, $3) AND 1 = 1 OR (x = $4 AND y = $5) GROUP BY id HAVING COUNT(*) > $6 LIMIT 0 OFFSET 0"
	if qg != wantG {
		t.Fatalf("got %q\nwant %q", qg, wantG)
	}
	if !reflect.DeepEqual(argsg, []any{"a", "b", "c", 1, 2, 5}) {
		t.Fatalf("args = %#v", argsg)
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

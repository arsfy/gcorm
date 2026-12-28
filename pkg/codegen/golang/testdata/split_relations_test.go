package client

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"testing"

	"example.com/gentest/gen/query"
	_ "github.com/jackc/pgx/v5/stdlib"
	_ "modernc.org/sqlite"
)

func TestTextKeys(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err = db.Exec("CREATE TABLE owners(id INT PRIMARY KEY, code TEXT UNIQUE COLLATE NOCASE); CREATE TABLE children(id INT PRIMARY KEY, code TEXT COLLATE NOCASE); INSERT INTO owners VALUES (1,'Alpha'); INSERT INTO children VALUES (1,'ALPHA'),(2,'alpha'),(3,NULL)"); err != nil {
		t.Fatal(err)
	}
	calls := 0
	c := New(db, WithSQLObserver(func(context.Context, string) { calls++ }))
	ctx := t.Context()
	rows, err := c.Child.Query().OrderBy(query.Child.Id.Asc()).WithOwner(c.Owner.Query().Include(query.Owner.Children.Fetch())).Do(ctx)
	if err != nil || len(rows) != 3 || calls != 3 {
		t.Fatal(rows, err, calls)
	}
	for _, r := range rows[:2] {
		if r.Owner == nil || r.Owner.Id != 1 || len(r.Owner.Children) != 2 {
			t.Fatal(r)
		}
	}
	if rows[2].Owner != nil {
		t.Fatal(rows[2])
	}
	counts, err := c.Child.CountOwner(ctx, rows)
	if err != nil || len(counts) != 3 || counts[0] != 1 || counts[1] != 1 || counts[2] != 0 || calls != 4 {
		t.Fatal(counts, err, calls)
	}
}

type jsonProbe struct {
	querier
	missing          bool
	packed, fallback int
}

func (p *jsonProbe) QueryContext(ctx context.Context, s string, args ...any) (*sql.Rows, error) {
	if strings.Contains(s, "json_each(") {
		p.packed++
		if p.missing {
			return nil, fmt.Errorf("SQL logic error: no such table: json_each (1)")
		}
	} else if strings.Contains(s, "VALUES ") {
		p.fallback++
	}
	return p.querier.QueryContext(ctx, s, args...)
}

func TestSQLiteKeyPacking(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec("CREATE TABLE owners(id INT PRIMARY KEY, code TEXT UNIQUE COLLATE NOCASE); CREATE TABLE children(id INT PRIMARY KEY, code TEXT COLLATE NOCASE); CREATE INDEX child_code ON children(code)"); err != nil {
		t.Fatal(err)
	}
	keys := make([]string, 32)
	for i := range keys {
		keys[i] = fmt.Sprintf("A%d 雪\"\\\n", i)
		if _, err := db.Exec("INSERT INTO owners VALUES (?,?)", i, keys[i]); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec("INSERT INTO children VALUES (?,?)", i, strings.ToLower(keys[i])); err != nil {
			t.Fatal(err)
		}
	}
	ctx := t.Context()
	for _, missing := range []bool{false, true} {
		c := New(db)
		probe := &jsonProbe{querier: c.executor, missing: missing}
		c.executor = probe
		owners, err := c.Owner.Query().Include(query.Owner.Children.Fetch()).Do(ctx)
		if err != nil || len(owners) != len(keys) {
			t.Fatal(err, len(owners))
		}
		counts, err := c.Owner.CountChildren(ctx, owners)
		if err != nil || len(counts) != len(keys) {
			t.Fatal(err, len(counts))
		}
		for i, owner := range owners {
			if len(owner.Children) != 1 || owner.Children[0].Id != owner.Id || counts[i] != 1 {
				t.Fatal(owner, counts[i])
			}
		}
		if probe.packed != 2 || missing && probe.fallback != 2 || !missing && probe.fallback != 0 {
			t.Fatal(missing, probe.packed, probe.fallback)
		}
	}
	for _, s := range []string{"a\x00b", "\xff"} {
		keys[0] = s
		if sqliteKeys(keys) != nil {
			t.Fatal("lossy JSON conversion")
		}
	}
}

func TestPostgresTextArray(t *testing.T) {
	dsn := os.Getenv("GCO_TEST_POSTGRES_URL")
	if dsn == "" {
		t.Skip("no test database configured")
	}
	for _, typ := range []string{"VARCHAR(64)", "UUID", "CHAR(36)"} {
		t.Run(typ, func(t *testing.T) {
			db, err := sql.Open("pgx", dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			db.SetMaxOpenConns(1)
			for _, s := range []string{
				"CREATE TEMPORARY TABLE owners(id INT PRIMARY KEY, code " + typ + " UNIQUE)",
				"CREATE TEMPORARY TABLE children(id INT PRIMARY KEY, code " + typ + ")",
			} {
				if _, err := db.Exec(s); err != nil {
					t.Fatal(err)
				}
			}
			ctx := t.Context()
			keys := []string{"", "NULL", "a,b", "a\"\\{b}", "雪\n ", "key') --", " leading", "end\\"}
			if typ == "UUID" {
				keys = []string{"b794f9bc-14e2-463b-83fc-1c8441797a6e"}
			}
			for i, key := range keys {
				if _, err := db.Exec("INSERT INTO owners VALUES ($1,$2)", i, key); err != nil {
					t.Fatal(err)
				}
				if _, err := db.Exec("INSERT INTO children VALUES ($1,$2),($3,$2)", i, key, i+100); err != nil {
					t.Fatal(err)
				}
			}
			var calls []string
			c := New(db, WithDialect("postgresql"), WithSQLObserver(func(_ context.Context, s string) { calls = append(calls, s) }))
			child := c.Child.Query().Where(query.Child.Id.Gt(-1)).OrderBy(query.Child.Id.Desc()).Take(1)
			owners, err := c.Owner.Query().WithChildren(child, query.ChildIdColumn).Do(ctx)
			if err != nil || len(owners) != len(keys) || len(calls) != 2 || !strings.Contains(calls[1], "WITH ORDINALITY") || !strings.Contains(calls[1], "ANY($2)") || !strings.Contains(calls[1], "$2") || strings.Contains(calls[1], "key')") {
				t.Fatal(err, len(owners), calls)
			}
			for i, owner := range owners {
				if len(owner.Children) != 1 || owner.Children[0].Id != 100+owner.Id {
					t.Fatal(owner)
				}
				// The database treats the altered key as equivalent.
				switch typ {
				case "UUID":
					owners[i].Code = strings.ToUpper(owner.Code)
				case "CHAR(36)":
					owners[i].Code = strings.TrimRight(owner.Code, " ")
				}
			}
			counts, err := c.Owner.CountChildren(ctx, owners, query.Child.Id.Gt(-1))
			if err != nil || len(counts) != len(keys) || len(calls) != 3 {
				t.Fatal(err, counts, calls)
			}
			for _, n := range counts {
				if n != 2 {
					t.Fatal(counts)
				}
			}
		})
	}
}

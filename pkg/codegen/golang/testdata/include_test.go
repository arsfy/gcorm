package client

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"testing"

	_ "github.com/go-sql-driver/mysql"
	_ "github.com/jackc/pgx/v5/stdlib"
	_ "modernc.org/sqlite"

	"example.com/gentest/gen/query"
)

// Count statements at the generated client's SQL boundary, including single-row reads.
type readLog struct {
	querier
	queries []string
	args    [][]any
}

func (l *readLog) QueryContext(ctx context.Context, s string, args ...any) (*sql.Rows, error) {
	l.queries = append(l.queries, s)
	l.args = append(l.args, args)
	return l.querier.QueryContext(ctx, s, args...)
}

func (l *readLog) QueryRowContext(ctx context.Context, s string, args ...any) *sql.Row {
	l.queries = append(l.queries, s)
	l.args = append(l.args, args)
	return l.querier.QueryRowContext(ctx, s, args...)
}

func (l *readLog) check(t *testing.T, keys ...int) {
	t.Helper()
	if len(l.queries) != 1+len(keys) {
		t.Fatalf("got %d reads, want %d: %v", len(l.queries), 1+len(keys), l.queries)
	}
	for i, n := range keys {
		if len(l.args[i+1]) != n || !strings.Contains(strings.ToUpper(l.queries[i+1]), " IN ") {
			t.Errorf("want IN with %d keys, got %s with %d arguments", n, l.queries[i+1], len(l.args[i+1]))
		}
	}
	l.queries = nil
	l.args = nil
}

func TestIncludeQueryCount(t *testing.T) {
	for _, tc := range []struct{ dialect, driver, dsn string }{
		{"sqlite", "sqlite", ":memory:"},
		{"postgresql", "pgx", os.Getenv("GCO_TEST_POSTGRES_URL")},
		{"mysql", "mysql", os.Getenv("GCO_TEST_MYSQL_DSN")},
	} {
		t.Run(tc.dialect, func(t *testing.T) {
			if tc.dsn == "" {
				t.Skip("no test database configured")
			}
			db, err := sql.Open(tc.driver, tc.dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			db.SetMaxOpenConns(1) // Keep all temporary tables on one connection.
			seedAuthors(t, db)
			c := New(db, WithDialect(tc.dialect))
			log := &readLog{querier: c.executor}
			c.executor = log
			checkIncludes(t, c, log)
			checkGroupedCounts(t, c, log)
			checkRelations(t, db, tc.dialect)
		})
	}
}

func seedAuthors(t *testing.T, db *sql.DB) {
	t.Helper()
	var authors, posts []string
	for i := 1; i <= 100; i++ {
		authors = append(authors, fmt.Sprintf("(%d)", i))
		// Every fourth author has no posts.
		if i%4 != 0 {
			posts = append(posts, fmt.Sprintf("(%d,%d),(%d,%d)", 2*i-1, i, 2*i, i))
		}
	}
	for _, s := range []string{
		"CREATE TEMPORARY TABLE include_authors (id INT PRIMARY KEY)",
		"CREATE TEMPORARY TABLE include_posts (id INT PRIMARY KEY, author_id INT NOT NULL)",
		"CREATE TEMPORARY TABLE include_profiles (id INT PRIMARY KEY, author_id INT NOT NULL UNIQUE)",
		"INSERT INTO include_authors VALUES " + strings.Join(authors, ","),
		"INSERT INTO include_posts VALUES " + strings.Join(posts, ","),
		"INSERT INTO include_profiles VALUES (11,1),(12,4)",
	} {
		if _, err := db.ExecContext(t.Context(), s); err != nil {
			t.Fatal(err)
		}
	}
}

func checkIncludes(t *testing.T, c *Client, log *readLog) {
	ctx := t.Context()
	page := c.Author.Query().OrderBy(query.Author.Id.Asc()).Include(query.Author.Posts.Fetch())
	for _, n := range []int{1, 10, 100} {
		rows, err := page.Take(n).Do(ctx)
		if err != nil || len(rows) != n {
			t.Fatalf("page %d: got %d authors, err=%v", n, len(rows), err)
		}
		log.check(t, n)
		for i, a := range rows {
			want := 2
			if a.Id%4 == 0 {
				want = 0
			}
			if a.Id != i+1 || len(a.Posts) != want {
				t.Fatalf("author %d: got %+v", i+1, a)
			}
			for _, p := range a.Posts {
				if p.AuthorId != a.Id {
					t.Fatalf("author %d got post %+v", a.Id, p)
				}
			}
		}
	}

	empty, err := page.Where(query.Author.Id.Gt(100)).Do(ctx)
	if err != nil || len(empty) != 0 {
		t.Fatalf("empty page: %v, %v", empty, err)
	}
	log.check(t)

	first, err := page.First(ctx)
	if err != nil || first == nil || first.Id != 1 || len(first.Posts) != 2 {
		t.Fatalf("first with posts: %v, %v", first, err)
	}
	log.check(t, 1)

	count, err := page.Count(ctx)
	if err != nil || count != 100 {
		t.Fatalf("count: %d, %v", count, err)
	}
	log.check(t)

	rows, err := page.Include(query.Author.Profile.Fetch()).Skip(1).Take(3).Do(ctx)
	if err != nil || len(rows) != 3 || rows[0].Id != 2 || rows[0].Profile != nil || len(rows[0].Posts) != 2 ||
		rows[2].Id != 4 || rows[2].Profile == nil || rows[2].Profile.Id != 12 || len(rows[2].Posts) != 0 {
		t.Fatalf("page with two relations: %v, %v", rows, err)
	}
	log.check(t, 3, 3)

	posts, err := c.Post.Query().Include(query.Post.Author.Fetch()).Do(ctx)
	if err != nil || len(posts) != 150 {
		t.Fatalf("got %d posts, err=%v", len(posts), err)
	}
	log.check(t, 75)
	for _, p := range posts {
		if p.Author == nil || p.Author.Id != p.AuthorId {
			t.Fatalf("wrong author for post %+v", p)
		}
	}
}

// Count a page's posts without loading every post or issuing a Count per author.
func checkGroupedCounts(t *testing.T, c *Client, log *readLog) {
	ctx := t.Context()
	authors, err := c.Author.Query().OrderBy(query.Author.Id.Asc()).Take(20).Do(ctx)
	if err != nil || len(authors) != 20 {
		t.Fatalf("got %d authors, err=%v", len(authors), err)
	}
	ids := make([]int, len(authors))
	for i, a := range authors {
		ids[i] = a.Id
	}
	groups, err := c.Post.GroupByWhere(ctx, []string{query.PostAuthorIdColumn},
		[]query.PostWhereClause{query.Post.AuthorId.In(ids...)})
	if err != nil || len(groups) != 15 {
		t.Fatalf("got %d groups, err=%v", len(groups), err)
	}
	log.check(t, len(ids))
	for _, g := range groups {
		if g.Count != 2 {
			t.Errorf("group %v: got count %d, want 2", g.Group, g.Count)
		}
	}
}

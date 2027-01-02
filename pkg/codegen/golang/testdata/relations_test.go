package client

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"

	"example.com/gentest/gen/model"
	"example.com/gentest/gen/query"
)

func checkRelations(t *testing.T, db *sql.DB, dialect string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	var statements []string
	c := New(db, WithDialect(dialect), WithSQLObserver(func(_ context.Context, s string) {
		statements = append(statements, s)
	}))
	check := func(n int) {
		t.Helper()
		if len(statements) != n {
			t.Fatalf("got %d SQL calls, want %d: %v", len(statements), n, statements)
		}
		statements = nil
	}
	// Preserve positional literals and method values from older generated clients.
	var fetch func() query.AuthorIncludeClause = query.Author.Posts.Fetch
	plain := query.AuthorIncludeClause{"posts"}
	people, err := c.Author.FindMany(ctx, plain, fetch(), query.Author.Id.Asc(), query.Author.Take(4))
	if err != nil || len(people) != 4 || len(people[0].Posts) != 2 {
		t.Fatalf("duplicate: %v, %v", people, err)
	}
	check(2)
	counts, err := c.Author.CountPosts(ctx, append(people, people[1]), query.Post.Id.Gt(1))
	if err != nil || !slices.Equal(counts, []int64{1, 2, 2, 0, 2}) || !strings.Contains(statements[0], "GROUP BY") {
		t.Fatalf("counts=%v err=%v", counts, err)
	}
	check(1)
	if counts, err = c.Author.CountPosts(ctx, nil); err != nil || len(counts) != 0 {
		t.Fatal(counts, err)
	}
	check(0)

	child := c.Post.Query().Where(query.Post.Id.Gt(1)).OrderBy(query.Post.Id.Desc()).Take(1)
	page := c.Author.Query().OrderBy(query.Author.Id.Asc()).Take(4)
	got, err := page.WithPosts(child).WithPosts(child).Do(ctx)
	if err != nil || len(got) != 4 {
		t.Fatal(err, len(got))
	}
	for i, a := range got {
		if i == 3 {
			if len(a.Posts) != 0 {
				t.Fatal(a)
			}
			continue
		}
		if len(a.Posts) != 1 || a.Posts[0].Id != 2*a.Id {
			t.Fatalf("wrong top post: %+v", a)
		}
	}
	if !strings.Contains(statements[1], "ROW_NUMBER() OVER (PARTITION BY") {
		t.Fatalf("unbounded: %s", statements[1])
	}
	check(2)
	got, err = page.WithPosts(child.Skip(1)).Do(ctx)
	if err != nil || len(got) != 4 || len(got[0].Posts) != 0 || len(got[1].Posts) != 1 || got[1].Posts[0].Id != 3 {
		t.Fatal(got, err)
	}
	check(2)

	// Nested loads must use the outer transaction even when a child builder
	// was created on the pool. A leaked pool read would block on this one connection.
	err = c.Tx(ctx, func(tx *Client) error {
		rows, err := tx.Post.Query().OrderBy(query.Post.Id.Asc()).Take(6).
			WithAuthor(c.Author.Query().Include(query.Author.Profile.Fetch())).Do(ctx)
		if err != nil {
			return err
		}
		if len(rows) != 6 || rows[0].Author == nil || rows[0].Author.Profile == nil || rows[0].Author.Profile.Id != 11 || rows[2].Author == nil || rows[2].Author.Profile != nil {
			return fmt.Errorf("incorrect nested result: %v", rows)
		}
		rows[0].Author.Id = 99
		rows[0].Author.Profile.Id = 100
		if a := rows[1].Author; a == nil || a.Id != 1 || a.Profile == nil || a.Profile.Id != 11 {
			return fmt.Errorf("shared author or profile after mutation: %+v", a)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	check(3)
	for _, invalid := range []AuthorQueryBuilder{
		page.WithPosts(child).WithPosts(child.Take(3)),
		page.WithPosts(child, "invalid"),
		page.WithPosts(child.Skip(-1)),
		page.WithPosts(child.ForUpdate()),
		page.WithPosts(child.OrderBy(query.PostOrderByClause{Field: "id", Direction: "DESC; DELETE"})),
	} {
		if _, err := invalid.Do(ctx); err == nil {
			t.Fatal("invalid load succeeded")
		}
	}
	statements = nil
	// An empty top-N collection needs only the root query.
	zero, err := page.WithPosts(child.Take(0)).Do(ctx)
	if err != nil || len(zero) != 4 || len(zero[0].Posts) != 0 {
		t.Fatal(zero, err)
	}
	check(1)

	// Observe single-row reads, direct executions and nested transaction control.
	err = c.Tx(ctx, func(tx *Client) error {
		return tx.Tx(ctx, func(inner *Client) error {
			if _, err := inner.Author.FindUnique(ctx, query.Author.Id.Equals(1)); err != nil {
				return err
			}
			_, err := inner.RawExec(ctx, "UPDATE include_posts SET author_id=author_id WHERE id=1")
			return err
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	check(4)
	if dialect == "mysql" {
		post, err := c.Post.UpsertOne(ctx, query.Post.Id.Equals(1),
			[]query.PostSetClause{query.Post.Id.Set(1), query.Post.AuthorId.Set(1)},
			[]query.PostSetClause{query.Post.AuthorId.Set(1)})
		if err != nil || post == nil || post.AuthorId != 1 {
			t.Fatal(post, err)
		}
		if len(statements) != 3 || !strings.Contains(statements[0], "FOR UPDATE") || !strings.HasPrefix(statements[1], "UPDATE") || !strings.HasPrefix(statements[2], "SELECT") {
			t.Fatal(statements)
		}
		check(3)
	}
	checkComposite(t, db, c, dialect)
	if dialect == "mysql" {
		checkMySQLRelationBatches(t, db)
	}
	// Leave one parameter for the filter and force a second IN batch.
	many := make([]model.Author, c.maxBindParams())
	for i := range many {
		many[i].Id = i + 1
	}
	many[len(many)-1].Id = 1
	many[0].Id = len(many)
	statements = nil
	counts, err = c.Author.CountPosts(ctx, many, query.Post.Id.Gt(0))
	if err != nil || len(counts) != len(many) || counts[0] != 0 || counts[1] != 2 || counts[len(many)-1] != 2 {
		t.Fatalf("batched count: len=%d err=%v", len(counts), err)
	}
	check(2)
}

func checkComposite(t *testing.T, db *sql.DB, c *Client, dialect string) {
	ctx := t.Context()
	typ := "VARCHAR(48)"
	switch dialect {
	case "sqlite":
		typ += " COLLATE NOCASE"
	case "mysql":
		typ += " CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci"
		if _, err := db.ExecContext(ctx, "SET NAMES utf8mb4 COLLATE utf8mb4_general_ci"); err != nil {
			t.Fatal(err)
		}
	}
	for _, s := range []string{
		"CREATE TEMPORARY TABLE include_buckets(id INT PRIMARY KEY,tenant INT,code " + typ + ", UNIQUE(tenant,code))",
		"CREATE TEMPORARY TABLE include_entries(id INT PRIMARY KEY,tenant INT,code " + typ + ",__gco_rank VARCHAR(30))",
		"INSERT INTO include_buckets VALUES (1,1,'Alpha'),(2,2,'Alpha'),(3,3,'None')",
		"INSERT INTO include_entries VALUES (1,1,'alpha','one'),(2,1,'Alpha','two'),(3,2,'Alpha','three'),(4,1,NULL,'null')",
	} {
		if _, err := db.ExecContext(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	var joined int
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM include_entries e JOIN include_buckets b ON e.tenant=b.tenant AND e.code=b.code").Scan(&joined); err != nil {
		t.Fatal(err)
	}
	b := c.Bucket.Query().OrderBy(query.Bucket.Id.Asc())
	buckets, err := b.Include(query.Bucket.Entries.Fetch()).Do(ctx)
	if err != nil || len(buckets) != 3 || len(buckets[0].Entries) != joined-1 || len(buckets[1].Entries) != 1 || buckets[1].Entries[0].Id != 3 || len(buckets[2].Entries) != 0 {
		t.Fatalf("inverse join=%d rows=%v err=%v", joined, buckets, err)
	}
	entries, err := c.Entry.Query().OrderBy(query.Entry.Id.Asc()).Include(query.Entry.Bucket.Fetch()).Do(ctx)
	if err != nil || len(entries) != 4 || entries[3].Bucket != nil || entries[2].Bucket == nil || entries[2].Bucket.Id != 2 ||
		entries[1].Bucket == nil || entries[1].Bucket.Id != 1 || (entries[0].Bucket != nil) != (joined == 3) {
		t.Fatalf("forward join=%d rows=%v err=%v", joined, entries, err)
	}
	counts, err := c.Bucket.CountEntries(ctx, buckets)
	if err != nil || !slices.Equal(counts, []int64{int64(joined - 1), 1, 0}) {
		t.Fatal(counts, err)
	}
	rows, err := b.WithEntries(c.Entry.Query().Where(query.Entry.Id.Gt(1)).OrderBy(query.Entry.Id.Desc()).Take(1), query.EntryIdColumn).Do(ctx)
	if err != nil || len(rows) != 3 || len(rows[0].Entries) != 1 || rows[0].Entries[0].Id != 2 || rows[0].Entries[0].Label != "" || rows[0].Entries[0].Tenant != 1 || len(rows[1].Entries) != 1 || rows[1].Entries[0].Id != 3 {
		t.Fatalf("projected composite: %v, %v", rows, err)
	}
}

// Simulate a server rejecting comparisons between two implicit collations.
// The retry still runs against real tables with a different connection collation.
type mixedCollationLog struct {
	*readLog
	fail bool
}

func (l *mixedCollationLog) QueryContext(ctx context.Context, s string, args ...any) (*sql.Rows, error) {
	if l.fail {
		l.fail = false
		return nil, fmt.Errorf("query: %w", &mysql.MySQLError{Number: 1267})
	}
	return l.readLog.QueryContext(ctx, s, args...)
}

func checkMySQLRelationBatches(t *testing.T, db *sql.DB) {
	t.Helper()
	buckets := make([]model.Bucket, 257)
	for i := range buckets {
		buckets[i].Tenant, buckets[i].Code = i+3, "None"
	}
	buckets[0].Tenant, buckets[0].Code = 1, "ALPHA"
	buckets[256].Tenant, buckets[256].Code = 2, "alpha"
	for _, retry := range []bool{false, true} {
		c := New(db, WithDialect("mysql"))
		log := &mixedCollationLog{readLog: &readLog{querier: c.executor}, fail: retry}
		c.executor = log
		counts, err := c.Bucket.CountEntries(t.Context(), buckets, query.Entry.Id.Gt(0))
		if err != nil || len(counts) != len(buckets) || counts[0] != 2 || counts[255] != 0 || counts[256] != 1 {
			t.Fatalf("retry=%v counts=%v err=%v", retry, counts, err)
		}
		if log.fail || len(log.args) != 2 || len(log.args[0]) != 2*256+1 || len(log.args[1]) != 2+1 {
			t.Fatalf("retry=%v: got %d batches, want 256+1 keys with one filter", retry, len(log.args))
		}
		if retry && strings.Contains(log.queries[1], ", ? AS ") {
			t.Fatal("repeated the failing join on the second batch")
		}
	}

	// A binary column must still distinguish the two spellings of Alpha.
	if _, err := db.ExecContext(t.Context(), "ALTER TABLE include_entries MODIFY code VARCHAR(48) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin"); err != nil {
		t.Fatal(err)
	}
	c := New(db, WithDialect("mysql"))
	buckets[1].Tenant, buckets[1].Code = 1, "Alpha"
	counts, err := c.Bucket.CountEntries(t.Context(), buckets[:2])
	if err != nil || !slices.Equal(counts, []int64{0, 1}) {
		t.Fatalf("binary key counts=%v err=%v", counts, err)
	}
}

type integerBatchLog struct {
	querier
	missing bool
	binds   []int
}

func (l *integerBatchLog) QueryContext(ctx context.Context, s string, args ...any) (*sql.Rows, error) {
	if strings.Contains(s, " IN (") {
		l.binds = append(l.binds, len(args))
		if l.missing && strings.Contains(s, "json_each(") {
			return nil, fmt.Errorf("no such table: json_each")
		}
	}
	return l.querier.QueryContext(ctx, s, args...)
}

func TestSQLiteIntegerBatch(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	for _, s := range []string{
		"CREATE TABLE include_authors(id INTEGER PRIMARY KEY)",
		"CREATE TABLE include_posts(id INTEGER PRIMARY KEY, author_id INTEGER NOT NULL)",
		"CREATE INDEX idx_author ON include_posts(author_id)",
		"WITH RECURSIVE x(n) AS (VALUES(-64) UNION ALL SELECT n+1 FROM x WHERE n<63) INSERT INTO include_authors SELECT n FROM x",
		"INSERT INTO include_posts SELECT id+101,id FROM include_authors",
	} {
		if _, err := db.Exec(s); err != nil {
			t.Fatal(err)
		}
	}
	ctx := t.Context()
	for _, missing := range []bool{false, true} {
		c := New(db, WithDialect("sqlite"))
		log := &integerBatchLog{querier: c.executor, missing: missing}
		c.executor = log
		page := c.Author.Query().OrderBy(query.Author.Id.Asc())
		if _, err := page.Take(127).Include(query.Author.Posts.Fetch()).Do(ctx); err != nil || !slices.Equal(log.binds, []int{127}) {
			t.Fatal(err, log.binds)
		}
		log.binds = nil
		rows, err := page.WithPosts(c.Post.Query().Where(query.Post.Id.Gt(0)).OrderBy(query.Post.Id.Asc()).Take(1)).Do(ctx)
		if err != nil || len(rows) != 128 {
			t.Fatal(err, len(rows))
		}
		counts, err := c.Author.CountPosts(ctx, append(rows, rows[0]), query.Post.Id.Gt(0))
		if err != nil || len(counts) != 129 || counts[128] != 1 {
			t.Fatal(err, counts)
		}
		for i, r := range rows {
			if len(r.Posts) != 1 || r.Posts[0].Id != r.Id+101 || counts[i] != 1 {
				t.Fatal(i, r, counts[i])
			}
		}
		want := []int{2, 2}
		if missing {
			want = []int{2, 129, 2, 129}
		}
		if !slices.Equal(log.binds, want) {
			t.Fatal(log.binds)
		}
	}
	// Adjacent 64-bit identifiers must remain distinct across JSON decoding.
	if strconv.IntSize == 64 {
		if _, err := db.Exec("INSERT INTO include_authors VALUES (9007199254740992),(9007199254740993); INSERT INTO include_posts VALUES (901,9007199254740992),(902,9007199254740993)"); err != nil {
			t.Fatal(err)
		}
		c := New(db, WithDialect("sqlite"))
		rows, err := c.Author.Query().OrderBy(query.Author.Id.Desc()).Include(query.Author.Posts.Fetch()).Do(ctx)
		if err != nil || len(rows) != 130 || len(rows[0].Posts) != 1 || len(rows[1].Posts) != 1 || rows[0].Posts[0].Id != 902 || rows[1].Posts[0].Id != 901 {
			t.Fatal(err, rows)
		}
	}
}

package client_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"

	"example.com/gentest/gen/client"
	"example.com/gentest/gen/model"
	"example.com/gentest/gen/query"
)

type row = []driver.Value
type data struct {
	cols   []string
	values []row
}

func (d *data) Columns() []string { return d.cols }
func (d *data) Close() error      { return nil }
func (d *data) Next(dst row) error {
	if len(d.values) == 0 {
		return io.EOF
	}
	copy(dst, d.values[0])
	d.values = d.values[1:]
	return nil
}
func rows(cols string, vals ...row) data { return data{cols: strings.Fields(cols), values: vals} }

var stamp = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
var tags = rows("id type name name_zhcn count", row{int64(3), "ptag", "書", "书", int64(5)}, row{int64(2), "author", "书", "", int64(3)})
var act = rows("date dau wau mau", row{stamp, int64(1), int64(2), int64(3)})

type errorRows struct {
	data
	err      error
	closeErr error
}

func (d *errorRows) Close() error { return d.closeErr }

func (d *errorRows) Next(dst row) error {
	if len(d.values) == 0 && d.err != nil {
		return d.err
	}
	return d.data.Next(dst)
}

type mock struct {
	driver.Conn
	groupErr      error
	groupCloseErr error
	execResult    driver.Result
	groups        data
	trace         bool
	log           []string
}
type pool struct{ m *mock }

func (p pool) Connect(context.Context) (driver.Conn, error) { return p.m, nil }
func (p pool) Driver() driver.Driver                        { return nil }
func (m *mock) Close() error                                { return nil }
func (m *mock) capture(op, q string, args []driver.NamedValue) {
	if m.trace {
		m.log = append(m.log, fmt.Sprintf("%s args=%d %s %v", op, len(args), strings.Join(strings.Fields(q), " "), args))
	}
}
func (m *mock) ExecContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	m.capture("exec", q, args)
	if m.execResult != nil {
		return m.execResult, nil
	}
	return driver.RowsAffected(1), nil
}
func (m *mock) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	m.capture("query", q, args)
	var d data
	switch {
	case strings.Contains(q, "GROUP BY"):
		d = m.groups
		if m.groupErr != nil || m.groupCloseErr != nil {
			return &errorRows{d, m.groupErr, m.groupCloseErr}, nil
		}
	case strings.Contains(q, `FROM "tag"`):
		d = tags
	case strings.Contains(q, `INSERT INTO "active"`):
		d = act
	default:
		return nil, fmt.Errorf("unhandled query: %s", q)
	}
	return &d, nil
}
func setup(t testing.TB, n int) (*client.Client, *mock, []int64) {
	m := &mock{groups: rows("cid cnt")}
	ids := make([]int64, n)
	for i := range ids {
		k := int64(i + 1)
		ids[i] = k
		m.groups.values = append(m.groups.values, row{k, 2 * k})
	}
	s := sql.OpenDB(pool{m})
	s.SetMaxOpenConns(1)
	t.Cleanup(func() { s.Close() })
	return client.New(s, client.WithDialect("postgresql")), m, ids
}
func rawGroup(ctx context.Context, c *client.Client, ids []int64) (map[int64]int64, error) {
	res := make(map[int64]int64, len(ids))
	placeholders := make([]string, len(ids))
	args := make([]any, len(ids))
	for i, id := range ids {
		placeholders[i] = fmt.Sprintf("$%d", i+1)
		args[i] = id
	}
	type pair struct {
		Cid   int64 `db:"cid"`
		Count int64 `db:"cnt"`
	}
	rr, err := client.Raw[pair](ctx, c, fmt.Sprintf(`SELECT "cid", COUNT("rid")::bigint AS cnt FROM "community_reply" WHERE "cid" IN (%s) GROUP BY "cid"`, strings.Join(placeholders, ",")), args...)
	if err != nil {
		return nil, err
	}
	for _, r := range rr {
		res[r.Cid] = r.Count
	}
	return res, nil
}

const activeSQL = `INSERT INTO "active" ("date", "dau", "wau", "mau") VALUES ($1, $2, $3, $4) ON CONFLICT ("date") DO UPDATE SET "dau" = EXCLUDED."dau", "wau" = EXCLUDED."wau", "mau" = EXCLUDED."mau"`

type testCase struct {
	name string
	run  func(context.Context) (any, error)
}

func runs(c *client.Client, ids []int64) []testCase {
	return []testCase{
		{"TagRaw", func(ctx context.Context) (any, error) {
			return client.Raw[model.Tag](ctx, c, `SELECT * FROM "tag" WHERE "name" = $1 OR "name" = $2 OR ("name_zhcn" <> '' AND "name_zhcn" = $1)`, "书", "書")
		}},
		{"TagTyped", func(ctx context.Context) (any, error) {
			t := query.Tag
			return c.Tag.Query().Where(t.OR(t.Name.In("书", "書"), t.AND(t.NameZhcn.Not(""), t.NameZhcn.Equals("书")))).Do(ctx)
		}},
		{"GroupedRaw", func(ctx context.Context) (any, error) { return rawGroup(ctx, c, ids) }},
		{"GroupedTyped", func(ctx context.Context) (any, error) {
			res := make(map[int64]int64, len(ids))
			items, err := c.CommunityReply.GroupByWhere(ctx, []string{query.CommunityReplyCidColumn}, []query.CommunityReplyWhereClause{query.CommunityReply.Cid.In(ids...)})
			if err != nil {
				return nil, err
			}
			for _, r := range items {
				id, ok := r.Group[query.CommunityReplyCidColumn].(int64)
				if !ok {
					return nil, fmt.Errorf("unexpected id")
				}
				res[id] = r.Count
			}
			return res, nil
		}},
		{"ActiveRaw", func(ctx context.Context) (any, error) { return c.RawExec(ctx, activeSQL, stamp, 1, 2, 3) }},
		{"ActiveTyped", func(ctx context.Context) (any, error) {
			f := query.Active
			set := []query.ActiveSetClause{f.Date.Set(stamp), f.Dau.Set(1), f.Wau.Set(2), f.Mau.Set(3)}
			a, err := c.Active.UpsertOne(ctx, f.Date.Equals(stamp), set, set[1:])
			return a, err
		}},
		{"PendingRaw", func(ctx context.Context) (any, error) {
			return c.RawExec(ctx, "UPDATE user_exp_pending SET processed=true WHERE id=$1", 1)
		}},
		{"PendingTyped", func(ctx context.Context) (any, error) {
			f := query.UserExpPending
			return c.UserExpPending.Update().Where(f.Id.Equals(1)).Set(f.Processed.Set(true)).DoMany(ctx)
		}},
		{"LinkRaw", func(ctx context.Context) (any, error) {
			return c.RawExec(ctx, `INSERT INTO "book_tag" ("bid", "tag_id") VALUES ($1, $2) ON CONFLICT ("bid", "tag_id") DO NOTHING`, 1, 2)
		}},
		{"LinkTyped", func(ctx context.Context) (any, error) {
			return c.BookTag.BulkCreate([]query.BookTagCreateInput{{Bid: 1, TagId: 2}}).OnConflictDoNothing(query.BookTagBidColumn, query.BookTagTagIdColumn).Do(ctx)
		}},
		{"ActiveExec7", func(ctx context.Context) (any, error) {
			return c.RawExec(ctx, act7, stamp, 1, 2, 3, 1, 2, 3)
		}},
		{"ActiveRead7", func(ctx context.Context) (any, error) {
			a := new(model.Active)
			return a, c.DB().QueryRowContext(ctx, act7+` RETURNING "date", "dau", "wau", "mau"`, stamp, 1, 2, 3, 1, 2, 3).Scan(&a.Date, &a.Dau, &a.Wau, &a.Mau)
		}},
		{"PendingExec2", func(ctx context.Context) (any, error) {
			return c.RawExec(ctx, `UPDATE "user_exp_pending" SET "processed" = $1 WHERE "id" = $2`, true, 1)
		}},
		{"TagRaw4", func(ctx context.Context) (any, error) {
			return client.Raw[model.Tag](ctx, c, `SELECT "id", "type", "name", "name_zhcn", "count" FROM "tag" WHERE ("name" IN ($1, $2) OR ("name_zhcn" != $3 AND "name_zhcn" = $4))`, "书", "書", "", "书")
		}},
	}
}

const act7 = `INSERT INTO "active" ("date", "dau", "wau", "mau") VALUES ($1, $2, $3, $4) ON CONFLICT ("date") DO UPDATE SET "dau" = $5, "wau" = $6, "mau" = $7`

func TestTrace(t *testing.T) {
	c, m, ids := setup(t, 40)
	m.trace = true
	got := map[string]any{}
	traces := map[string]string{}
	for _, tc := range runs(c, ids) {
		m.log = nil
		r, err := tc.run(t.Context())
		if err != nil {
			t.Fatal(tc.name, err)
		}
		if len(m.log) != 1 {
			t.Fatalf("%s: %v", tc.name, m.log)
		}
		t.Log(tc.name, m.log[0])
		got[tc.name] = r
		traces[tc.name] = m.log[0]
	}
	for _, p := range [][2]string{{"TagRaw", "TagTyped"}, {"TagRaw", "TagRaw4"}, {"GroupedRaw", "GroupedTyped"}, {"LinkRaw", "LinkTyped"}, {"PendingRaw", "PendingTyped"}, {"ActiveRead7", "ActiveTyped"}} {
		if !reflect.DeepEqual(got[p[0]], got[p[1]]) {
			t.Fatal("different fixture results", p)
		}
	}
	for _, pair := range [][2]string{{"TagRaw4", "TagTyped"}, {"PendingExec2", "PendingTyped"}, {"LinkRaw", "LinkTyped"}, {"ActiveRead7", "ActiveTyped"}} {
		if traces[pair[0]] != traces[pair[1]] {
			t.Errorf("SQL or arguments differ for %v: %q / %q", pair, traces[pair[0]], traces[pair[1]])
		}
	}
	counts := got["GroupedTyped"].(map[int64]int64)
	if len(counts) != 40 {
		t.Fatal(counts)
	}
	for _, id := range ids {
		if counts[id] != id*2 {
			t.Fatal(id, counts[id])
		}
	}
}
func measure(b *testing.B, tc testCase) {
	b.Helper()
	ctx := context.Background()
	b.ReportAllocs()
	for b.Loop() {
		if _, err := tc.run(ctx); err != nil {
			b.Fatal(err)
		}
	}
}
func BenchmarkDiag(b *testing.B) {
	c, _, ids := setup(b, 40)
	for _, tc := range runs(c, ids) {
		b.Run(tc.name, func(b *testing.B) { measure(b, tc) })
	}
}
func BenchmarkScale(b *testing.B) {
	for _, n := range []int{1, 256} {
		c, _, ids := setup(b, n)
		for _, tc := range runs(c, ids) {
			if strings.HasPrefix(tc.name, "Grouped") {
				b.Run(fmt.Sprintf("%s%d", tc.name, n), func(b *testing.B) { measure(b, tc) })
			}
		}
	}
}

func BenchmarkDiagBatch(b *testing.B) {
	c, _, _ := setup(b, 1)
	for _, size := range []int{1, 2, 6, 10, 100, 1000} {
		data := make([]query.BookTagCreateInput, size)
		for i := range data {
			data[i] = query.BookTagCreateInput{Bid: int64(i + 1), TagId: 2}
		}
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			for b.Loop() {
				if _, err := c.BookTag.BulkCreate(data).OnConflictDoNothing("bid", "tag_id").Do(b.Context()); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkDiagStages(b *testing.B) {
	c, _, _ := setup(b, 1)
	f := query.Tag
	for _, n := range []int{0, 1, 2, 4, 40, 256} {
		names := make([]string, n)
		for i := range names {
			names[i] = fmt.Sprint(i)
		}
		filter := f.Name.In(names...)
		b.Run(fmt.Sprintf("TagIn%d", n), func(b *testing.B) {
			for b.Loop() {
				if _, err := c.Tag.Query().Where(filter).Do(context.Background()); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
	build := func() query.TagWhereClause {
		return f.OR(f.Name.In("书", "書"), f.AND(f.NameZhcn.Not(""), f.NameZhcn.Equals("书")))
	}
	b.Run("TagBuild", func(b *testing.B) {
		for b.Loop() {
			_ = build()
		}
	})
	where := build()
	b.Run("TagQuery", func(b *testing.B) {
		for b.Loop() {
			if _, err := c.Tag.Query().Where(where).Do(b.Context()); err != nil {
				b.Fatal(err)
			}
		}
	})
	p := query.UserExpPending
	key := []query.UserExpPendingWhereClause{p.Id.Equals(1)}
	set := p.Processed.Set(true)
	b.Run("PendingDirect", func(b *testing.B) {
		for b.Loop() {
			if _, err := c.UserExpPending.UpdateMany(b.Context(), key, set); err != nil {
				b.Fatal(err)
			}
		}
	})
}

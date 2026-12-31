package client_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"example.com/gentest/gen/client"
	"example.com/gentest/gen/query"
	_ "github.com/jackc/pgx/v5/stdlib"
)

func groupedCounts(ctx context.Context, c *client.Client, ids []int64) (map[int64]int64, error) {
	out := make(map[int64]int64, len(ids))
	var cid int64
	err := c.CommunityReply.ScanGroupCounts(ctx, []string{query.CommunityReplyCidColumn}, []query.CommunityReplyWhereClause{query.CommunityReply.Cid.In(ids...)}, []any{&cid}, func(n int64) error { out[cid] = n; return nil })
	if err != nil {
		return nil, err
	}
	return out, nil
}

func TestCountProjection(t *testing.T) {
	c, m, ids := setup(t, 3)
	m.trace = true
	got, err := groupedCounts(t.Context(), c, ids)
	if err != nil || !reflect.DeepEqual(got, map[int64]int64{1: 2, 2: 4, 3: 6}) {
		t.Fatal(got, err)
	}
	if len(m.log) != 1 || m.log[0] != `query args=3 SELECT "cid", COUNT(*) FROM "community_reply" WHERE "cid" IN ($1, $2, $3) GROUP BY "cid" [{ 1 1} { 2 2} { 3 3}]` {
		t.Fatal(m.log)
	}
	m.log = nil
	var key int64
	visit := func(int64) error { return nil }
	scan := c.CommunityReply.ScanGroupCounts
	for _, d := range [][]any{nil, {nil}, {(*int64)(nil)}, {1}, {&key, &key}} {
		if scan(t.Context(), []string{"cid"}, nil, d, visit) == nil {
			t.Fatal(d)
		}
	}
	if scan(t.Context(), []string{"invalid"}, nil, []any{&key}, visit) == nil || scan(t.Context(), []string{"cid"}, nil, []any{&key}, nil) == nil || len(m.log) != 0 {
		t.Fatal(m.log)
	}
	stop := errors.New("stop")
	if err := scan(t.Context(), []string{"cid"}, nil, []any{&key}, func(int64) error { return stop }); !errors.Is(err, stop) || key != 1 {
		t.Fatal(key, err)
	}
	m.groupErr = stop
	if got, err := groupedCounts(t.Context(), c, ids); !errors.Is(err, stop) || got != nil {
		t.Fatal(got, err)
	}
	m.groupErr = nil
	closeErr := errors.New("close failed")
	m.groupCloseErr = closeErr
	err = scan(t.Context(), []string{"cid"}, nil, []any{&key}, func(int64) error { return stop })
	if !errors.Is(err, stop) || !errors.Is(err, closeErr) {
		t.Fatalf("expected callback and close errors, got %v", err)
	}
	m.groupCloseErr = stop
	if got, err := groupedCounts(t.Context(), c, ids); !errors.Is(err, stop) || got != nil {
		t.Fatal(got, err)
	}
	m.groupCloseErr = nil
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got, err := groupedCounts(ctx, c, ids); !errors.Is(err, context.Canceled) || got != nil {
		t.Fatal(got, err)
	}
	m.groups = rows("cid cnt", row{int64(1001), int64(5000)}, row{int64(1003), int64(1)})
	sparse, err := groupedCounts(t.Context(), c, []int64{1001, 1001, 1002, 1003})
	if err != nil || !reflect.DeepEqual(sparse, map[int64]int64{1001: 5000, 1003: 1}) {
		t.Fatal(sparse, err)
	}
	m.groups = rows("cid cnt")
	if got, err := groupedCounts(t.Context(), c, ids); err != nil || got == nil || len(got) != 0 {
		t.Fatal(got, err)
	}
}

func TestExecRejectsUnknownDialectBeforeWrite(t *testing.T) {
	c, m, _ := setup(t, 1)
	m.trace = true
	other := client.New(c.DB(), client.WithDialect("unknown"))
	f := query.Active
	n, err := other.Active.UpsertOneExec(t.Context(), f.Date.Equals(stamp), []query.ActiveSetClause{f.Date.Set(stamp)}, nil)
	if err == nil || n != 0 || len(m.log) != 0 {
		t.Fatalf("unsupported dialect reached driver: n=%d err=%v log=%v", n, err, m.log)
	}
}

func TestGroupCountScanError(t *testing.T) {
	c, m, _ := setup(t, 1)
	classified := errors.New("scan failed")
	c = client.New(c.DB(), client.WithErrorHandler(func(error) error { return classified }))
	var key int64
	m.groups = rows("cid cnt", row{nil, int64(1)})
	err := c.CommunityReply.ScanGroupCounts(t.Context(), []string{"cid"}, nil, []any{&key}, func(int64) error {
		t.Fatal("callback ran after a failed scan")
		return nil
	})
	if !errors.Is(err, classified) || c.DB().Stats().InUse != 0 {
		t.Fatalf("scan error = %v, in use = %d", err, c.DB().Stats().InUse)
	}
}

func TestUpsertExecution(t *testing.T) {
	ctx := t.Context()
	c, m, _ := setup(t, 1)
	m.trace = true
	f := query.Active
	key := f.Date.Equals(stamp)
	create := []query.ActiveSetClause{f.Date.Set(stamp), f.Dau.Set(1), f.Wau.Set(2), f.Mau.Set(3)}
	update := []query.ActiveSetClause{f.Dau.SetExcluded(), f.Wau.SetExcluded(), f.Mau.SetExcluded()}
	n, err := c.Active.UpsertOneExec(ctx, key, create, update)
	if err != nil || n != 1 || len(m.log) != 1 || m.log[0] != "exec args=4 "+activeSQL+" [{ 1 2026-01-01 00:00:00 +0000 UTC} { 2 1} { 3 2} { 4 3}]" {
		t.Fatal(m.log, n, err)
	}
	m.log = nil
	a, err := c.Active.UpsertOne(ctx, key, create, update)
	if err != nil || a == nil || a.Mau != 3 || len(m.log) != 1 || !strings.HasPrefix(m.log[0], "query args=4 "+activeSQL+` RETURNING "date", "dau", "wau", "mau" `) {
		t.Fatal(m.log, a, err)
	}
	m.log = nil
	if _, err := c.Active.UpsertOneExec(ctx, key, create, []query.ActiveSetClause{update[0], f.Wau.Set(9)}); err != nil || len(m.log) != 1 || !strings.Contains(m.log[0], `"dau" = EXCLUDED."dau", "wau" = $5`) {
		t.Fatal(m.log, err)
	}
	m.log = nil
	for _, bad := range []query.ActiveSetClause{{Field: "dau", Value: query.ExcludedColumn("dau")}, {Value: query.ExcludedColumn("bad")}} {
		if _, err := c.Active.UpsertOneExec(ctx, key, create, []query.ActiveSetClause{bad}); err == nil {
			t.Fatal(bad)
		}
		if _, err := c.Active.UpsertOneExec(ctx, key, []query.ActiveSetClause{bad}, nil); err == nil {
			t.Fatal(bad)
		}
		if _, err := c.Active.CreateOne(ctx, bad); err == nil {
			t.Fatal(bad)
		}
	}
	if _, err := c.Active.UpdateMany(ctx, nil, update...); err == nil {
		t.Fatal("plain update accepted EXCLUDED")
	}
	for _, dialect := range []string{"mysql", "unknown"} {
		other := client.New(c.DB(), client.WithDialect(dialect))
		if _, err := other.Active.UpsertOneExec(ctx, key, create, update); err == nil {
			t.Fatal(dialect)
		}
	}
	if len(m.log) != 0 {
		t.Fatal(m.log)
	}
}

func BenchmarkOptimized(b *testing.B) {
	ctx := context.Background()
	for _, n := range []int{1, 40, 256} {
		c, _, ids := setup(b, n)
		b.Run(fmt.Sprintf("Count%d", n), func(b *testing.B) {
			for b.Loop() {
				if got, err := groupedCounts(ctx, c, ids); err != nil || len(got) != n {
					b.Fatal(got, err)
				}
			}
		})
	}
	c, _, _ := setup(b, 1)
	f := query.Active
	for _, variant := range []string{"Exec4", "Exec7", "Read4"} {
		b.Run(variant, func(b *testing.B) {
			for b.Loop() {
				create := []query.ActiveSetClause{f.Date.Set(stamp), f.Dau.Set(1), f.Wau.Set(2), f.Mau.Set(3)}
				update := create[1:]
				if variant != "Exec7" {
					update = []query.ActiveSetClause{f.Dau.SetExcluded(), f.Wau.SetExcluded(), f.Mau.SetExcluded()}
				}
				if variant == "Read4" {
					if a, err := c.Active.UpsertOne(ctx, f.Date.Equals(stamp), create, update); err != nil || a == nil {
						b.Fatal(err)
					}
				} else if n, err := c.Active.UpsertOneExec(ctx, f.Date.Equals(stamp), create, update); err != nil || n != 1 {
					b.Fatal(n, err)
				}
			}
		})
	}
}

func TestSingleBulkSnapshot(t *testing.T) {
	c, m, _ := setup(t, 1)
	m.trace = true
	input := []query.BookTagCreateInput{{Bid: 1, TagId: 2}}
	keys := []string{"bid", "tag_id"}
	original := c.BookTag.BulkCreate(input)
	ignored := original.OnConflictDoNothing(keys...)
	input[0].Bid = 77
	keys[0] = "invalid"
	if _, err := ignored.Do(t.Context()); err != nil || len(m.log) != 1 || m.log[0] != `exec args=2 INSERT INTO "book_tag" ("bid", "tag_id") VALUES ($1, $2) ON CONFLICT ("bid", "tag_id") DO NOTHING [{ 1 1} { 2 2}]` {
		t.Fatal(m.log, err)
	}
	if _, err := original.Do(t.Context()); err != nil || len(m.log) != 2 || strings.Contains(m.log[1], "CONFLICT") {
		t.Fatal(m.log, err)
	}
}

type failedResult struct{ err error }

func (r failedResult) RowsAffected() (int64, error) { return 0, r.err }
func (r failedResult) LastInsertId() (int64, error) { panic("unexpected LastInsertId") }

func TestExecAffectedError(t *testing.T) {
	c, m, _ := setup(t, 1)
	sentinel := errors.New("rows affected failed")
	m.execResult = failedResult{sentinel}
	m.trace = true
	f := query.Active
	handler := func(err error) error { return fmt.Errorf("classified: %w", err) }
	observed := client.New(c.DB(), client.WithDialect("postgresql"), client.WithErrorHandler(handler))
	n, err := observed.Active.UpsertOneExec(t.Context(), f.Date.Equals(stamp), []query.ActiveSetClause{f.Date.Set(stamp)}, nil)
	if n != 0 || !errors.Is(err, sentinel) || !strings.Contains(err.Error(), "classified:") || len(m.log) != 1 || !strings.Contains(m.log[0], "DO NOTHING") {
		t.Fatal(n, err, m.log)
	}
}

func TestCountScanAllocationSlope(t *testing.T) {
	measure := func(n int) float64 {
		c, m, _ := setup(t, n)
		for i := range m.groups.values {
			m.groups.values[i][0] = int64(i + 1000)
		}
		var cid int64
		targets := []any{&cid}
		fields := []string{"cid"}
		where := []query.CommunityReplyWhereClause{query.CommunityReply.Cid.Gt(0)}
		return testing.AllocsPerRun(10, func() {
			seen := 0
			err := c.CommunityReply.ScanGroupCounts(t.Context(), fields, where, targets, func(count int64) error { seen++; return nil })
			if err != nil || seen != n {
				t.Fatal(err, seen)
			}
		})
	}
	if small, large := measure(1), measure(256); large > small+4 {
		t.Fatalf("per-group allocations: 1 row %.0f, 256 rows %.0f", small, large)
	}
}

// Keep the final map out of this benchmark to isolate binding and scanning.
func BenchmarkOptimizedCountShape(b *testing.B) {
	for _, shape := range [][2]int{{256, 1}, {256, 40}, {256, 256}, {40, 40}, {1024, 40}} {
		inputs, groups := shape[0], shape[1]
		b.Run(fmt.Sprintf("ids%d/groups%d", inputs, groups), func(b *testing.B) {
			c, m, _ := setup(b, groups)
			ids := make([]int64, inputs)
			for i := range ids {
				ids[i] = int64(1000 + i)
			}
			for i := range m.groups.values {
				m.groups.values[i][0] = ids[i]
			}
			var key int64
			fields, dest := []string{"cid"}, []any{&key}
			where := []query.CommunityReplyWhereClause{query.CommunityReply.Cid.In(ids...)}
			ctx := context.Background()
			for b.Loop() {
				seen := 0
				err := c.CommunityReply.ScanGroupCounts(ctx, fields, where, dest, func(int64) error {
					seen++
					return nil
				})
				if err != nil || seen != groups {
					b.Fatal(err, seen)
				}
			}
		})
	}
}

// Build the predicate on every iteration so the cost includes boxing IDs.
func BenchmarkOptimizedIn(b *testing.B) {
	for _, n := range []int{40, 127, 128, 256, 1024} {
		b.Run(fmt.Sprintf("ids%d", n), func(b *testing.B) {
			c, _, ids := setup(b, n)
			for i := range ids {
				ids[i] += 1_000_000
			}
			var key int64
			fields, dest := []string{"cid"}, []any{&key}
			ctx := context.Background()
			for b.Loop() {
				where := []query.CommunityReplyWhereClause{query.CommunityReply.Cid.In(ids...)}
				if err := c.CommunityReply.ScanGroupCounts(ctx, fields, where, dest, func(int64) error { return nil }); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkOptimizedCrossDialectIn(b *testing.B) {
	base, _, ids := setup(b, 1024)
	for i := range ids {
		ids[i] += 1_000_000
	}
	f := query.CommunityReply
	ctx := b.Context()
	for _, dialect := range []string{"mysql", "sqlite"} {
		b.Run(dialect+"/reuse", func(b *testing.B) {
			c := client.New(base.DB(), client.WithDialect(dialect))
			w := f.Cid.In(ids...)
			for b.Loop() {
				if _, err := c.CommunityReply.DeleteMany(ctx, w); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run(dialect+"/fresh", func(b *testing.B) {
			c := client.New(base.DB(), client.WithDialect(dialect))
			for b.Loop() {
				ids[0]++
				if _, err := c.CommunityReply.DeleteMany(ctx, f.Cid.In(ids...)); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestUpdateBuilderIsolation(t *testing.T) {
	c, m, _ := setup(t, 1)
	m.trace = true
	f := query.UserExpPending
	w := []query.UserExpPendingWhereClause{f.Id.Equals(42)}
	s := []query.UserExpPendingSetClause{f.Processed.Set(true)}
	base := c.UserExpPending.Update().Where(w...).Set(s...)
	w[0], s[0] = f.Id.Equals(99), f.Processed.Set(false)
	derived := base.Where(f.Processed.Equals(false)).Set(f.Id.Set(11))
	for _, b := range []client.UserExpPendingUpdateBuilder{derived, base.Where().Set()} {
		if n, err := b.DoMany(t.Context()); err != nil || n != 1 {
			t.Fatal(n, err)
		}
	}
	want := []string{
		`exec args=4 UPDATE "user_exp_pending" SET "processed" = $1, "id" = $2 WHERE "id" = $3 AND "processed" = $4 [{ 1 true} { 2 11} { 3 42} { 4 false}]`,
		`exec args=2 UPDATE "user_exp_pending" SET "processed" = $1 WHERE "id" = $2 [{ 1 true} { 2 42}]`,
	}
	if !reflect.DeepEqual(m.log, want) {
		t.Fatal(m.log)
	}
	bad := query.UserExpPendingSetClause{Field: "processed", Value: query.ExcludedColumn("processed")}
	if _, err := c.UserExpPending.UpdateMany(t.Context(), w, bad); err == nil || len(m.log) != 2 {
		t.Fatal("unexpected execution of excluded assignment", m.log)
	}
	for dialect, stmt := range map[string]string{
		"mysql":   "UPDATE `user_exp_pending` SET `processed` = ? WHERE `id` = ?",
		"sqlite":  `UPDATE "user_exp_pending" SET "processed" = ? WHERE "id" = ?`,
		"unknown": `UPDATE "user_exp_pending" SET "processed" = ? WHERE "id" = ?`,
	} {
		other := client.New(c.DB(), client.WithDialect(dialect))
		m.log = nil
		if _, err := other.UserExpPending.UpdateMany(t.Context(), w, s...); err != nil || len(m.log) != 1 || m.log[0] != "exec args=2 "+stmt+" [{ 1 false} { 2 99}]" {
			t.Fatal(dialect, m.log, err)
		}
	}
}

func TestInt64InSnapshot(t *testing.T) {
	f := query.CommunityReply.Cid
	for _, n := range []int{0, 1, 40, 127, 128, 129, 256} {
		ids := make([]int64, n)
		want := make([]any, n)
		for i := range ids {
			ids[i] = [...]int64{0, 255, 256, -1, -1 << 63, 1<<63 - 1, 1_000_000}[i%7]
			want[i] = ids[i]
		}
		var snapshot any = want
		if n >= 128 {
			snapshot = append([]int64(nil), ids...)
		}
		in, notIn := f.In(ids...), f.NotIn(ids...)
		clear(ids)
		for _, clause := range []query.CommunityReplyWhereClause{in, notIn} {
			if !reflect.DeepEqual(clause.Value, snapshot) {
				t.Fatalf("%s with %d IDs lost values or types", clause.Operator, n)
			}
		}
	}
}

func TestInt64InBinding(t *testing.T) {
	c, m, _ := setup(t, 1)
	m.trace = true
	f := query.CommunityReply
	vals := []any{int64(1), int64(2), int64(999)}
	first := query.CommunityReplyWhereClause{Field: "cid", Operator: "IN", Value: vals[:2]}
	where := []query.CommunityReplyWhereClause{first, f.Rid.NotIn(9, 10)}
	var key int64
	err := c.CommunityReply.ScanGroupCounts(t.Context(), []string{"cid"}, where, []any{&key}, func(int64) error { return nil })
	if err != nil || vals[2] != int64(999) || len(m.log) != 1 || !strings.Contains(m.log[0], `"cid" IN ($1, $2) AND "rid" NOT IN ($3, $4) GROUP BY "cid" [{ 1 1} { 2 2} { 3 9} { 4 10}]`) {
		t.Fatal(err, vals, m.log)
	}
}

func TestBigIntInDialectBinding(t *testing.T) {
	c, m, _ := setup(t, 1)
	m.trace = true
	f := query.CommunityReply
	ids := make([]int64, 128)
	values := make([]string, len(ids))
	for i := range ids {
		ids[i] = [...]int64{-1 << 63, 1<<63 - 1, -1, 1_000_000, 1_000_000}[i%5]
		values[i] = strconv.FormatInt(ids[i], 10)
	}
	short := f.Cid.In(ids[:127]...)
	where := f.AND(f.Rid.Gt(0), f.OR(f.Cid.In(ids...), f.Cid.NotIn(ids...)), f.Rid.Lt(9))
	clear(ids)
	var key int64
	scan := func(c *client.Client, w query.CommunityReplyWhereClause) string {
		t.Helper()
		m.log = nil
		err := c.CommunityReply.ScanGroupCounts(t.Context(), []string{"cid"}, []query.CommunityReplyWhereClause{w}, []any{&key}, func(int64) error { return nil })
		if err != nil || len(m.log) != 1 {
			t.Fatal(err, m.log)
		}
		return m.log[0]
	}
	if got := scan(c, short); !strings.HasPrefix(got, "query args=127 ") || !strings.Contains(got, `"cid" IN ($1, $2,`) || !strings.Contains(got, "$127)") {
		t.Fatal(got)
	}
	array := "{" + strings.Join(values, ",") + "}"
	want := `WHERE ("rid" > $1 AND ("cid" = ANY($2::bigint[]) OR "cid" <> ALL($3::bigint[])) AND "rid" < $4) GROUP BY "cid" [{ 1 0} { 2 ` + array + "} { 3 " + array + "} { 4 9}]"
	if got := scan(c, where); !strings.HasSuffix(got, want) {
		t.Fatal(got)
	}
	for _, dialect := range []string{"mysql", "sqlite"} {
		got := scan(client.New(c.DB(), client.WithDialect(dialect)), where)
		if !strings.HasPrefix(got, "query args=258 ") || strings.Count(got, "?") != 258 || !strings.Contains(got, " NOT IN (") || !strings.Contains(got, "{ 2 -9223372036854775808}") {
			t.Fatal(dialect, got)
		}
	}
}

func TestPostgresBigIntIn(t *testing.T) {
	dsn := os.Getenv("GCO_TEST_POSTGRES_URL")
	if dsn == "" {
		t.Skip("GCO_TEST_POSTGRES_URL not set")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`CREATE TEMP TABLE community_reply (rid bigint PRIMARY KEY, cid bigint);
		INSERT INTO community_reply VALUES (1, -9223372036854775808), (2, 9223372036854775807), (3, 42), (4, NULL)`); err != nil {
		t.Fatal(err)
	}
	c := client.New(db, client.WithDialect("postgresql"))
	f := query.CommunityReply
	ids := make([]int64, 128)
	ids[0], ids[127] = -1<<63, 1<<63-1
	for _, tc := range []struct {
		clause query.CommunityReplyWhereClause
		want   int64
	}{
		{f.Cid.In(ids...), 2}, {f.Cid.NotIn(ids...), 1}, {f.Cid.In(), 0}, {f.Cid.NotIn(), 4},
	} {
		if got, err := c.CommunityReply.Count(t.Context(), tc.clause); err != nil || got != tc.want {
			t.Fatal(tc.clause.Operator, got, err)
		}
	}
}

func TestUpdateAndInAllocations(t *testing.T) {
	c, _, ids := setup(t, 1024)
	for i := range ids {
		ids[i] += 1_000_000
	}
	f := query.UserExpPending
	ctx := context.Background()
	measure := func(n int) float64 {
		return testing.AllocsPerRun(20, func() {
			if _, err := c.UserExpPending.Update().Where(f.Id.In(ids[:n]...)).Set(f.Processed.Set(true)).DoMany(ctx); err != nil {
				t.Fatal(err)
			}
		})
	}
	large := measure(len(ids))
	if small := measure(128); large > small+3 {
		t.Fatalf("per-ID allocations: 128 IDs %.0f, 1024 IDs %.0f", small, large)
	}
	for _, id := range []int64{1<<63 - 1, -1 << 63} {
		for i := range ids {
			ids[i] = id
		}
		if wide := measure(len(ids)); wide > large {
			t.Errorf("IN buffer growth for %d: %.0f allocations, short IDs %.0f", id, wide, large)
		}
	}
	update := testing.AllocsPerRun(20, func() {
		if _, err := c.UserExpPending.Update().Where(f.Id.Equals(1)).Set(f.Processed.Set(true)).DoMany(ctx); err != nil {
			t.Fatal(err)
		}
	})
	direct := testing.AllocsPerRun(20, func() {
		if _, err := c.UserExpPending.UpdateMany(ctx, []query.UserExpPendingWhereClause{f.Id.Equals(1)}, f.Processed.Set(true)); err != nil {
			t.Fatal(err)
		}
	})
	if update > direct {
		t.Fatalf("single-clause builder allocations: staged %.0f, direct %.0f", update, direct)
	}
}

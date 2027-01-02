package ledger_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arsfy/gcorm/gen/client"
	"github.com/arsfy/gcorm/gen/query"
)

func sampleRow(id, amount int, code string) []query.Ledger0SetClause {
	f := query.Ledger0
	return []query.Ledger0SetClause{f.Id.Set(id), f.Tenant.Set(7), f.Code.Set(code), f.Amount.Set(amount)}
}

func TestBuilderConditional(t *testing.T) {
	db, c := openLedger(t)
	f := query.Ledger0
	ctx := t.Context()
	key := f.AND(f.Code.Equals("sample"), f.Tenant.Equals(7))
	update := []query.Ledger0SetClause{f.Amount.Set(20)}
	create := sampleRow(1, 10, "sample")
	// A false guard does not prevent insertion.
	row, applied, err := c.Ledger0.UpsertOneIf(ctx, key, create, update, f.Amount.Lt(0))
	if err != nil || !applied || row == nil || row.Amount != 10 {
		t.Fatal(row, applied, err)
	}
	guard := f.AND(f.Amount.Lt(20), f.OR(f.NOT(f.Tenant.Equals(8)), f.Code.Equals("other")))
	for _, want := range []bool{true, false} {
		row, ok, err := c.Ledger0.UpsertOneIf(ctx, key, create, update, guard)
		if err != nil || ok != want || (row != nil) != want || (want && row.Amount != 20) {
			t.Fatal(row, ok, err)
		}
	}
	// SQL UNKNOWN must not be treated as true or as a missing row.
	unknown := query.Ledger0WhereClause{Field: "amount", Operator: "=", Value: nil}
	if row, ok, err := c.Ledger0.UpsertOneIf(ctx, key, create, update, unknown); err != nil || ok || row != nil {
		t.Fatal(row, ok, err)
	}
	// Invalid inputs fail before any write.
	for _, tc := range []struct {
		key   query.Ledger0WhereClause
		set   []query.Ledger0SetClause
		guard query.Ledger0WhereClause
	}{
		{f.Id.Equals(2), update, guard},
		{f.Amount.Equals(10), update, guard},
		{key, nil, guard},
		{key, []query.Ledger0SetClause{f.Code.Set("changed")}, guard},
		{key, update, f.AND()},
		{key, update, f.NOT(f.OR())},
		{key, update, query.Ledger0WhereClause{Field: "bad", Operator: "="}},
	} {
		if _, ok, err := c.Ledger0.UpsertOneIf(ctx, tc.key, create, tc.set, tc.guard); err == nil || ok {
			t.Fatalf("accepted %+v", tc)
		}
	}
	// A conflict with a different unique key cannot redirect the update.
	if _, ok, err := c.Ledger0.UpsertOneIf(ctx, f.Id.Equals(2), sampleRow(2, 10, "sample"), []query.Ledger0SetClause{f.Amount.Set(99)}, f.Amount.Lt(99)); err == nil || ok {
		t.Fatal("redirected conflict")
	}
	rollback := errors.New("abort")
	err = c.Tx(ctx, func(tx *client.Client) error {
		row, ok, err := tx.Ledger0.UpsertOneIf(ctx, key, create, []query.Ledger0SetClause{f.Amount.Set(30)}, f.Amount.Equals(20))
		if err != nil || !ok || row == nil || row.Amount != 30 {
			return fmt.Errorf("nested write: %v %v %v", row, ok, err)
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	var amount int
	if err := db.QueryRow("SELECT amount FROM ledger_0 WHERE id=1").Scan(&amount); err != nil || amount != 20 {
		t.Fatal(amount, err)
	}
}

func TestBuilderMySQLUpsertCurrentRead(t *testing.T) {
	if os.Getenv("LEDGER_DRIVER") != "mysql" {
		t.Skip("requires InnoDB consistent and locking reads")
	}
	db, c := openLedger(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	f := query.Ledger0
	for _, conditional := range []bool{false, true} {
		for _, exists := range []bool{false, true} {
			t.Run(fmt.Sprintf("conditional=%t/exists=%t", conditional, exists), func(t *testing.T) {
				if _, err := db.ExecContext(ctx, "DELETE FROM ledger_0"); err != nil {
					t.Fatal(err)
				}
				if exists {
					if _, err := db.ExecContext(ctx, "INSERT INTO ledger_0(id, tenant, code, amount) VALUES (1,7,'old',10)"); err != nil {
						t.Fatal(err)
					}
				}
				err := c.TxWithOptions(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead}, func(tx *client.Client) error {
					key := f.Id.Equals(1)
					// Establish the snapshot before the other connection commits.
					row, err := tx.Ledger0.FindUnique(ctx, key)
					if (exists && (err != nil || row == nil || row.Amount != 10)) || (!exists && !errors.Is(err, sql.ErrNoRows)) {
						return fmt.Errorf("initial read: %+v, %v", row, err)
					}
					stmt := "INSERT INTO ledger_0(id, tenant, code, amount) VALUES (1,7,'new',20)"
					if exists {
						stmt = "UPDATE ledger_0 SET code='new', amount=20 WHERE id=1"
					}
					if _, err := db.ExecContext(ctx, stmt); err != nil {
						return err
					}
					// The UPDATE is a no-op. Its readback must still see the current row.
					create := sampleRow(1, 20, "new")
					update := []query.Ledger0SetClause{f.Amount.Set(20)}
					applied := true
					if conditional {
						row, applied, err = tx.Ledger0.UpsertOneIf(ctx, key, create, update, f.Amount.Equals(20))
					} else {
						row, err = tx.Ledger0.UpsertOne(ctx, key, create, update)
					}
					if err != nil || !applied || row == nil || row.Code != "new" || row.Amount != 20 {
						return fmt.Errorf("current read: %+v, applied=%t, err=%v", row, applied, err)
					}
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

func TestBuilderExcluded(t *testing.T) {
	_, c := openLedger(t)
	f := query.Ledger0
	ctx := t.Context()
	key := f.Id.Equals(1)
	update := []query.Ledger0SetClause{f.Amount.SetExcluded(), f.Tenant.Set(9), f.Code.SetExcluded()}
	guard := f.AND(f.Amount.LtExcluded(), f.Tenant.Equals(7))
	if os.Getenv("LEDGER_DRIVER") == "mysql" {
		if _, _, err := c.Ledger0.UpsertOneIf(ctx, key, sampleRow(1, 2, "a"), update, guard); err == nil {
			t.Fatal("MySQL accepted EXCLUDED")
		}
		if _, _, err := c.Ledger0.UpsertOneIf(ctx, key, sampleRow(1, 2, "a"), []query.Ledger0SetClause{f.Amount.Set(3)}, guard); err == nil {
			t.Fatal("MySQL accepted excluded guard")
		}
		return
	}
	for i, n := range []int{1, 4, 3} {
		code := fmt.Sprintf("code-%d", n)
		row, ok, err := c.Ledger0.UpsertOneIf(ctx, key, sampleRow(1, n, code), update, guard)
		if err != nil || ok != (i < 2) || (row != nil) != ok || ok && (row.Amount != n || row.Code != code) {
			t.Fatal(row, ok, err)
		}
	}
	if _, err := c.Ledger0.Query().Where(f.Amount.GtExcluded()).Do(ctx); err == nil {
		t.Fatal("EXCLUDED outside upsert")
	}
	if _, err := c.Ledger0.Update().Where(key).Set(f.Amount.SetExcluded()).DoMany(ctx); err == nil {
		t.Fatal("EXCLUDED in plain UPDATE")
	}
	if _, _, err := c.Ledger0.UpsertOneIf(ctx, key, sampleRow(1, 5, "x"), []query.Ledger0SetClause{f.Id.SetExcluded()}, guard); err == nil {
		t.Fatal("excluded conflict key update")
	}
}

func TestBuilderVersionRace(t *testing.T) {
	db, c := openLedger(t)
	f := query.Ledger0
	var group sync.WaitGroup
	start := make(chan struct{})
	for worker := range 8 {
		group.Go(func() {
			<-start
			for n := range 20 {
				version := 1 + ((n*8+worker)*37)%160
				code := fmt.Sprintf("value-%d", version)
				row, ok, err := c.Ledger0.UpsertOneIf(t.Context(), f.Id.Equals(1), sampleRow(1, version, code), []query.Ledger0SetClause{f.Amount.Set(version), f.Code.Set(code)}, f.Amount.Lt(version))
				if err != nil || (row != nil) != ok || ok && (row.Amount != version || row.Code != code) {
					t.Errorf("version=%d row=%v applied=%v err=%v", version, row, ok, err)
					return
				}
			}
		})
	}
	close(start)
	group.Wait()
	var value int
	var code string
	if err := db.QueryRow("SELECT amount,code FROM ledger_0 WHERE id=1").Scan(&value, &code); err != nil || value != 160 || code != "value-160" {
		t.Fatal(value, code, err)
	}
}

func TestBuilderRawScan(t *testing.T) {
	db, c := openLedger(t)
	db.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	sentinel := errors.New("stop")
	var retained *sql.Rows
	err := c.Tx(ctx, func(tx *client.Client) error {
		if _, err := tx.Ledger0.CreateOne(ctx, sampleRow(1, 77, "temp")...); err != nil {
			return err
		}
		bind := "?"
		if os.Getenv("LEDGER_DRIVER") == "pgx" {
			bind = "$1"
		}
		return tx.RawScan(ctx, "SELECT amount FROM ledger_0 WHERE id="+bind, func(rows *sql.Rows) error {
			retained = rows
			var n int
			if !rows.Next() {
				return errors.New("missing uncommitted record")
			}
			if err := rows.Scan(&n); err != nil || n != 77 {
				return fmt.Errorf("read %d: %v", n, err)
			}
			return sentinel
		}, 1)
	})
	if !errors.Is(err, sentinel) || retained == nil || retained.Next() {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM ledger_0").Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	if err := c.RawScan(ctx, "SELECT 1", nil); err == nil {
		t.Fatal("nil callback")
	}
	if err := c.RawScan(ctx, "SELECT 'abc'", func(r *sql.Rows) error { r.Next(); return r.Scan(&n) }); err == nil {
		t.Fatal("lost scan error")
	}
	cancel()
	if err := c.RawScan(ctx, "SELECT 1", func(*sql.Rows) error { return nil }); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestBuilderLocks(t *testing.T) {
	db, c := openLedger(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if _, err := db.Exec("INSERT INTO ledger_0 VALUES(1,7,'one',1),(2,7,'two',2)"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Ledger0.Query().ForUpdate().Do(ctx); err == nil {
		t.Fatal("lock outside Tx")
	}
	if _, err := c.Ledger0.Query().ForUpdate().Count(ctx); err == nil {
		t.Fatal("lock on count")
	}
	if os.Getenv("LEDGER_DRIVER") == "sqlite" {
		err := c.Tx(ctx, func(tx *client.Client) error {
			_, err := tx.Ledger0.Query().ForUpdate(query.SkipLocked).Do(ctx)
			return err
		})
		if err == nil || !strings.Contains(err.Error(), "unsupported") {
			t.Fatal(err)
		}
		return
	}
	f := query.Ledger0
	if err := c.TxWithOptions(ctx, &sql.TxOptions{ReadOnly: true}, func(tx *client.Client) error {
		_, err := tx.Ledger0.Query().ForUpdate().First(ctx)
		if err == nil || !strings.Contains(err.Error(), "writable") {
			return fmt.Errorf("read-only: %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// Hold one row on a different physical connection.
	held, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Rollback()
	var id int
	if err := held.QueryRowContext(ctx, "SELECT id FROM ledger_0 WHERE id=1 FOR UPDATE").Scan(&id); err != nil {
		t.Fatal(err)
	}
	err = c.Tx(ctx, func(tx *client.Client) error {
		b := tx.Ledger0.Query()
		if _, err := b.ForUpdate().Include(query.Ledger0IncludeClause{Relation: "missing"}).Do(ctx); err == nil || !strings.Contains(err.Error(), "ForUpdate") {
			return fmt.Errorf("unexpected include: %v", err)
		}
		if _, err := b.ForUpdate(query.LockPolicy(200)).Do(ctx); err == nil {
			return errors.New("invalid policy")
		}
		if _, err := b.ForUpdate().ForUpdate(query.NoWait).Do(ctx); err == nil {
			return errors.New("repeated lock")
		}
		if _, err := b.ForUpdate(query.SkipLocked, query.NoWait).Do(ctx); err == nil {
			return errors.New("conflicting locks")
		}
		locked := b.ForUpdate(query.SkipLocked).OrderBy(f.Id.Asc())
		got, err := locked.Take(2).Do(ctx)
		if err != nil || len(got) != 1 || got[0].Id != 2 {
			return fmt.Errorf("skip: %v %v", got, err)
		}
		if _, err := locked.Where(f.Id.Equals(1)).First(ctx); !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("locked First: %v", err)
		}
		if got, err := b.OrderBy(f.Id.Asc()).First(ctx); err != nil || got.Id != 1 {
			return fmt.Errorf("builder mutated: %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	err = c.Tx(ctx, func(tx *client.Client) error {
		_, err := tx.Ledger0.Query().Where(f.Id.Equals(1)).ForUpdate(query.NoWait).First(ctx)
		return err
	})
	want := "55P03"
	if os.Getenv("LEDGER_DRIVER") == "mysql" {
		var version string
		if e := db.QueryRowContext(ctx, "SELECT VERSION()").Scan(&version); e != nil {
			t.Fatal(e)
		}
		want = "Error 3572"
		if strings.Contains(version, "MariaDB") {
			want = "Error 1205"
		}
	}
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("expected NOWAIT conflict %s: %v", want, err)
	}
	short, stop := context.WithTimeout(ctx, 150*time.Millisecond)
	defer stop()
	err = c.Tx(ctx, func(tx *client.Client) error {
		_, err := tx.Ledger0.Query().Where(f.Id.Equals(1)).ForUpdate().First(short)
		return err
	})
	if err == nil || short.Err() == nil {
		t.Fatalf("expected cancellation: %v", err)
	}
	if err := held.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := c.Tx(ctx, func(tx *client.Client) error {
		// Synchronize with the server after cancellation. The canceled waiter
		// can still be releasing its lock when the driver's context returns.
		if _, err := tx.Ledger0.Query().Where(f.Id.Equals(1)).ForUpdate().First(ctx); err != nil {
			return err
		}
		got, err := tx.Ledger0.Query().OrderBy(f.Id.Asc()).ForUpdate(query.SkipLocked).First(ctx)
		if err != nil || got.Id != 1 {
			return fmt.Errorf("after release: %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// Run the wide contention matrix separately so ordinary live runs stay short.
func TestBuilderClaim(t *testing.T) {
	if os.Getenv("LEDGER_DRIVER") == "sqlite" {
		return
	} // The rejection path is covered by TestBuilderLocks.
	for _, workers := range []int{1, 8, 32} {
		for _, batch := range []int{1, 32, 128} {
			if os.Getenv("GCO_RUN_LIVE") != "builder" && (workers != 8 || batch != 32) {
				continue
			}
			t.Run(fmt.Sprintf("%d/%d", workers, batch), func(t *testing.T) {
				db, c := openLedger(t)
				db.SetMaxOpenConns(workers)
				db.SetMaxIdleConns(workers)
				ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
				defer cancel()
				const size = 256
				input := make([]query.Ledger0CreateInput, size)
				for i := range input {
					input[i] = query.Ledger0CreateInput{Id: i + 1, Tenant: 1, Code: fmt.Sprint(i), Amount: 0}
				}
				if n, err := c.Ledger0.BulkCreate(input).Do(ctx); err != nil || n != size {
					t.Fatal(n, err)
				}
				f := query.Ledger0
				claimed := make(chan []int, size)
				var group sync.WaitGroup
				start := make(chan struct{})
				for range workers {
					group.Go(func() {
						<-start
						for {
							var ids []int
							err := c.TxWithOptions(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted}, func(tx *client.Client) error {
								rows, err := tx.Ledger0.Query().Where(f.Amount.Equals(0)).OrderBy(f.Id.Asc()).Take(batch).ForUpdate(query.SkipLocked).Do(ctx)
								if err != nil || len(rows) == 0 {
									return err
								}
								for _, r := range rows {
									ids = append(ids, r.Id)
								}
								n, err := tx.Ledger0.Update().Where(f.Id.In(ids...), f.Amount.Equals(0)).Set(f.Amount.Set(1)).DoMany(ctx)
								if err != nil || int(n) != len(ids) {
									return fmt.Errorf("claimed %d updated %d: %v", len(ids), n, err)
								}
								return nil
							})
							if err != nil {
								t.Error(err)
								return
							}
							if len(ids) == 0 {
								return
							}
							select {
							case claimed <- ids:
							case <-ctx.Done():
								t.Error(ctx.Err())
								return
							}
						}
					})
				}
				begin := time.Now()
				close(start)
				group.Wait()
				close(claimed)
				seen := map[int]bool{}
				for ids := range claimed {
					for _, id := range ids {
						if seen[id] {
							t.Fatalf("duplicate claim %d", id)
						}
						seen[id] = true
					}
				}
				var n int
				if err := db.QueryRowContext(ctx, "SELECT count(*) FROM ledger_0 WHERE amount=1").Scan(&n); err != nil || len(seen) != size || n != size {
					t.Fatal(len(seen), n, err)
				}
				t.Logf("workers=%d batch=%d claimed=%d elapsed=%s", workers, batch, n, time.Since(begin))
			})
		}
	}
}

func TestBuilderConflictLoad(t *testing.T) {
	if os.Getenv("GCO_RUN_LIVE") != "builder" {
		return
	}
	for _, pct := range []int{0, 50, 100} {
		db, c := openLedger(t)
		const size = 800
		f := query.Ledger0
		ctx := t.Context()
		input := make([]query.Ledger0CreateInput, size*pct/100)
		// Half of the conflicts have a newer value and must be skipped.
		for i := range input {
			input[i] = query.Ledger0CreateInput{Id: i + 1, Code: fmt.Sprint(i), Tenant: 7, Amount: 2 * (i % 2)}
		}
		if len(input) > 0 {
			if n, err := c.Ledger0.BulkCreate(input).Do(ctx); err != nil || n != int64(len(input)) {
				t.Fatal(n, err)
			}
		}
		var group sync.WaitGroup
		latency := make([]time.Duration, size)
		begin := time.Now()
		for worker := range 8 {
			group.Go(func() {
				for i := worker; i < size; i += 8 {
					start := time.Now()
					row, ok, err := c.Ledger0.UpsertOneIf(ctx, f.Id.Equals(i+1), sampleRow(i+1, 1, fmt.Sprint(i)), []query.Ledger0SetClause{f.Amount.Set(1)}, f.Amount.Lt(1))
					latency[i] = time.Since(start)
					want := i >= len(input) || i%2 == 0
					if err != nil || ok != want || ok != (row != nil) || ok && (row.Amount != 1 || row.Id != i+1) {
						t.Errorf("id=%d row=%v applied=%v err=%v", i+1, row, ok, err)
						return
					}
				}
			})
		}
		group.Wait()
		elapsed := time.Since(begin)
		slices.Sort(latency)
		var n, sum int
		if err := db.QueryRow("SELECT COUNT(*), SUM(amount) FROM ledger_0").Scan(&n, &sum); err != nil || n != size || sum != size+len(input)/2 {
			t.Fatal(n, sum, err)
		}
		t.Logf("conflicts=%d ops=%d ops/s=%.0f p95=%s p99=%s", pct, size, float64(size)/elapsed.Seconds(), latency[95*size/100-1], latency[99*size/100-1])
	}
}

// Exercise both paths that share aggregate validation and column metadata.
// The two projections deliberately group equal amounts from different tenants.
func TestBuilderAggregateProjection(t *testing.T) {
	_, c := openLedger(t)
	ctx := t.Context()
	f := query.Ledger0
	data := []query.Ledger0CreateInput{
		{Id: 1, Tenant: 1, Code: "a", Amount: 7},
		{Id: 2, Tenant: 1, Code: "b", Amount: 7},
		{Id: 3, Tenant: 2, Code: "a", Amount: 7},
		{Id: 4, Tenant: 1, Code: "c", Amount: 9},
		{Id: 5, Tenant: 2, Code: "b", Amount: -5},
	}
	if n, err := c.Ledger0.CreateMany(ctx, data); err != nil || n != int64(len(data)) {
		t.Fatal(n, err)
	}
	opts := []query.Ledger0AggregateOption{
		{Fn: "sum", Field: "amount"}, {Fn: "AVG", Field: "amount"}, {Fn: "MAX", Field: "id"},
	}
	filter := []query.Ledger0WhereClause{f.Amount.Gt(0)}
	agg, err := c.Ledger0.AggregateWhere(ctx, filter, opts...)
	if err != nil || agg == nil || agg.Count != 4 || agg.Sum["amount"] == nil || *agg.Sum["amount"] != 30 ||
		agg.Avg["amount"] == nil || *agg.Avg["amount"] != 7.5 || fmt.Sprint(agg.Max["id"]) != "4" {
		t.Fatalf("aggregate: %+v, %v", agg, err)
	}
	groups, err := c.Ledger0.GroupByWhere(ctx, []string{"tenant", "amount"}, filter, opts...)
	if err != nil || len(groups) != 3 {
		t.Fatal(groups, err)
	}
	want := map[string]int64{"1/7": 2, "2/7": 1, "1/9": 1}
	for _, group := range groups {
		key := fmt.Sprint(group.Group["tenant"], "/", group.Group["amount"])
		avg, sum := group.Avg["amount"], group.Sum["amount"]
		if want[key] != group.Count || group.Count == 0 || avg == nil || sum == nil || fmt.Sprint(*avg) != fmt.Sprint(group.Group["amount"]) || *sum != *avg*float64(group.Count) {
			t.Fatalf("group %s: %+v", key, group)
		}
		delete(want, key)
	}
	empty, err := c.Ledger0.AggregateWhere(ctx, []query.Ledger0WhereClause{f.Id.Equals(-1)}, opts...)
	if err != nil || empty == nil || empty.Count != 0 || empty.Sum["amount"] != nil || empty.Avg["amount"] != nil || empty.Max["id"] != nil {
		t.Fatal(empty, err)
	}
}

func TestBuilderExecAndCounts(t *testing.T) {
	db, c := openLedger(t)
	ctx := t.Context()
	f := query.Ledger0
	key := f.Id.Equals(1)
	mysql := os.Getenv("LEDGER_DRIVER") == "mysql"
	var statements []string
	observed := client.New(db, client.WithSQLObserver(func(_ context.Context, sql string) { statements = append(statements, sql) }))
	for i, amount := range []int{10, 20, 30} {
		statements = nil
		update := []query.Ledger0SetClause{f.Amount.Set(amount)}
		if !mysql {
			update[0] = f.Amount.SetExcluded()
		}
		if i == 2 {
			update = nil
		}
		n, err := observed.Ledger0.UpsertOneExec(ctx, key, sampleRow(1, amount, "one"), update)
		if err != nil || n != []int64{1, 1, 0}[i] {
			t.Fatal(n, err)
		}
		if mysql {
			want := 2
			if i == 2 {
				want = 1
			}
			if len(statements) != want || !strings.HasPrefix(statements[0], "SELECT 1 ") || !strings.HasSuffix(statements[0], " FOR UPDATE") {
				t.Fatal(statements)
			}
		} else if len(statements) != 1 || !strings.HasPrefix(statements[0], "INSERT ") || strings.Contains(statements[0], "RETURNING") {
			t.Fatal(statements)
		}
	}
	create := sampleRow(1, 20, "one")
	compound := f.AND(f.Code.Equals("one"), f.Tenant.Equals(7))
	if n, err := observed.Ledger0.UpsertOneExec(ctx, compound, create, nil); err != nil || n != 0 {
		t.Fatal("matching compound key", n, err)
	}
	for _, tc := range []struct {
		name           string
		where          query.Ledger0WhereClause
		create, update []query.Ledger0SetClause
	}{
		{"wrong id", f.Id.Equals(2), create, []query.Ledger0SetClause{f.Amount.Set(99)}},
		{"missing id", key, create[1:], nil},
		{"duplicate id", key, append(slices.Clone(create), f.Id.Set(1)), nil},
		{"wrong compound key", compound, sampleRow(1, 20, "two"), nil},
		{"non-unique key", f.Tenant.Equals(7), create, nil},
		{"changed key", key, create, []query.Ledger0SetClause{f.Id.Set(2)}},
	} {
		statements = nil
		n, err := observed.Ledger0.UpsertOneExec(ctx, tc.where, tc.create, tc.update)
		if err == nil || n != 0 || len(statements) != 0 {
			t.Fatalf("%s: n=%d err=%v SQL=%v", tc.name, n, err, statements)
		}
		if row, err := observed.Ledger0.UpsertOne(ctx, tc.where, tc.create, tc.update); err == nil || row != nil || len(statements) != 0 {
			t.Fatalf("%s: row=%v err=%v SQL=%v", tc.name, row, err, statements)
		}
	}
	if n, err := c.Ledger0.UpsertOneExec(ctx, f.Id.Equals(2), sampleRow(2, 99, "one"), []query.Ledger0SetClause{f.Amount.Set(99)}); err == nil || n != 0 {
		t.Fatal("wrong unique key", n, err)
	}
	abort := errors.New("rollback")
	err := c.Tx(ctx, func(tx *client.Client) error {
		n, err := tx.Ledger0.UpsertOneExec(ctx, key, sampleRow(1, 88, "one"), []query.Ledger0SetClause{f.Amount.Set(88)})
		if err != nil || n != 1 {
			return fmt.Errorf("update in transaction: %d, %v", n, err)
		}
		return abort
	})
	if !errors.Is(err, abort) {
		t.Fatal(err)
	}
	row, err := c.Ledger0.FindUnique(ctx, key)
	if err != nil || row == nil || row.Amount != 20 {
		t.Fatal(row, err)
	}
	if !mysql {
		row, err = c.Ledger0.UpsertOne(ctx, key, sampleRow(1, 21, "one"), []query.Ledger0SetClause{f.Amount.SetExcluded()})
		if err != nil || row == nil || row.Id != 1 || row.Amount != 21 {
			t.Fatal(row, err)
		}
	}
	if n, err := c.Ledger0.UpsertOneExec(ctx, f.Id.Equals(2), sampleRow(2, row.Amount, "two"), nil); n != 1 || err != nil {
		t.Fatal(n, err)
	}
	var tenant, amount, visits int
	err = c.Ledger0.ScanGroupCounts(ctx, []string{"tenant", "amount"}, []query.Ledger0WhereClause{f.Amount.Gt(0), f.Id.In(1, 2, 3)}, []any{&tenant, &amount}, func(n int64) error {
		visits++
		if tenant != 7 || amount != row.Amount || n != 2 {
			return fmt.Errorf("bad count %d/%d: %d", tenant, amount, n)
		}
		return nil
	})
	if err != nil || visits != 1 {
		t.Fatal(err, visits)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if n, err := c.Ledger0.UpsertOneExec(canceled, key, sampleRow(1, 0, "one"), nil); !errors.Is(err, context.Canceled) || n != 0 {
		t.Fatal(n, err)
	}
}

func TestBuilderExecContendedKey(t *testing.T) {
	_, c := openLedger(t)
	f := query.Ledger0
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range 6 {
		wg.Go(func() {
			<-start
			n, err := c.Ledger0.UpsertOneExec(t.Context(), f.Id.Equals(1), sampleRow(1, i, "same"), []query.Ledger0SetClause{f.Amount.Set(i)})
			if err != nil || n != 1 {
				t.Errorf("upsert %d affected %d: %v", i, n, err)
			}
		})
	}
	close(start)
	wg.Wait()
	if n, err := c.Ledger0.Count(t.Context()); err != nil || n != 1 {
		t.Fatal(n, err)
	}
}

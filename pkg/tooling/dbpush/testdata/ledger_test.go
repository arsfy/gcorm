package ledger_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/arsfy/gcorm/gen/client"
	"github.com/arsfy/gcorm/gen/query"
	_ "github.com/go-sql-driver/mysql"
	_ "github.com/jackc/pgx/v5/stdlib"
	_ "modernc.org/sqlite"
)

func openLedger(t *testing.T) (*sql.DB, *client.Client) {
	t.Helper()
	db, err := sql.Open(os.Getenv("LEDGER_DRIVER"), os.Getenv("LEDGER_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	db.SetMaxOpenConns(8)
	db.SetMaxIdleConns(8)
	if _, err := db.Exec("DELETE FROM ledger_0"); err != nil {
		t.Fatal(err)
	}
	return db, client.New(db)
}

func TestMixedLoad(t *testing.T) {
	db, c := openLedger(t)
	ctx := t.Context()
	versionSQL := "SELECT version()"
	if os.Getenv("LEDGER_DRIVER") == "sqlite" {
		versionSQL = "SELECT sqlite_version()"
	}
	var version string
	if err := db.QueryRow(versionSQL).Scan(&version); err != nil {
		t.Fatal(err)
	}
	t.Logf("database=%s", version)
	const rows, workers, ops = 20000, 8, 1000
	input := make([]query.Ledger0CreateInput, rows)
	for i := range input {
		input[i] = query.Ledger0CreateInput{Id: i + 1, Tenant: i % workers, Code: fmt.Sprintf("订单-%d-🌏", i), Amount: i}
	}
	start := time.Now()
	n, err := c.Ledger0.BulkCreate(input).BatchSize(rows).Do(ctx)
	if err != nil || n != rows {
		t.Fatalf("bulk count=%d error=%v", n, err)
	}
	t.Logf("bulk rows=%d elapsed=%s", rows, time.Since(start))
	latency := make([]time.Duration, workers*ops)
	var group sync.WaitGroup
	gate := make(chan struct{})
	for worker := range workers {
		group.Go(func() {
			<-gate
			for j := range ops {
				// Each worker owns a distinct stripe. Repeated reads include
				// earlier writes without any ambiguity about commit order.
				i := worker + workers*((j*37)%401)
				item := &input[i]
				begin := time.Now()
				key := query.Ledger0.Id.Equals(item.Id)
				if j%5 == 0 {
					item.Amount++
					got, err := c.Ledger0.UpsertOne(ctx, key, []query.Ledger0SetClause{
						query.Ledger0.Id.Set(item.Id), query.Ledger0.Tenant.Set(item.Tenant),
						query.Ledger0.Code.Set(item.Code), query.Ledger0.Amount.Set(item.Amount),
					}, []query.Ledger0SetClause{query.Ledger0.Amount.Set(item.Amount)})
					if err != nil || got == nil || got.Id != item.Id || got.Amount != item.Amount {
						t.Errorf("write id=%d result=%+v error=%v", item.Id, got, err)
						return
					}
				} else {
					got, err := c.Ledger0.FindUnique(ctx, key)
					if err != nil || got == nil || got.Code != item.Code || got.Amount != item.Amount {
						t.Errorf("read id=%d result=%+v error=%v", item.Id, got, err)
						return
					}
				}
				latency[worker*ops+j] = time.Since(begin)
			}
		})
	}
	start = time.Now()
	close(gate)
	group.Wait()
	elapsed := time.Since(start)
	if t.Failed() {
		return
	}
	slices.Sort(latency)
	t.Logf("ops=%d ops/s=%.0f p50=%s p95=%s p99=%s max=%s", len(latency), float64(len(latency))/elapsed.Seconds(),
		latency[len(latency)/2-1], latency[95*len(latency)/100-1], latency[99*len(latency)/100-1], latency[len(latency)-1])
	// Verify all rows independently through database/sql.
	result, err := db.QueryContext(ctx, "SELECT id,tenant,code,amount FROM ledger_0 ORDER BY id")
	if err != nil {
		t.Fatal(err)
	}
	defer result.Close()
	for i, want := range input {
		var got query.Ledger0CreateInput
		if !result.Next() {
			t.Fatalf("missing row %d: %v", i, result.Err())
		}
		if err := result.Scan(&got.Id, &got.Tenant, &got.Code, &got.Amount); err != nil || got != want {
			t.Fatalf("row %d=%+v want %+v error=%v", i, got, want, err)
		}
	}
	if result.Next() || result.Err() != nil {
		t.Fatalf("unexpected extra row or scan error: %v", result.Err())
	}
}

func TestOtherUniqueKey(t *testing.T) {
	db, c := openLedger(t)
	ctx := t.Context()
	if _, err := db.Exec("INSERT INTO ledger_0 VALUES (1,7,'existing',10)"); err != nil {
		t.Fatal(err)
	}
	// The requested id doesn't exist. Only the independent compound key conflicts.
	_, err := c.Ledger0.UpsertOne(ctx, query.Ledger0.Id.Equals(2), []query.Ledger0SetClause{
		query.Ledger0.Id.Set(2), query.Ledger0.Tenant.Set(7), query.Ledger0.Code.Set("existing"), query.Ledger0.Amount.Set(20),
	}, []query.Ledger0SetClause{query.Ledger0.Amount.Set(999)})
	var amount int
	if scanErr := db.QueryRow("SELECT amount FROM ledger_0 WHERE id=1").Scan(&amount); scanErr != nil || amount != 10 || err == nil {
		t.Fatalf("upsert id=2 returned %v, id=1 amount=%d (want 10), scan=%v", err, amount, scanErr)
	}
}

func TestCanceledSavepoint(t *testing.T) {
	db, c := openLedger(t)
	ctx := t.Context()
	err := c.Tx(ctx, func(outer *client.Client) error {
		child, cancel := context.WithCancel(ctx)
		defer cancel()
		err := outer.Tx(child, func(inner *client.Client) error {
			_, err := inner.Ledger0.CreateOne(child, query.Ledger0.Id.Set(1), query.Ledger0.Tenant.Set(1),
				query.Ledger0.Code.Set("canceled"), query.Ledger0.Amount.Set(1))
			cancel()
			return err
		})
		if !errors.Is(err, context.Canceled) {
			return fmt.Errorf("nested Tx returned %v, want cancellation", err)
		}
		_, err = outer.Ledger0.CreateOne(ctx, query.Ledger0.Id.Set(2), query.Ledger0.Tenant.Set(1),
			query.Ledger0.Code.Set("committed"), query.Ledger0.Amount.Set(2))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	var count, sum int
	if err := db.QueryRow("SELECT count(*), sum(id) FROM ledger_0").Scan(&count, &sum); err != nil || count != 1 || sum != 2 {
		t.Fatalf("after inner cancellation and outer commit: count=%d sum(id)=%d want 1,2 error=%v", count, sum, err)
	}
}

// Concurrent writers use the same compound key in reverse declaration order.
func TestContendedKey(t *testing.T) {
	db, c := openLedger(t)
	ctx := t.Context()
	var group sync.WaitGroup
	for k := range 10 {
		code := fmt.Sprintf("hot-%d", k)
		gate := make(chan struct{})
		for worker := range 8 {
			group.Go(func() {
				<-gate
				item, err := c.Ledger0.UpsertOne(ctx, query.Ledger0.AND(query.Ledger0.Code.Equals(code), query.Ledger0.Tenant.Equals(7)),
					[]query.Ledger0SetClause{query.Ledger0.Id.Set(k*10 + worker + 1), query.Ledger0.Tenant.Set(7), query.Ledger0.Code.Set(code), query.Ledger0.Amount.Set(worker)},
					[]query.Ledger0SetClause{query.Ledger0.Amount.Set(worker)})
				if err != nil || item == nil || item.Amount != worker || item.Code != code {
					t.Errorf("writer=%d result=%+v error=%v", worker, item, err)
				}
			})
		}
		close(gate)
		group.Wait()
	}
	var n int
	if err := db.QueryRow("SELECT count(*) FROM ledger_0").Scan(&n); err != nil || n != 10 {
		t.Fatalf("count=%d want 10 error=%v", n, err)
	}
}

func TestFailedBatchSavepoint(t *testing.T) {
	db, c := openLedger(t)
	ctx := t.Context()
	err := c.Tx(ctx, func(outer *client.Client) error {
		_, err := outer.Ledger0.CreateOne(ctx, query.Ledger0.Id.Set(1), query.Ledger0.Tenant.Set(1),
			query.Ledger0.Code.Set("original"), query.Ledger0.Amount.Set(1))
		if err != nil {
			return err
		}
		err = outer.Tx(ctx, func(inner *client.Client) error {
			_, err := inner.Ledger0.BulkCreate([]query.Ledger0CreateInput{
				{Id: 2, Tenant: 1, Code: "first", Amount: 2},
				{Id: 3, Tenant: 1, Code: "second", Amount: 3},
				{Id: 4, Tenant: 1, Code: "original", Amount: 4},
			}).BatchSize(2).Do(ctx)
			return err
		})
		if err == nil {
			return errors.New("duplicate in second batch unexpectedly succeeded")
		}
		_, err = outer.Ledger0.CreateOne(ctx, query.Ledger0.Id.Set(5), query.Ledger0.Tenant.Set(1),
			query.Ledger0.Code.Set("after"), query.Ledger0.Amount.Set(5))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	var n, sum int
	if err := db.QueryRow("SELECT count(*),sum(amount) FROM ledger_0").Scan(&n, &sum); err != nil || n != 2 || sum != 6 {
		t.Fatalf("count=%d sum=%d, want 2,6, error=%v", n, sum, err)
	}
}

// If the database no longer has the savepoint, even a caller that handles
// the nested error must not be able to commit the unprotected writes.
func TestLostSavepoint(t *testing.T) {
	db, c := openLedger(t)
	ctx := t.Context()
	var released bool
	err := c.Tx(ctx, func(outer *client.Client) error {
		err := outer.Tx(ctx, func(inner *client.Client) error {
			if _, err := inner.RawExec(ctx, "INSERT INTO ledger_0 VALUES (1,7,'lost',10)"); err != nil {
				return err
			}
			_, err := inner.RawExec(ctx, "RELEASE SAVEPOINT gco_sp_1")
			released = err == nil
			return err
		})
		if err == nil {
			t.Error("lost savepoint was not detected")
		}
		return nil
	})
	if !released || !errors.Is(err, sql.ErrTxDone) {
		t.Fatalf("released=%v outer error=%v, want aborted transaction", released, err)
	}
	var n int
	if err := db.QueryRow("SELECT count(*) FROM ledger_0").Scan(&n); err != nil || n != 0 {
		t.Fatalf("count=%d want 0 error=%v", n, err)
	}
}

func TestIndependentInserts(t *testing.T) {
	db, c := openLedger(t)
	ctx := t.Context()
	var group sync.WaitGroup
	start := make(chan struct{})
	for worker := range 8 {
		group.Go(func() {
			<-start
			for j := range 20 {
				id := j*8 + worker + 1
				item, err := c.Ledger0.UpsertOne(ctx, query.Ledger0.Id.Equals(id), []query.Ledger0SetClause{
					query.Ledger0.Id.Set(id), query.Ledger0.Tenant.Set(worker), query.Ledger0.Code.Set(fmt.Sprint(id)), query.Ledger0.Amount.Set(id),
				}, nil)
				if err != nil || item == nil || item.Id != id {
					t.Errorf("id=%d result=%+v error=%v", id, item, err)
					return
				}
			}
		})
	}
	close(start)
	group.Wait()
	var n int
	if err := db.QueryRow("SELECT count(*) FROM ledger_0").Scan(&n); err != nil || n != 160 {
		t.Fatalf("count=%d want 160 error=%v", n, err)
	}
}

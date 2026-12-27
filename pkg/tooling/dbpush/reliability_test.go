package dbpush

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arsfy/gcorm/pkg/runtime"
	"github.com/arsfy/gcorm/pkg/runtime/dialect"
	gcoerr "github.com/arsfy/gcorm/pkg/runtime/errors"
)

func openReliabilityDB(t testing.TB, provider string) (*sql.DB, string) {
	t.Helper()
	switch provider {
	case "postgresql":
		p := openPostgresPushDB(t)
		return p.db, p.dsn
	case "mysql":
		return openTestMySQLPushDB(t)
	case "sqlite":
		// Acquire the writer lock at BEGIN, before reading the catalog.
		dsn := "file:" + filepath.ToSlash(filepath.Join(t.TempDir(), "live.db")) +
			"?_pragma=busy_timeout(10000)&_pragma=foreign_keys(1)&_txlock=immediate"
		db, err := sql.Open("sqlite", dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		if _, err := db.Exec("PRAGMA journal_mode=WAL"); err != nil {
			t.Fatal(err)
		}
		return db, dsn
	default:
		t.Fatalf("unknown provider %q", provider)
		return nil, ""
	}
}

func ledgerSchema(provider string, tables int, extra string) string {
	var src strings.Builder
	fmt.Fprintf(&src, "datasource db { provider = %q url = \"unused\" }\n", provider)
	for i := range tables {
		fmt.Fprintf(&src, `model Ledger%d {
  id Int @id
  tenant Int
  code String
  amount Int
  %s
  @@index([tenant, amount])
  @@map("ledger_%d")
}
`, i, extra, i)
	}
	return src.String()
}

// Exercise a failed unique-index build after an additive change. Recovery
// must start from the actual catalog, including partially committed MySQL DDL.
func TestPushUniqueRecovery(t *testing.T) {
	for _, d := range []runtime.Dialect{dialect.PostgreSQL{}, dialect.MySQL{}, dialect.SQLite{}} {
		provider := d.Name()
		t.Run(provider, func(t *testing.T) {
			db, dsn := openReliabilityDB(t, provider)
			initial := ledgerSchema(provider, 1, "")
			pushTriggerSchema(t, db, dsn, initial, false)
			execTriggerSQL(t, db, "INSERT INTO ledger_0 VALUES (1,1,'订单',20),(2,1,'订单',30),(3,2,'订单',40)")
			extra := "memo String?\n  @@unique([tenant, code], name: \"tenant_code\")"
			if provider != "mysql" {
				extra = strings.Replace(extra, ")", `, where: "memo IS NULL")`, 1)
			}
			target := ledgerSchema(provider, 1, extra)
			opts := Options{SchemaFS: triggerFS(target), DatabaseURL: dsn, DryRun: true, AllowDestructive: true}
			plan, err := Push(t.Context(), db, opts)
			if err != nil || len(plan.Statements) < 2 || len(plan.AppliedStatements) != 0 {
				t.Fatalf("preview = %+v, error = %v", plan, err)
			}
			check := func(query string, want int) {
				t.Helper()
				var got int
				if err := db.QueryRow(query).Scan(&got); err != nil || got != want {
					t.Fatalf("%s = %d, want %d, error = %v", query, got, want, err)
				}
			}
			const history = "SELECT count(*) FROM __gco_schema_pushes"
			check(history, 1)
			opts.DryRun = false
			failed, err := Push(t.Context(), db, opts)
			if err == nil || !gcoerr.IsUniqueViolation(d.ClassifyError(err)) {
				t.Fatalf("expected a unique violation during index build, got %v", err)
			}
			t.Logf("expected failure: %v", err)
			check(history, 1)
			check("SELECT sum(amount) FROM ledger_0", 90)
			if provider == "mysql" {
				if failed == nil || len(failed.AppliedStatements) != 1 {
					t.Fatalf("missing committed column change: %+v", failed)
				}
				check("SELECT count(*) FROM ledger_0 WHERE memo IS NULL", 3)
			} else {
				preview, err := Push(t.Context(), db, Options{SchemaFS: triggerFS(initial), DatabaseURL: dsn, DryRun: true})
				if err != nil || !preview.Noop {
					t.Fatalf("failed DDL left drift: %+v, %v", preview, err)
				}
			}
			execTriggerSQL(t, db, "UPDATE ledger_0 SET code='修复' WHERE id=2")
			pushTriggerSchema(t, db, dsn, target, true)
			requireTriggerNoop(t, db, dsn, target)
			check(history, 3)
			if _, err := db.Exec("INSERT INTO ledger_0 (id,tenant,code,amount) VALUES (4,1,'订单',60)"); err == nil || !gcoerr.IsUniqueViolation(d.ClassifyError(err)) {
				t.Fatalf("expected a unique violation after retry, got %v", err)
			}
			if provider != "mysql" {
				execTriggerSQL(t, db, "INSERT INTO ledger_0 VALUES (4,1,'订单',60,'archived')")
				check("SELECT sum(amount) FROM ledger_0 WHERE memo IS NULL", 90)
			}
			check("SELECT count(*) FROM ledger_0 WHERE memo IS NULL", 3)
		})
	}
}

func TestPushConcurrentEvolution(t *testing.T) {
	for _, provider := range []string{"postgresql", "mysql", "sqlite"} {
		t.Run(provider, func(t *testing.T) {
			db, dsn := openReliabilityDB(t, provider)
			db.SetMaxOpenConns(4)
			pushTriggerSchema(t, db, dsn, ledgerSchema(provider, 3, ""), false)
			execTriggerSQL(t, db, "INSERT INTO ledger_0 VALUES (1,1,'original',99)")
			target := ledgerSchema(provider, 3, "memo String?")
			opts := Options{DatabaseURL: dsn, SchemaFS: triggerFS(target)}
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			type outcome struct {
				result *Result
				err    error
			}
			const workers = 8
			start := make(chan struct{})
			done := make(chan outcome, workers)
			for range workers {
				go func() {
					<-start
					res, err := Push(ctx, db, opts)
					done <- outcome{res, err}
				}()
			}
			close(start)
			var applied int
			for range workers {
				out := <-done
				if out.err != nil {
					t.Error(out.err)
				} else if !out.result.Noop {
					applied++
				}
			}
			if applied != 1 {
				t.Errorf("schema applied %d times, want 1", applied)
			}
			requireTriggerNoop(t, db, dsn, target)
			var history, amount int
			if err := db.QueryRow("SELECT (SELECT count(*) FROM __gco_schema_pushes), amount FROM ledger_0 WHERE id=1 AND memo IS NULL").Scan(&history, &amount); err != nil || history != workers+2 || amount != 99 {
				t.Fatalf("history=%d amount=%d error=%v", history, amount, err)
			}
		})
	}
}

func BenchmarkLivePush(b *testing.B) {
	for _, provider := range []string{"postgresql", "mysql", "sqlite"} {
		for _, tables := range []int{1, 20} {
			b.Run(fmt.Sprintf("%s/%d", provider, tables), func(b *testing.B) {
				db, dsn := openReliabilityDB(b, provider)
				opts := Options{DatabaseURL: dsn, SchemaFS: triggerFS(ledgerSchema(provider, tables, "@@unique([tenant, code])"))}
				if _, err := Push(b.Context(), db, opts); err != nil {
					b.Fatal(err)
				}
				for _, mode := range []string{"Preview", "Noop"} {
					b.Run(mode, func(b *testing.B) {
						opts.DryRun = mode == "Preview"
						b.ReportAllocs()
						for b.Loop() {
							r, err := Push(b.Context(), db, opts)
							if err != nil || !r.Noop || len(r.Statements) != 0 {
								b.Fatalf("schema drift: %+v, %v", r, err)
							}
						}
					})
				}
			})
		}
	}
}

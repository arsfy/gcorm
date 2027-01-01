package migrate

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestDeploySQLiteConcurrent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.db")
	dir := sqliteRebuildDir(t, "CREATE TABLE applied (id INTEGER PRIMARY KEY); INSERT INTO applied VALUES (1);")
	testConcurrentDeploy(t, "sqlite", path, dir)
}

func TestDeploySQLiteProcessLock(t *testing.T) {
	const key = "GCO_CHILD_MIGRATION_LOCK_DIR"
	if dir := os.Getenv(key); dir != "" {
		db, err := sql.Open("sqlite", filepath.Join(dir, "app.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		defer cancel()
		if _, err := Deploy(ctx, db, "sqlite", filepath.Join(dir, "migrations")); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("second process did not wait for deployment lock: %v", err)
		}
		return
	}
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	unlock, err := lockSQLiteDeployment(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestDeploySQLiteProcessLock$")
	cmd.Env = append(os.Environ(), key+"="+dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("child deployment: %v\n%s", err, out)
	}
	checkSQLiteMigrationString(t, db, "SELECT count(*) FROM sqlite_schema WHERE name='__gco_migrations'", "0")
}

func TestMySQLMigrateConcurrent(t *testing.T) {
	_, dsn, _ := openTestMySQLMigrationDB(t)
	dir := singleMigrationDir(t, "CREATE TABLE applied (id INT PRIMARY KEY); INSERT INTO applied VALUES (1);")
	testConcurrentDeploy(t, "mysql", dsn, dir)
}

func testConcurrentDeploy(t *testing.T, dialect, dsn, dir string) {
	t.Helper()
	open := func() *sql.DB {
		db, _, err := openMigrateDB(dialect, dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		db.SetMaxOpenConns(1)
		return db
	}
	a := open()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	// Pinning one connection per pool also catches attempts to reacquire a
	// second connection for DDL or history while holding the deployment lock.
	session, err := openMigrationSession(ctx, a, dialect, nil)
	if err != nil {
		t.Fatal(err)
	}
	if dialect == "sqlite" {
		if _, err := a.ExecContext(ctx, "BEGIN EXCLUSIVE"); err != nil {
			t.Fatal(err)
		}
	}
	b := open()
	wait, stop := context.WithTimeout(ctx, 100*time.Millisecond)
	_, waitErr := Deploy(wait, b, dialect, dir)
	stop()
	if dialect == "sqlite" {
		if _, err := a.ExecContext(ctx, "ROLLBACK"); err != nil {
			t.Fatal(err)
		}
	}
	if err := session.close(); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(waitErr, context.DeadlineExceeded) {
		t.Fatalf("deployment did not wait for the lock: %v", waitErr)
	}

	type outcome struct {
		result *DeployResult
		err    error
	}
	done := make(chan outcome, 2)
	start := make(chan struct{})
	for _, db := range []*sql.DB{a, b} {
		go func() {
			<-start
			r, err := Deploy(ctx, db, dialect, dir)
			done <- outcome{r, err}
		}()
	}
	close(start)
	var applied, skipped int
	for range 2 {
		o := <-done
		if o.err != nil {
			t.Error(o.err)
			continue
		}
		applied += len(o.result.Applied)
		skipped += len(o.result.Skipped)
	}
	if applied != 1 || skipped != 1 {
		t.Fatalf("applied %d, skipped %d", applied, skipped)
	}
	var n int
	if err := b.QueryRowContext(ctx, "SELECT COUNT(*) FROM applied").Scan(&n); err != nil || n != 1 {
		t.Fatalf("migration data: %d rows, %v", n, err)
	}
}

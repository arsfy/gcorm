package migrate

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
)

var mysqlMigSeq atomic.Int64

func openTestMySQLMigrationDB(t *testing.T) (*sql.DB, string, string) {
	t.Helper()
	rawDSN := os.Getenv("GCO_TEST_MYSQL_DSN")
	if rawDSN == "" {
		rawDSN = os.Getenv("GCORM_TEST_MYSQL_DSN")
	}
	if rawDSN == "" {
		t.Skip("set GCO_TEST_MYSQL_DSN or GCORM_TEST_MYSQL_DSN to run MySQL migration tests")
	}
	cfg, err := mysql.ParseDSN(rawDSN)
	if err != nil {
		t.Fatalf("parse MySQL DSN: %v", err)
	}
	admin, err := sql.Open("mysql", rawDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close() })

	dbName := fmt.Sprintf("gco_mig_%d_%d", time.Now().UnixNano(), mysqlMigSeq.Add(1))
	if _, err := admin.Exec("CREATE DATABASE `" + dbName + "`"); err != nil {
		t.Fatalf("create database: %v", err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec("DROP DATABASE `" + dbName + "`"); err != nil {
			t.Error(err)
		}
	})

	cfg.DBName = dbName
	cfg.ParseTime = true
	dsn := cfg.FormatDSN()
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })

	// Also build a mysql:// URI to exercise URI-to-DSN normalization in OpenDB.
	uri := fmt.Sprintf("mysql://%s:%s@%s/%s", cfg.User, cfg.Passwd, cfg.Addr, dbName)
	return db, dsn, uri
}

func TestMySQLMigrateDeployStatusAndURINormalization(t *testing.T) {
	db, dsn, mysqlURI := openTestMySQLMigrationDB(t)
	native, provider, err := openMigrateDB("", dsn)
	if err != nil || provider != "mysql" {
		t.Fatalf("detect MySQL DSN: %s %v", provider, err)
	}
	defer native.Close()

	// Verify openMigrateDB normalizes mysql:// URI properly.
	uriDB, dialect, err := openMigrateDB("mysql", mysqlURI)
	if err != nil {
		t.Fatalf("openMigrateDB(mysql://...) error: %v", err)
	}
	defer uriDB.Close()
	if dialect != "mysql" {
		t.Fatalf("dialect = %q, want mysql", dialect)
	}
	if err := uriDB.PingContext(t.Context()); err != nil {
		t.Fatalf("PingContext via normalized mysql:// URI: %v", err)
	}

	schemaDir := t.TempDir()
	migDir := filepath.Join(t.TempDir(), "migrations")
	schemaSrc := `
datasource db {
  provider = "mysql"
  url      = "unused"
}

model User {
  id        Int      @id @default(autoincrement())
  email     String   @unique
  name      String?
  createdAt DateTime @default(now())
  updatedAt DateTime @updatedAt

  @@map("users")
}
`
	if err := os.WriteFile(filepath.Join(schemaDir, "schema.gcorm"), []byte(schemaSrc), 0o644); err != nil {
		t.Fatal(err)
	}

	// Generate initial migration via Diff CLI entrypoint.
	if err := Run([]string{"diff", "--name", "init", "--schema", schemaDir, "--dir", migDir}); err != nil {
		t.Fatalf("migrate diff error: %v", err)
	}

	// Check status before deploy: 1 pending migration.
	statuses, err := Status(t.Context(), db, "mysql", migDir)
	if err != nil {
		t.Fatalf("Status before deploy: %v", err)
	}
	if len(statuses) != 1 || statuses[0].State != "pending" {
		t.Fatalf("status before deploy = %#v, want 1 pending", statuses)
	}

	// First deploy applies the migration.
	res1, err := Deploy(t.Context(), db, "mysql", migDir)
	if err != nil {
		t.Fatalf("Deploy #1 error: %v", err)
	}
	if len(res1.Applied) != 1 || len(res1.Skipped) != 0 {
		t.Fatalf("Deploy #1 = %#v, want 1 applied", res1)
	}

	// Second deploy is idempotent (skips applied migration).
	res2, err := Deploy(t.Context(), db, "mysql", migDir)
	if err != nil {
		t.Fatalf("Deploy #2 error: %v", err)
	}
	if len(res2.Applied) != 0 || len(res2.Skipped) != 1 {
		t.Fatalf("Deploy #2 = %#v, want 1 skipped", res2)
	}

	// Status after deploy reports applied.
	statusesAfter, err := Status(t.Context(), db, "mysql", migDir)
	if err != nil {
		t.Fatalf("Status after deploy: %v", err)
	}
	if len(statusesAfter) != 1 || statusesAfter[0].State != "applied" {
		t.Fatalf("status after deploy = %#v, want 1 applied", statusesAfter)
	}

	// Verify table exists and accepts inserts.
	if _, err := db.ExecContext(t.Context(), "INSERT INTO `users` (`email`, `name`) VALUES ('a@example.com', 'Ada')"); err != nil {
		t.Fatalf("insert into migrated users table: %v", err)
	}
}

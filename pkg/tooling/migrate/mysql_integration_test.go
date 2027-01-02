package migrate

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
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

func TestMySQLMigrateIsolatesSession(t *testing.T) {
	for _, tc := range []struct {
		name, end, status string
		rows              int
	}{
		{"failed", "INSERT INTO probe VALUES (1); COMMIT;", "failed", 0},
		{"unfinished", "", "failed", 0},
		{"committed", "COMMIT;", "applied", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, dsn, _ := openTestMySQLMigrationDB(t)
			db.SetMaxOpenConns(1)
			other, err := sql.Open("mysql", dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer other.Close()
			dir := singleMigrationDir(t, `CREATE TABLE probe(v INT PRIMARY KEY) ENGINE=InnoDB;
SET FOREIGN_KEY_CHECKS = 0;
START TRANSACTION;
INSERT INTO probe VALUES (1);
`+tc.end)
			res, err := Deploy(t.Context(), db, "mysql", dir)
			if (err == nil) != (tc.status == "applied") {
				t.Fatal(res, err)
			}
			for _, pool := range []*sql.DB{other, db} {
				var status string
				var count, fk int
				err := pool.QueryRow("SELECT status, (SELECT COUNT(*) FROM probe), @@foreign_key_checks FROM __gco_migrations WHERE id='rebuild'").Scan(&status, &count, &fk)
				if err != nil || status != tc.status || count != tc.rows || fk != 1 {
					t.Fatalf("status=%q rows=%d foreign_key_checks=%d err=%v", status, count, fk, err)
				}
			}
		})
	}
}

func TestMySQLMigrateCanceledAfterCommit(t *testing.T) {
	db, dsn, _ := openTestMySQLMigrationDB(t)
	db.SetMaxOpenConns(1)
	other, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	dir := singleMigrationDir(t, `CREATE TABLE probe(v INT);
INSERT INTO probe VALUES(1);
DO SLEEP(2);`)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := Deploy(ctx, db, "mysql", dir)
		done <- err
	}()
	// Wait until an independent session observes the implicit commit.
	for {
		var n int
		if err := other.QueryRow("SELECT COUNT(*) FROM probe").Scan(&n); err == nil && n == 1 {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("deployment ended before cancellation: %v", err)
		case <-time.After(10 * time.Millisecond):
		}
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
	var status string
	if err := other.QueryRow("SELECT status FROM __gco_migrations WHERE id='rebuild'").Scan(&status); err != nil || status != "failed" {
		t.Fatal(status, err)
	}
	if _, err := Deploy(t.Context(), other, "mysql", dir); err == nil || !strings.Contains(err.Error(), "failed state") {
		t.Fatalf("replayed interrupted migration: %v", err)
	}
	if err := Resolve(t.Context(), other, "mysql", dir, "rebuild", "applied"); err != nil {
		t.Fatal(err)
	}
	if res, err := Deploy(t.Context(), db, "mysql", dir); err != nil || len(res.Skipped) != 1 {
		t.Fatal(res, err)
	}
}

func TestMySQLMigrateTransactionModes(t *testing.T) {
	for _, tc := range []struct {
		name, params, script, status string
		rows                         int
	}{
		{"rollback", "&autocommit=0", "INSERT INTO probe VALUES(1); ROLLBACK;", "applied", 0},
		{"commit", "&autocommit=0", "INSERT INTO probe VALUES(1); COMMIT;", "applied", 1},
		{"duplicate", "&autocommit=0", "INSERT INTO probe VALUES(1); INSERT INTO probe VALUES(1);", "failed", 0},
		{"unfinished", "&autocommit=0", "INSERT INTO probe VALUES(1);", "failed", 0},
		{"chain", "", "START TRANSACTION; INSERT INTO probe VALUES(1); COMMIT AND CHAIN;", "applied", 1},
		{"commented chain", "", "START TRANSACTION; INSERT INTO probe VALUES(1); COMMIT /* end */ AND CHAIN;", "applied", 1},
		{"default chain", "&completion_type=1", "START TRANSACTION; INSERT INTO probe VALUES(1); COMMIT;", "applied", 1},
		{"change mode", "", "SET autocommit=0; INSERT INTO probe VALUES(1); COMMIT;", "applied", 1},
		{"mode left open", "", "SET autocommit=0; INSERT INTO probe VALUES(1);", "failed", 0},
		{"chained manual", "&autocommit=0&completion_type=1", "INSERT INTO probe VALUES(1); COMMIT;", "applied", 1},
		{"rollback line comment", "&completion_type=1", "START TRANSACTION; INSERT INTO probe VALUES(1); ROLLBACK -- done", "applied", 0},
		{"rollback block comment", "&completion_type=1", "START TRANSACTION; INSERT INTO probe VALUES(1); ROLLBACK /* done */ WORK # end", "applied", 0},
		{"rollback commented savepoint", "", "START TRANSACTION; SAVEPOINT sp; ROLLBACK /* partial */ TO sp -- end", "failed", 0},
		{"rollback chain", "", "START TRANSACTION; INSERT INTO probe VALUES(1); ROLLBACK AND CHAIN;", "applied", 0},
		{"work after chain", "", "START TRANSACTION; INSERT INTO probe VALUES(1); COMMIT AND CHAIN; INSERT INTO probe VALUES(2);", "failed", 1},
		{"savepoint", "", "START TRANSACTION; INSERT INTO probe VALUES(1); SAVEPOINT sp; ROLLBACK TO SAVEPOINT sp;", "failed", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			other, dsn, _ := openTestMySQLMigrationDB(t)
			if _, err := other.Exec("CREATE TABLE probe(v INT PRIMARY KEY) ENGINE=InnoDB"); err != nil {
				t.Fatal(err)
			}
			db, err := sql.Open("mysql", dsn+tc.params)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			db.SetMaxOpenConns(1)
			dir := singleMigrationDir(t, tc.script)
			_, err = Deploy(t.Context(), db, "mysql", dir)
			if (err == nil) != (tc.status == "applied") {
				t.Fatalf("deploy: %v", err)
			}
			check := func(want string) {
				t.Helper()
				var status string
				var rows int
				err := other.QueryRow("SELECT status, (SELECT COUNT(*) FROM probe) FROM __gco_migrations WHERE id='rebuild'").Scan(&status, &rows)
				if err != nil || status != want || rows != tc.rows {
					t.Fatalf("status=%q rows=%d err=%v", status, rows, err)
				}
			}
			check(tc.status)
			if tc.status == "failed" {
				for _, action := range []string{"rolled_back", "applied"} {
					if err := Resolve(t.Context(), db, "mysql", dir, "rebuild", action); err != nil {
						t.Fatal(err)
					}
					check(action)
				}
			}
		})
	}
}

func TestMySQLMigrateRestoresAutocommitBetweenScripts(t *testing.T) {
	other, dsn, _ := openTestMySQLMigrationDB(t)
	db, err := sql.Open("mysql", dsn+"&autocommit=0")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	dir := singleMigrationDir(t, "CREATE TABLE probe(v INT); SET autocommit=1; INSERT INTO probe VALUES(1);")
	next := singleMigrationDir(t, "INSERT INTO probe VALUES(2); ROLLBACK;")
	if err := os.Rename(filepath.Join(next, "rebuild"), filepath.Join(dir, "second")); err != nil {
		t.Fatal(err)
	}
	if result, err := Deploy(t.Context(), db, "mysql", dir); err != nil || len(result.Applied) != 2 {
		t.Fatal(result, err)
	}
	var rows, applied int
	err = other.QueryRow("SELECT (SELECT COUNT(*) FROM probe), COUNT(*) FROM __gco_migrations WHERE status='applied'").Scan(&rows, &applied)
	if err != nil || rows != 1 || applied != 2 {
		t.Fatal(rows, applied, err)
	}
}

func TestMySQLMigrateEnumColumnAttributes(t *testing.T) {
	for _, mode := range []string{"STRICT_TRANS_TABLES", "NO_BACKSLASH_ESCAPES"} {
		t.Run(mode, func(t *testing.T) {
			db, _, _ := openTestMySQLMigrationDB(t)
			db.SetMaxOpenConns(1)
			old := compileMigrateSchema(t, `datasource db { provider="mysql" url="unused" }
enum Role {
 USER
 ADMIN
}
model Item {
 id Int @id
 role Role @default(USER)
 @@map("items")
}`)
			next := compileMigrateSchema(t, `datasource db { provider="mysql" url="unused" }
enum Role {
 USER
 ADMIN
 OWNER
}
model Item {
 id Int @id
 role Role? @default(USER)
 @@map("items")
}`)
			const comment = "it's \\ a; note"
			if _, err := db.Exec("SET SESSION sql_mode='NO_BACKSLASH_ESCAPES'"); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec("CREATE TABLE items(id INT PRIMARY KEY, role ENUM('USER','ADMIN') CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL DEFAULT 'USER' COMMENT 'it''s \\ a; note')"); err != nil {
				t.Fatal(err)
			}
			gen := DDLGenerator{Dialect: "mysql", Schema: next}
			cs := Diff(old, next)
			for i, script := range []string{gen.GenerateUp(cs), gen.GenerateDown(cs)} {
				if _, err := db.Exec("SET SESSION sql_mode='" + mode + "'"); err != nil {
					t.Fatal(err)
				}
				if err := applyMigrationSQL(t.Context(), db, "mysql", script); err != nil {
					t.Fatal(err, script)
				}
				var coll, note, typ, nullable, def string
				err := db.QueryRow("SELECT collation_name,column_comment,column_type,is_nullable,column_default FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='items' AND column_name='role'").Scan(&coll, &note, &typ, &nullable, &def)
				if err != nil || coll != "utf8mb4_bin" || note != comment || strings.Contains(typ, "OWNER") != (i == 0) || (nullable == "YES") != (i == 0) || def != "USER" && def != "'USER'" {
					t.Fatal(coll, note, typ, nullable, def, err)
				}
			}
		})
	}
}

func TestMySQLMigrateMissingEnumColumn(t *testing.T) {
	db, _, _ := openTestMySQLMigrationDB(t)
	if _, err := db.Exec("CREATE TABLE items(id INT PRIMARY KEY)"); err != nil {
		t.Fatal(err)
	}
	schema := compileMigrateSchema(t, `datasource db {provider="mysql" url="unused"}
enum Role {
 USER
 ADMIN
}
model Item {
 id Int @id
 role Role
 @@map("items")
}`)
	gen := DDLGenerator{Dialect: "mysql", Schema: schema}
	stmt := gen.mysqlRefreshEnumColumnsFrom(schema, "Role")
	if err := applyMigrationSQL(t.Context(), db, "mysql", stmt); err == nil || !strings.Contains(err.Error(), "1054") {
		t.Fatal(err)
	}
}

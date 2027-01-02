package migrate

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"modernc.org/sqlite"
)

func sqliteRebuildDir(t *testing.T, body string) string {
	t.Helper()
	return singleMigrationDir(t, sqliteRebuildScript(body))
}

func singleMigrationDir(t *testing.T, script string) string {
	t.Helper()
	dir := t.TempDir()
	mig := filepath.Join(dir, "rebuild")
	if err := os.Mkdir(mig, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mig, "manifest.json"), []byte(`{"id":"rebuild"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mig, "up.sql"), []byte(script), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestDeploySQLiteFailedRebuild(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	applySQLiteMigration(t, db, `PRAGMA foreign_keys = ON;
CREATE TABLE items (id INTEGER PRIMARY KEY, label TEXT);
INSERT INTO items VALUES (1, NULL);`)

	dir := sqliteRebuildDir(t, `CREATE TABLE new_items (id INTEGER PRIMARY KEY, label TEXT NOT NULL);
INSERT INTO new_items SELECT * FROM items;
DROP TABLE items;
ALTER TABLE new_items RENAME TO items;`)
	ctx := t.Context()
	if _, err := Deploy(ctx, db, "sqlite", dir); err == nil || !strings.Contains(err.Error(), "NOT NULL constraint failed") {
		t.Fatalf("Deploy = %v, want failed copy", err)
	}
	checkSQLiteMigrationString(t, db, "PRAGMA foreign_keys", "1")
	checkSQLiteMigrationString(t, db, "PRAGMA legacy_alter_table", "0")
	checkSQLiteMigrationString(t, db, "SELECT count(*) FROM sqlite_schema WHERE name = 'new_items'", "0")

	// Another connection must see a committed failure and be able to write.
	other, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	checkSQLiteMigrationString(t, other, "SELECT status FROM __gco_migrations WHERE id = 'rebuild'", "failed")
	applySQLiteMigration(t, other, "UPDATE items SET label = 'fixed' WHERE id = 1")
	if err := Resolve(ctx, db, "sqlite", dir, "rebuild", "rolled_back"); err != nil {
		t.Fatal(err)
	}
	if _, err := Deploy(ctx, db, "sqlite", dir); err != nil {
		t.Fatal(err)
	}
	checkSQLiteMigrationString(t, other, "SELECT label FROM items WHERE id = 1", "fixed")
}

func TestDeploySQLiteUnfinishedTransaction(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	applySQLiteMigration(t, db, "PRAGMA foreign_keys=ON")
	dir := singleMigrationDir(t, "PRAGMA foreign_keys=OFF; BEGIN IMMEDIATE; CREATE TABLE probe(v INT);")
	if res, err := Deploy(t.Context(), db, "sqlite", dir); err == nil || !strings.Contains(err.Error(), "transaction") || len(res.Applied) != 0 {
		t.Fatalf("Deploy = %v, %v", res, err)
	}
	other, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	for _, pool := range []*sql.DB{db, other} {
		checkSQLiteMigrationString(t, pool, "SELECT count(*) FROM sqlite_schema WHERE name='probe'", "0")
		checkSQLiteMigrationString(t, pool, "SELECT status FROM __gco_migrations", "failed")
	}
	checkSQLiteMigrationString(t, db, "PRAGMA foreign_keys", "1")
	applySQLiteMigration(t, other, "BEGIN IMMEDIATE; ROLLBACK")
}

func TestSQLiteMigrationRestoresSettingsOnSuccess(t *testing.T) {
	db := openSQLiteMigrationDB(t)
	applySQLiteMigration(t, db, "PRAGMA foreign_keys=OFF; PRAGMA legacy_alter_table=ON")
	if _, err := Deploy(t.Context(), db, "sqlite", sqliteRebuildDir(t, "CREATE TABLE probe(v INT);")); err != nil {
		t.Fatal(err)
	}
	checkSQLiteMigrationString(t, db, "PRAGMA foreign_keys", "0")
	checkSQLiteMigrationString(t, db, "PRAGMA legacy_alter_table", "1")
	checkSQLiteMigrationString(t, db, "SELECT status FROM __gco_migrations", "applied")
}

func TestSQLiteMigrationAlreadyRolledBack(t *testing.T) {
	db := openSQLiteMigrationDB(t)
	applySQLiteMigration(t, db, "PRAGMA foreign_keys = OFF; PRAGMA legacy_alter_table = ON; CREATE TABLE items (id INTEGER PRIMARY KEY)")
	script := `PRAGMA foreign_keys = ON;
BEGIN IMMEDIATE;
PRAGMA legacy_alter_table = OFF;
INSERT INTO items VALUES (1);
INSERT OR ROLLBACK INTO items VALUES (1);
COMMIT;`
	if err := applyMigrationSQL(t.Context(), db, "sqlite", script); err == nil || !strings.Contains(err.Error(), "UNIQUE constraint failed") {
		t.Fatalf("expected automatic rollback, got %v", err)
	}
	checkSQLiteMigrationString(t, db, "PRAGMA foreign_keys", "0")
	checkSQLiteMigrationString(t, db, "PRAGMA legacy_alter_table", "1")
	checkSQLiteMigrationString(t, db, "SELECT count(*) FROM items", "0")
}

func setMigrationAuthorizer(t *testing.T, db *sql.DB, fn sqlite.AuthorizerFn) {
	t.Helper()
	conn, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.Raw(func(c any) error {
		return c.(sqlite.AuthorizerRegisterer).RegisterAuthorizer(fn)
	}); err != nil {
		t.Fatal(err)
	}
}

func TestDeploySQLiteCleanupAfterCommit(t *testing.T) {
	for _, fail := range []string{"legacy_alter_table", "foreign_keys", "probe", "readback"} {
		t.Run(fail, func(t *testing.T) {
			db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "app.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			db.SetMaxOpenConns(1)
			dir := sqliteRebuildDir(t, "CREATE TABLE probe(v INTEGER); INSERT INTO probe VALUES (1);")
			committed := false
			setMigrationAuthorizer(t, db, func(action sqlite.AuthorizerActionCode, name, value, _, _ string) sqlite.AuthorizerReturnCode {
				if action == sqlite.AuthTransaction && name == "COMMIT" {
					committed = true
				}
				if committed && ((action == sqlite.AuthPragma && name == fail && value != "") ||
					(fail == "probe" && action == sqlite.AuthTransaction && name == "BEGIN") ||
					(fail == "readback" && action == sqlite.AuthPragma && value == "")) {
					return sqlite.AuthorizerDeny
				}
				return sqlite.AuthorizerOK
			})
			res, err := Deploy(t.Context(), db, "sqlite", dir)
			if !errors.Is(err, errSQLiteCommitted) || len(res.Applied) != 1 {
				t.Fatalf("deploy = %+v, err=%v", res, err)
			}
			if db.Stats().OpenConnections != 0 {
				t.Fatal("pooled failed cleanup session")
			}
			checkSQLiteMigrationString(t, db, "SELECT status FROM __gco_migrations", "applied")
			checkSQLiteMigrationString(t, db, "SELECT count(*) FROM probe", "1")
			if res, err := Deploy(t.Context(), db, "sqlite", dir); err != nil || len(res.Skipped) != 1 {
				t.Fatalf("retry = %+v, err=%v", res, err)
			}
		})
	}
}

func TestDeploySQLiteCanceledRebuild(t *testing.T) {
	db := openSQLiteMigrationDB(t)
	dir := sqliteRebuildDir(t, "CREATE TABLE partial (id INTEGER); INSERT INTO partial VALUES (1);")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	setMigrationAuthorizer(t, db, func(action sqlite.AuthorizerActionCode, name, _, _, _ string) sqlite.AuthorizerReturnCode {
		if action == sqlite.AuthInsert && name == "partial" {
			cancel()
		}
		return sqlite.AuthorizerOK
	})
	if _, err := Deploy(ctx, db, "sqlite", dir); err == nil || ctx.Err() == nil {
		t.Fatalf("expected canceled rebuild, got %v", err)
	}
	checkSQLiteMigrationString(t, db, "PRAGMA foreign_keys", "1")
	checkSQLiteMigrationString(t, db, "PRAGMA legacy_alter_table", "0")
	checkSQLiteMigrationString(t, db, "SELECT count(*) FROM sqlite_schema WHERE name = 'partial'", "0")
	checkSQLiteMigrationString(t, db, "SELECT status FROM __gco_migrations WHERE id = 'rebuild'", "failed")
}

func TestSQLiteMigrationDiscardsUnrestoredConnection(t *testing.T) {
	for _, fail := range []string{"rollback", "foreign_keys"} {
		t.Run(fail, func(t *testing.T) {
			db := openSQLiteMigrationDB(t)
			setMigrationAuthorizer(t, db, func(action sqlite.AuthorizerActionCode, name, value, _, _ string) sqlite.AuthorizerReturnCode {
				if fail == "rollback" && action == sqlite.AuthTransaction && name == "ROLLBACK" {
					return sqlite.AuthorizerDeny
				}
				if fail == "foreign_keys" && action == sqlite.AuthPragma && name == "foreign_keys" && value != "" && value != "OFF" {
					return sqlite.AuthorizerIgnore
				}
				return sqlite.AuthorizerOK
			})
			err := applyMigrationSQL(t.Context(), db, "sqlite", sqliteRebuildScript("INSERT INTO missing VALUES (1);"))
			if err == nil || !strings.Contains(err.Error(), "no such table") || !strings.Contains(err.Error(), fail) {
				t.Fatalf("expected original and cleanup errors, got %v", err)
			}
			if got := db.Stats().OpenConnections; got != 0 {
				t.Fatalf("kept %d connections after failed restore", got)
			}
		})
	}
}

func TestDeployStatusAndResolveSQLite(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "app.db")
	dbURL := "file:" + dbPath
	schemaDir := filepath.Join(dir, "schema")
	migDir := filepath.Join(dir, "migrations")
	if err := os.MkdirAll(schemaDir, 0o755); err != nil {
		t.Fatal(err)
	}

	schemaContent := `datasource db {
  provider = "sqlite"
  url      = "` + dbURL + `"
}

model User {
  id        String   @id
  email     String   @unique
  createdAt DateTime @default(now())
  updatedAt DateTime @updatedAt
}
`
	if err := os.WriteFile(filepath.Join(schemaDir, "schema.gcorm"), []byte(schemaContent), 0o644); err != nil {
		t.Fatal(err)
	}

	// Generate migration #1.
	if err := runDiff([]string{"--name", "init", "--dir", migDir, "--schema", schemaDir}); err != nil {
		t.Fatalf("runDiff: %v", err)
	}

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	ctx := context.Background()

	// Before deploy: status reports pending.
	statuses, err := Status(ctx, db, "sqlite", migDir)
	if err != nil {
		t.Fatalf("Status before deploy: %v", err)
	}
	if len(statuses) != 1 || statuses[0].State != "pending" {
		t.Fatalf("statuses before deploy = %+v, want 1 pending", statuses)
	}
	migID := statuses[0].ID

	// Deploy applies migration #1.
	res, err := Deploy(ctx, db, "sqlite", migDir)
	if err != nil {
		t.Fatalf("Deploy #1: %v", err)
	}
	if len(res.Applied) != 1 || res.Applied[0] != migID {
		t.Fatalf("Deploy #1 result = %+v", res)
	}

	// Verify table exists AND @updatedAt default allows inserting without updated_at.
	if _, err := db.ExecContext(ctx, `INSERT INTO "User" ("id", "email") VALUES ('u1', 'a@example.com')`); err != nil {
		t.Fatalf("INSERT without updated_at should succeed via @updatedAt default: %v", err)
	}

	// Deploy #2 is idempotent (skips applied migration).
	res2, err := Deploy(ctx, db, "sqlite", migDir)
	if err != nil {
		t.Fatalf("Deploy #2: %v", err)
	}
	if len(res2.Applied) != 0 || len(res2.Skipped) != 1 {
		t.Fatalf("Deploy #2 result = %+v, want 0 applied, 1 skipped", res2)
	}

	// Status reports applied.
	statuses, err = Status(ctx, db, "sqlite", migDir)
	if err != nil {
		t.Fatalf("Status after deploy: %v", err)
	}
	if len(statuses) != 1 || statuses[0].State != "applied" {
		t.Fatalf("statuses after deploy = %+v, want applied", statuses)
	}

	// Tampering with up.sql triggers checksum_mismatch.
	upPath := filepath.Join(migDir, migID, "up.sql")
	origUp, err := os.ReadFile(upPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(upPath, append(origUp, []byte("\n-- tampered\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Deploy(ctx, db, "sqlite", migDir); err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("Deploy after tamper error = %v, want checksum mismatch", err)
	}
	statuses, err = Status(ctx, db, "sqlite", migDir)
	if err != nil || statuses[0].State != "checksum_mismatch" {
		t.Fatalf("Status after tamper = %+v, err=%v", statuses, err)
	}
	if err := os.WriteFile(upPath, origUp, 0o644); err != nil {
		t.Fatal(err)
	}

	// Add a broken migration #2 to test failed tracking + resolve recovery.
	brokenDir := filepath.Join(migDir, "20990101_000000_broken")
	if err := os.MkdirAll(brokenDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(brokenDir, "manifest.json"), []byte(`{"id":"20990101_000000_broken"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(brokenDir, "up.sql"), []byte(`INVALID SQL STATEMENT;`), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := Deploy(ctx, db, "sqlite", migDir); err == nil {
		t.Fatal("expected Deploy to fail on invalid SQL")
	}
	// Subsequent deploy must refuse while migration is in failed state.
	if _, err := Deploy(ctx, db, "sqlite", migDir); err == nil || !strings.Contains(err.Error(), "failed state") {
		t.Fatalf("subsequent Deploy error = %v, want failed state block", err)
	}

	// Fix SQL and resolve as rolled_back, then deploy succeeds.
	if err := os.WriteFile(filepath.Join(brokenDir, "up.sql"), []byte(`ALTER TABLE "User" ADD COLUMN "bio" TEXT;`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Resolve(ctx, db, "sqlite", migDir, "20990101_000000_broken", "rolled_back"); err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	res3, err := Deploy(ctx, db, "sqlite", migDir)
	if err != nil {
		t.Fatalf("Deploy after resolve: %v", err)
	}
	if len(res3.Applied) != 1 || res3.Applied[0] != "20990101_000000_broken" {
		t.Fatalf("Deploy after resolve = %+v", res3)
	}
}

func TestNormalizeMySQLMigrateURL(t *testing.T) {
	got, err := normalizeMySQLMigrateURL("mysql://root:secret@127.0.0.1:13306/app?parseTime=true")
	if err != nil {
		t.Fatalf("normalizeMySQLMigrateURL error = %v", err)
	}
	want := "root:secret@tcp(127.0.0.1:13306)/app?parseTime=true"
	if got != want {
		t.Fatalf("normalizeMySQLMigrateURL = %q, want %q", got, want)
	}
	// Driver DSN passes through unchanged.
	dsn := "root:secret@tcp(127.0.0.1:3306)/app"
	got2, err := normalizeMySQLMigrateURL(dsn)
	if err != nil || got2 != dsn {
		t.Fatalf("passthrough = (%q, %v), want %q", got2, err, dsn)
	}
}

func TestDeploySQLiteCancelAfterCommit(t *testing.T) {
	for _, script := range []string{
		"BEGIN IMMEDIATE; INSERT INTO probe VALUES (1); COMMIT;",
		"BEGIN; COMMIT; INSERT INTO probe VALUES (1);",
	} {
		t.Run(script, func(t *testing.T) {
			db := openSQLiteMigrationDB(t)
			applySQLiteMigration(t, db, "CREATE TABLE probe(v INTEGER)")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			begins := 0
			setMigrationAuthorizer(t, db, func(action sqlite.AuthorizerActionCode, name, _, _, _ string) sqlite.AuthorizerReturnCode {
				if action == sqlite.AuthTransaction && name == "BEGIN" {
					begins++
					if begins == 2 {
						cancel() // The script committed. Cleanup is probing the connection.
					}
				}
				return sqlite.AuthorizerOK
			})
			dir := singleMigrationDir(t, script)
			if _, err := Deploy(ctx, db, "sqlite", dir); err != nil || ctx.Err() == nil {
				t.Fatalf("deploy after commit: %v, context: %v", err, ctx.Err())
			}
			checkSQLiteMigrationString(t, db, "SELECT status FROM __gco_migrations", "applied")
			if res, err := Deploy(t.Context(), db, "sqlite", dir); err != nil || len(res.Skipped) != 1 {
				t.Fatal(res, err)
			}
			checkSQLiteMigrationString(t, db, "SELECT COUNT(*) FROM probe", "1")
		})
	}
}

func TestDeploySQLiteHistoryFailure(t *testing.T) {
	const insert = "INSERT INTO probe VALUES(1);"
	for _, tc := range []struct{ name, script, rows string }{
		{"ordinary", insert, "0"},
		{"generated rebuild", sqliteRebuildScript(insert), "0"},
		{"custom", "BEGIN; " + insert + " COMMIT;", "0"},
		{"outside transaction", "BEGIN; COMMIT; " + insert, "1"},
		{"multiple commits", sqliteRebuildScript(insert + " COMMIT; BEGIN;"), "1"},
	} {
		db := openSQLiteMigrationDB(t)
		applySQLiteMigration(t, db, CreateMigrationsTable("sqlite"))
		applySQLiteMigration(t, db, "CREATE TABLE probe(v INTEGER)")
		applySQLiteMigration(t, db, "CREATE TRIGGER reject_success BEFORE INSERT ON __gco_migrations WHEN NEW.status='applied' BEGIN SELECT RAISE(ABORT, 'history unavailable'); END")
		dir := singleMigrationDir(t, tc.script)
		if _, err := Deploy(t.Context(), db, "sqlite", dir); err == nil || !strings.Contains(err.Error(), "history unavailable") {
			t.Fatalf("%s: %v", tc.name, err)
		}
		checkSQLiteMigrationString(t, db, "SELECT COUNT(*) FROM probe", tc.rows)
		checkSQLiteMigrationString(t, db, "SELECT status FROM __gco_migrations", "failed")
		if _, err := Deploy(t.Context(), db, "sqlite", dir); err == nil || !strings.Contains(err.Error(), "failed state") {
			t.Fatal(err)
		}
	}
}

func TestIncompleteMigrationRequiresManifest(t *testing.T) {
	db := openSQLiteMigrationDB(t)
	dir := t.TempDir()
	sub := filepath.Join(dir, "manual")
	if err := os.Mkdir(sub, 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := loadLocalMigrations(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "up.sql"), []byte("CREATE TABLE t(v int);"), 0644); err != nil {
		t.Fatal(err)
	}
	_, deployErr := Deploy(t.Context(), db, "sqlite", dir)
	_, diffErr := loadPreviousSchema(dir)
	for _, err := range []error{deployErr, diffErr, runDeploy([]string{"--dir", dir})} {
		if err == nil || !strings.Contains(err.Error(), "manifest.json") || !strings.Contains(err.Error(), "manual") {
			t.Fatal(err)
		}
	}
	checkSQLiteMigrationString(t, db, "SELECT count(*) FROM sqlite_schema WHERE name='__gco_migrations'", "0")
}

func TestResolveSingleDirectory(t *testing.T) {
	db := openSQLiteMigrationDB(t)
	dir := singleMigrationDir(t, "SELECT 1;")
	for _, id := range []string{"", ".", "..", "../rebuild", "a/../rebuild", "a\\b", "/tmp", "C:other", "a\x00b"} {
		if err := Resolve(t.Context(), db, "sqlite", dir, id, "applied"); err == nil {
			t.Fatalf("accepted %q", id)
		}
		if err := runResolve([]string{"--applied", id, "--dir", dir}); err == nil {
			t.Fatalf("CLI accepted %q", id)
		}
	}
	checkSQLiteMigrationString(t, db, "SELECT count(*) FROM sqlite_schema WHERE name='__gco_migrations'", "0")
	if err := Resolve(t.Context(), db, "sqlite", dir, "v1.2-fix", "rolled_back"); err != nil {
		t.Fatal(err)
	}
}

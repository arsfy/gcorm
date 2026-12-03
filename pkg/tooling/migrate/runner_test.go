package migrate

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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

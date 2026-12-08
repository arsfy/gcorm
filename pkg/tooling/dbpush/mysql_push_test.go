package dbpush

import (
	"database/sql"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
)

var mysqlPushSeq atomic.Int64

func openTestMySQLPushDB(t *testing.T) (*sql.DB, string) {
	t.Helper()
	rawDSN := os.Getenv("GCO_TEST_MYSQL_DSN")
	if rawDSN == "" {
		rawDSN = os.Getenv("GCORM_TEST_MYSQL_DSN")
	}
	if rawDSN == "" {
		t.Skip("set GCO_TEST_MYSQL_DSN or GCORM_TEST_MYSQL_DSN to run MySQL db push tests")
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

	dbName := fmt.Sprintf("gco_push_%d_%d", time.Now().UnixNano(), mysqlPushSeq.Add(1))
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
	return db, dsn
}

func TestPushMySQLIdempotentWithEnumAndEvolution(t *testing.T) {
	db, dsn := openTestMySQLPushDB(t)

	initial := `
datasource db {
  provider = "mysql"
  url      = "unused"
}

enum Role {
  USER
  ADMIN
}

model User {
  id        String   @id @default(cuid())
  email     String   @unique
  name      String?
  role      Role     @default(USER)
  createdAt DateTime @default(now())
  updatedAt DateTime @updatedAt
  posts     Post[]

  @@map("users")
}

model Post {
  id       String @id @default(cuid())
  title    String
  authorId String
  author   User   @relation(fields: [authorId], references: [id])

  @@index([authorId])
  @@map("posts")
}
`
	// First push creates tables, indexes, and foreign keys.
	res1, err := Push(t.Context(), db, Options{
		SchemaFS:    triggerFS(initial),
		DatabaseURL: dsn,
	})
	if err != nil {
		t.Fatalf("initial MySQL Push() error: %v", err)
	}
	if res1.Noop {
		t.Fatal("initial Push() reported Noop, want applied changes")
	}

	// Second push of identical schema (including enum) must be strict Noop.
	res2, err := Push(t.Context(), db, Options{
		SchemaFS:    triggerFS(initial),
		DatabaseURL: dsn,
	})
	if err != nil {
		t.Fatalf("second MySQL Push() error: %v", err)
	}
	if !res2.Noop {
		t.Fatalf("second Push() was not Noop; applied: %v", res2.AppliedStatements)
	}

	// Additive schema evolution (new nullable column + index).
	evolved := strings.Replace(initial, "  name      String?\n", "  name      String?\n  bio       String?\n", 1)
	res3, err := Push(t.Context(), db, Options{
		SchemaFS:    triggerFS(evolved),
		DatabaseURL: dsn,
	})
	if err != nil {
		t.Fatalf("additive MySQL Push() error: %v", err)
	}
	if res3.Noop {
		t.Fatal("additive Push() reported Noop, want added column")
	}

	// Third push of evolved schema must be Noop again.
	res4, err := Push(t.Context(), db, Options{
		SchemaFS:    triggerFS(evolved),
		DatabaseURL: dsn,
	})
	if err != nil {
		t.Fatalf("post-evolution MySQL Push() error: %v", err)
	}
	if !res4.Noop {
		t.Fatalf("post-evolution Push() was not Noop; applied: %v", res4.AppliedStatements)
	}

	// Destructive change (dropping bio column) must be refused without AllowDestructive.
	_, err = Push(t.Context(), db, Options{
		SchemaFS:    triggerFS(initial),
		DatabaseURL: dsn,
	})
	if err == nil || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("expected destructive push refusal, got %v", err)
	}
}

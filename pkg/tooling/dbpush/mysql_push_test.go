package dbpush

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"

	"github.com/arsfy/gcorm/pkg/schema/ir"
)

var mysqlPushSeq atomic.Int64

func openTestMySQLPushDB(t testing.TB) (*sql.DB, string) {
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

func mysqlPushConn(t *testing.T, db *sql.DB) *sql.Conn {
	t.Helper()
	conn, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

func TestPushMySQLLockScope(t *testing.T) {
	a, _ := openTestMySQLPushDB(t)
	b, _ := openTestMySQLPushDB(t)
	first, second := mysqlPushConn(t, a), mysqlPushConn(t, b)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	name, err := acquireMySQLPushLock(ctx, first)
	if err != nil {
		t.Fatal(err)
	}
	other, err := acquireMySQLPushLock(ctx, second)
	if err != nil || name == other {
		t.Fatalf("unrelated databases blocked each other: %q %q %v", name, other, err)
	}
	if err := releaseMySQLPushLock(ctx, second, other); err != nil {
		t.Fatal(err)
	}
	var got int
	if err := second.QueryRowContext(ctx, "SELECT GET_LOCK(?, 0)", name).Scan(&got); err != nil || got != 0 {
		t.Fatalf("concurrent lock = %d, err = %v", got, err)
	}
	if _, err := first.ExecContext(ctx, "USE information_schema"); err != nil {
		t.Fatal(err)
	}
	if err := releaseMySQLPushLock(ctx, first, name); err != nil {
		t.Fatal(err)
	}
}

func TestPushMySQLLockCleanup(t *testing.T) {
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	expired, stop := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer stop()
	for _, ctx := range []context.Context{canceled, expired} {
		t.Run(ctx.Err().Error(), func(t *testing.T) {
			db, _ := openTestMySQLPushDB(t)
			conn, other := mysqlPushConn(t, db), mysqlPushConn(t, db)
			lock, err := acquireMySQLPushLock(t.Context(), conn)
			if err != nil {
				t.Fatal(err)
			}
			if err := releaseMySQLPushLock(ctx, conn, lock); err != nil {
				t.Errorf("release after %v: %v", ctx.Err(), err)
			}
			if err := conn.PingContext(t.Context()); err != nil {
				t.Errorf("discarded a healthy session: %v", err)
			}
			// MySQL permits recursive acquisition on the same session.
			var got int
			if err := other.QueryRowContext(t.Context(), "SELECT GET_LOCK(?, 0)", lock).Scan(&got); err != nil || got != 1 {
				t.Fatalf("second session GET_LOCK = %d, err = %v", got, err)
			}
			if err := releaseMySQLPushLock(t.Context(), other, lock); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestPushMySQLDiscardsUnconfirmedUnlock(t *testing.T) {
	for _, name := range []string{"missing lock", "different owner", "no result"} {
		t.Run(name, func(t *testing.T) {
			db, _ := openTestMySQLPushDB(t)
			ctx := t.Context()
			conn := mysqlPushConn(t, db)
			var lock string
			var err error
			switch name {
			case "missing lock":
				lock = "gco_dbpush_missing"
			case "different owner":
				other := mysqlPushConn(t, db)
				lock, err = acquireMySQLPushLock(ctx, other)
				if err != nil {
					t.Fatal(err)
				}
				defer releaseMySQLPushLock(ctx, other, lock)
			case "no result":
				lock, err = acquireMySQLPushLock(ctx, conn)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := conn.ExecContext(ctx, "SET SESSION sql_select_limit = 0"); err != nil {
					t.Fatal(err)
				}
			}
			err = releaseMySQLPushLock(ctx, conn, lock)
			if err == nil || name == "no result" && !errors.Is(err, sql.ErrNoRows) {
				t.Errorf("unexpected unlock result: %v", err)
			}
			if err := conn.PingContext(ctx); !errors.Is(err, sql.ErrConnDone) {
				t.Fatalf("session not discarded: %v", err)
			}
		})
	}
}

func TestPushMySQLRejectsInvalidChangeset(t *testing.T) {
	db, dsn := openTestMySQLPushDB(t)
	// An incomplete seed produces a planner error with no structural changes.
	target := &ir.Schema{Seeds: []*ir.Seed{{Name: "invalid"}}}
	result, err := pushCompiledMySQL(t.Context(), db, target, "test", dsn, pushOptions{})
	if err == nil || !strings.Contains(err.Error(), "no executable DML") || result != nil {
		t.Fatalf("expected planner error before noop, got %+v, %v", result, err)
	}
	var tables int
	if err := db.QueryRow("SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = DATABASE()").Scan(&tables); err != nil || tables != 0 {
		t.Fatalf("unexpected tables after failed planning: %d, %v", tables, err)
	}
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
	requireEmbeddedRefusal(t, err, "DropColumn users.bio [destructive]")
}

func TestPushMySQLEnumAttributes(t *testing.T) {
	db, dsn := openTestMySQLPushDB(t)
	const schema = `datasource db {provider="mysql" url="unused"}
enum Role {
 USER
 ADMIN
}
model Item {
 id Int @id
 role Role @default(USER)
 @@map("items")
}`
	pushTriggerSchema(t, db, dsn, schema, false)
	execTriggerSQL(t, db, "ALTER TABLE items MODIFY role ENUM('USER','ADMIN') CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL DEFAULT 'USER' COMMENT 'do not lose'")
	next := strings.Replace(schema, " ADMIN", " ADMIN\n OWNER", 1)
	pushTriggerSchema(t, db, dsn, next, true)
	requireTriggerNoop(t, db, dsn, next)
	var got string
	if err := db.QueryRow("SELECT CONCAT(collation_name,'/',column_comment) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='items' AND column_name='role'").Scan(&got); err != nil || got != "utf8mb4_bin/do not lose" {
		t.Fatal(got, err)
	}
}

func TestPushMySQLImplicitForeignKeyIndex(t *testing.T) {
	db, dsn := openTestMySQLPushDB(t)
	const schema = `datasource db {provider="mysql" url="unused"}
model User {
 id Int @id
 orders Order[]
}
model Order {
 id Int @id
 userId Int @map("user_id")
 user User @relation(fields:[userId],references:[id])
}`
	pushTriggerSchema(t, db, dsn, schema, false)
	requireTriggerNoop(t, db, dsn, schema)
	execTriggerSQL(t, db, "CREATE INDEX manual ON `Order`(id,user_id)")
	_, err := Push(t.Context(), db, Options{SchemaFS: triggerFS(schema), DatabaseURL: dsn})
	requireEmbeddedRefusal(t, err, "DropIndex Order.manual")
}

func TestPushMySQLNoDatabase(t *testing.T) {
	_, dsn := openTestMySQLPushDB(t)
	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.DBName = ""
	db, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	conn := mysqlPushConn(t, db)
	if _, err := acquireMySQLPushLock(t.Context(), conn); err == nil || !strings.Contains(err.Error(), "no default MySQL database selected") {
		t.Fatal(err)
	}
}

func TestPushMySQLNullDefaults(t *testing.T) {
	db, dsn := openTestMySQLPushDB(t)
	const schema = `datasource db {provider="mysql" url="unused"}
model Item {
 id Int @id
 optional String?
 literal String? @default("NULL")
}`
	pushTriggerSchema(t, db, dsn, schema, false)
	requireTriggerNoop(t, db, dsn, schema)
	live, err := IntrospectDatabase(t.Context(), db, "mysql", nil, dsn)
	if err != nil {
		t.Fatal(err)
	}
	item := findSQLiteTargetModel(live, "Item")
	if item == nil || findFieldByColumn(item, "optional").Default != nil {
		t.Fatal(item)
	}
	if def := findFieldByColumn(item, "literal").Default; def == nil || def.Value != "NULL" || !def.IsString {
		t.Fatalf("%+v", def)
	}
}

func TestPushMySQLTypedDefaults(t *testing.T) {
	db, dsn := openTestMySQLPushDB(t)
	const schema = `datasource db {provider="mysql" url="unused"}
model Counter {
 id Int @id
 total Int @default(0)
 quota BigInt @default(1)
 label String @default("0")
 code String @default("1")
 hidden Boolean @default(false)
 enabled Boolean @default(true)
 @@map("counters")
}`
	pushTriggerSchema(t, db, dsn, schema, false)
	requireTriggerNoop(t, db, dsn, schema)
}

func TestPushMySQLEmptyDefault(t *testing.T) {
	db, dsn := openTestMySQLPushDB(t)
	const plain = `datasource db {provider="mysql" url="unused"}
model Item {
 id Int @id
 note String?
 @@map("items")
}`
	empty := strings.Replace(plain, "note String?", `note String? @default("")`, 1)
	pushTriggerSchema(t, db, dsn, plain, false)
	for _, schema := range []string{empty, plain} {
		if pushTriggerSchema(t, db, dsn, schema, true).Noop {
			t.Fatal("changing between no default and an empty default was ignored")
		}
		requireTriggerNoop(t, db, dsn, schema)
	}
}

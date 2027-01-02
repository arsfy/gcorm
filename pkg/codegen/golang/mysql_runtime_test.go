package golang

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/arsfy/gcorm/pkg/schema/compiler"
	"github.com/arsfy/gcorm/pkg/schema/parser"
)

// TestGeneratedClientMySQLCompiles verifies the MySQL generated client and its
// E2E test suite always compile cleanly even when no MySQL server is configured.
func TestGeneratedClientMySQLCompiles(t *testing.T) {
	dir := writeMySQLGeneratedTestProject(t)
	cmd := exec.Command("go", "test", "-c", "./gen/client")
	cmd.Dir = dir
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generated MySQL E2E test failed to compile: %v\n%s", err, output)
	}
}

// TestGeneratedClientMySQLRuntime compiles and runs a generated client with
// -race against a live MySQL database when GCO_TEST_MYSQL_DSN or
// GCORM_TEST_MYSQL_DSN is set.
func TestGeneratedClientMySQLRuntime(t *testing.T) {
	dsn := os.Getenv("GCO_TEST_MYSQL_DSN")
	if dsn == "" {
		dsn = os.Getenv("GCORM_TEST_MYSQL_DSN")
	}
	if dsn == "" {
		t.Skip("GCO_TEST_MYSQL_DSN / GCORM_TEST_MYSQL_DSN not set")
	}

	dir := writeMySQLGeneratedTestProject(t)
	cmd := exec.Command("go", "test", "-race", "-v", "./gen/client", "-run", "TestMySQLGeneratedClient")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GCO_TEST_MYSQL_DSN="+dsn)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("generated MySQL E2E tests failed: %v\n%s", err, output)
	}
}

func TestGeneratedClientTemplateFallbackMySQL(t *testing.T) {
	original := clientTmpl
	clientTmpl += "\n"
	defer func() { clientTmpl = original }()
	TestGeneratedClientMySQLRuntime(t)
}

func writeMySQLGeneratedTestProject(t *testing.T) string {
	t.Helper()
	schemaSrc := `
datasource db {
  provider = "mysql"
  url      = "unused"
}

generator client {
  provider = "gco-go"
  output   = "./gen"
  package  = "db"
}

enum Role {
  USER
  ADMIN @map("admin")
}

model User {
  id        Int      @id @default(autoincrement())
  code      String   @unique @default(cuid())
  email     String   @unique
  name      String?
  role      Role     @default(USER)
  score     Int      @default(0)
  posts     Post[]
  createdAt DateTime @default(now())
  updatedAt DateTime @updatedAt

  @@map("users")
}

model Post {
  id        String   @id @default(cuid())
  title     String
  published Boolean  @default(false)
  authorId  Int?
  author    User?    @relation(fields: [authorId], references: [id])
  createdAt DateTime @default(now())
  updatedAt DateTime @updatedAt

  @@map("posts")
}
`
	ds, err := parser.ParseMulti(map[string][]byte{"schema.gcorm": []byte(schemaSrc)})
	if err != nil {
		t.Fatalf("ParseMulti error: %v", err)
	}
	compiled := compiler.Compile(ds)
	if compiled.HasErrors() {
		t.Fatalf("Compile errors: %v", compiled.Errors)
	}

	dir := t.TempDir()
	writeGeneratedTestModule(t, dir)

	gen := NewGenerator(compiled.Schema, WithModulePath("example.com/gentest/gen"))
	files, err := gen.Generate()
	if err != nil {
		t.Fatalf("Generate() error: %v", err)
	}
	for _, f := range files {
		fullPath := filepath.Join(dir, "gen", f.Path)
		if err := os.MkdirAll(filepath.Dir(fullPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(fullPath, f.Content, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	testPath := filepath.Join(dir, "gen", "client", "mysql_e2e_test.go")
	if err := os.WriteFile(testPath, []byte(generatedMySQLE2ETestSource), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

const generatedMySQLE2ETestSource = `package client_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"os"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"

	"example.com/gentest/gen/client"
	"example.com/gentest/gen/model"
	"example.com/gentest/gen/query"
)

func openTestMySQLClient(t *testing.T, opts ...client.Option) *client.Client {
	t.Helper()
	rawDSN := os.Getenv("GCO_TEST_MYSQL_DSN")
	cfg, err := mysql.ParseDSN(rawDSN)
	if err != nil {
		t.Fatalf("parse MySQL DSN: %v", err)
	}
	admin, err := sql.Open("mysql", rawDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close() })

	dbName := fmt.Sprintf("gco_client_%d", time.Now().UnixNano())
	if _, err := admin.Exec("CREATE DATABASE ` + "`" + `" + dbName + "` + "`" + `"); err != nil {
		t.Fatalf("CREATE DATABASE: %v", err)
	}
	t.Cleanup(func() { _, _ = admin.Exec("DROP DATABASE ` + "`" + `" + dbName + "` + "`" + `") })

	cfg.DBName = dbName
	cfg.ParseTime = true
	db, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	ddl := []string{
		` + "`" + `CREATE TABLE users (
			id INT NOT NULL AUTO_INCREMENT PRIMARY KEY,
			code VARCHAR(191) NOT NULL UNIQUE,
			email VARCHAR(191) NOT NULL UNIQUE,
			name VARCHAR(191),
			role ENUM('USER', 'admin') NOT NULL DEFAULT 'USER',
			score INT NOT NULL DEFAULT 0,
			created_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
			updated_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3)
		) ENGINE=InnoDB` + "`" + `,
		` + "`" + `CREATE TABLE posts (
			id VARCHAR(191) NOT NULL PRIMARY KEY,
			title VARCHAR(191) NOT NULL,
			published TINYINT(1) NOT NULL DEFAULT 0,
			author_id INT,
			created_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
			updated_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
			CONSTRAINT posts_author_fk FOREIGN KEY (author_id) REFERENCES users(id)
		) ENGINE=InnoDB` + "`" + `,
	}
	for _, stmt := range ddl {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("DDL failed: %v", err)
		}
	}
	return client.New(db, append([]client.Option{client.WithDialect("mysql")}, opts...)...)
}

func TestMySQLGeneratedClientLikeNoBackslashEscapes(t *testing.T) {
	c := openTestMySQLClient(t)
	c.DB().SetMaxOpenConns(1)
	ctx := t.Context()
	if _, err := c.DB().ExecContext(ctx, "SET SESSION sql_mode='NO_BACKSLASH_ESCAPES'"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.DB().ExecContext(ctx, "INSERT INTO posts(id,title) VALUES (?,?),(?,?)", "1", "50%_off\\sale", "2", "50XYoff\\sale"); err != nil {
		t.Fatal(err)
	}
	f := query.Post.Title
	for _, filter := range []query.PostWhereClause{f.Contains("%_off\\"), f.StartsWith("50%_"), f.EndsWith("_off\\sale")} {
		hits, err := c.Post.Query().Where(filter).Do(ctx)
		if err != nil || len(hits) != 1 || hits[0].Id != "1" {
			t.Fatalf("LIKE %v = %+v, err=%v", filter, hits, err)
		}
	}
}

func TestMySQLGeneratedClientExecRowsAffected(t *testing.T) {
	for _, found := range []bool{false, true} {
		t.Run(fmt.Sprintf("clientFoundRows=%t", found), func(t *testing.T) {
			cfg, err := mysql.ParseDSN(os.Getenv("GCO_TEST_MYSQL_DSN"))
			if err != nil {
				t.Fatal(err)
			}
			cfg.ClientFoundRows = found
			t.Setenv("GCO_TEST_MYSQL_DSN", cfg.FormatDSN())
			c := openTestMySQLClient(t)
			f := query.User
			key := f.Email.Equals("exec@example.test")
			stamp := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			create := []query.UserSetClause{f.Email.Set("exec@example.test"), f.Score.Set(5), f.UpdatedAt.Set(stamp)}
			update := []query.UserSetClause{f.Score.Set(5), f.UpdatedAt.Set(stamp)}
			var same int64
			if found {
				same = 1
			}
			for _, want := range []int64{1, same} {
				n, err := c.User.UpsertOneExec(t.Context(), key, create, update)
				if err != nil || n != want {
					t.Fatalf("affected=%d, want %d, err=%v", n, want, err)
				}
			}
			if n, err := c.User.UpsertOneExec(t.Context(), key, create, nil); err != nil || n != 0 {
				t.Fatal(n, err)
			}
		})
	}
}

func TestMySQLGeneratedClientRawAutoKey(t *testing.T) {
	c := openTestMySQLClient(t)
	ctx, f := t.Context(), query.User
	for _, v := range []any{"0", []byte("0"), "00", float64(0)} {
		key, set := f.Id.Equals(0), f.Id.Set(0)
		key.Value, set.Value = v, v
		create := []query.UserSetClause{set, f.Email.Set("raw@x")}
		if n, err := c.User.UpsertOneExec(ctx, f.AND(key), create, nil); err == nil || n != 0 || !strings.Contains(err.Error(), "integer") {
			t.Fatalf("input %T: n=%d err=%v", v, n, err)
		}
	}
	if n, err := c.User.Count(ctx); n != 0 || err != nil { t.Fatal(n,err) }
}

func TestMySQLGeneratedClientUpsertZeroAutoID(t *testing.T) {
	for _, op := range []string{"one", "exec", "if"} {
		t.Run(op, func(t *testing.T) {
			c := openTestMySQLClient(t)
			c.DB().SetMaxOpenConns(1)
			ctx, f := t.Context(), query.User
			setMode := func(mode string) {
				t.Helper()
				if _, err := c.DB().ExecContext(ctx, "SET SESSION sql_mode = ?", mode); err != nil {
					t.Fatal(err)
				}
			}
			upsert := func(email string) error {
				key := f.Id.Equals(0)
				create := []query.UserSetClause{f.Id.Set(0), f.Email.Set(email)}
				update := []query.UserSetClause{f.Score.Set(9)}
				switch op {
				case "exec":
					n, err := c.User.UpsertOneExec(ctx, query.User.AND(key), create, update)
					if err == nil && n != 1 || err != nil && n != 0 { t.Fatal(n, err) }
					return err
				case "if":
					row, ok, err := c.User.UpsertOneIf(ctx, key, create, update, f.Score.Lt(9))
					if err == nil && (!ok || row.Id != 0) { t.Fatal(row, ok) }
					return err
				default:
					row, err := c.User.UpsertOne(ctx, key, create, update)
					if err == nil && row.Id != 0 { t.Fatal(row) }
					return err
				}
			}
			setMode("")
			for _, email := range []string{"a@x", "b@x"} {
				if err := upsert(email); err == nil || !strings.Contains(err.Error(), "NO_AUTO_VALUE_ON_ZERO") { t.Fatal(err) }
			}
			if n, err := c.User.Count(ctx); err != nil || n != 0 { t.Fatal(n, err) }
			setMode("NO_AUTO_VALUE_ON_ZERO")
			if err := upsert("zero@x"); err != nil { t.Fatal(err) }
			setMode("")
			if err := upsert("zero@x"); err != nil { t.Fatal(err) }
			if row, err := c.User.FindUnique(ctx, f.Id.Equals(0)); err != nil || row.Score != 9 { t.Fatal(row, err) }
			// A zero in create is valid when the conflict target is a different key.
			if n, err := c.User.UpsertOneExec(ctx, f.Email.Equals("other@x"), []query.UserSetClause{f.Id.Set(0), f.Email.Set("other@x")}, nil); err != nil || n != 1 { t.Fatal(n, err) }
		})
	}
}

func TestMySQLGeneratedClientZeroAutoID(t *testing.T) {
	c := openTestMySQLClient(t)
	c.DB().SetMaxOpenConns(1)
	ctx, f := t.Context(), query.User
	// Leave a real row at zero to catch a successful read of the wrong row.
	for _, tc := range []struct {
		mode, email string
		id int
	}{
		{"NO_AUTO_VALUE_ON_ZERO", "zero@example.test", 0},
		{"", "generated@example.test", 0},
		{"", "explicit@example.test", 42},
	} {
		if _, err := c.DB().ExecContext(ctx, "SET SESSION sql_mode = ?", tc.mode); err != nil {
			t.Fatal(err)
		}
		row, err := c.User.CreateOne(ctx, f.Id.Set(tc.id), f.Email.Set(tc.email))
		if err != nil || row == nil || row.Email != tc.email {
			t.Fatalf("CreateOne(%s): %+v, %v", tc.email, row, err)
		}
		if tc.mode == "" && tc.id == 0 {
			if row.Id <= 0 { t.Fatalf("expected generated id, got %d", row.Id) }
		} else if row.Id != tc.id {
			t.Fatalf("expected explicit id %d, got %d", tc.id, row.Id)
		}
	}
}

func TestMySQLGeneratedClient(t *testing.T) {
	ctx := context.Background()
	var seenMySQLErr uint16
	c := openTestMySQLClient(t, client.WithErrorHandler(func(err error) error {
		var me *mysql.MySQLError
		if errors.As(err, &me) {
			seenMySQLErr = me.Number
		}
		return err
	}))

	// CreateOne with autoincrement PK (returned via LastInsertId + FindUnique) + CUID + @updatedAt.
	u1, err := c.User.Create().
		Set(
			query.User.Email.Set("alice@example.com"),
			query.User.Name.Set("Alice"),
			query.User.Role.Set(model.RoleADMIN),
			query.User.Score.Set(10),
		).
		Do(ctx)
	if err != nil || u1 == nil {
		t.Fatalf("CreateOne user: (%#v, %v)", u1, err)
	}
	if u1.Id <= 0 || len(u1.Code) != 25 || u1.Code[0] != 'c' || u1.Role != model.RoleADMIN || u1.UpdatedAt.IsZero() {
		t.Fatalf("unexpected u1: %#v", u1)
	}

	// Duplicate email triggers real MySQL error 1062 through WithErrorHandler.
	if _, err := c.User.Create().Set(query.User.Email.Set("alice@example.com")).Do(ctx); err == nil {
		t.Fatal("expected duplicate email error")
	}
	if seenMySQLErr != 1062 {
		t.Fatalf("seenMySQLErr = %d, want 1062", seenMySQLErr)
	}

	// CreateOne with CUID string PK (Post).
	p1, err := c.Post.Create().
		Set(query.Post.Title.Set("50%_off\\sale"), query.Post.Published.Set(true), query.Post.AuthorId.Set(u1.Id)).
		Do(ctx)
	if err != nil || p1 == nil || len(p1.Id) != 25 || p1.AuthorId == nil || *p1.AuthorId != u1.Id {
		t.Fatalf("CreateOne post: (%#v, %v)", p1, err)
	}

	// LIKE escapes in the server's default SQL mode.
	hits, err := c.Post.Query().Where(query.Post.Title.Contains("50%_off\\")).Do(ctx)
	if err != nil || len(hits) != 1 || hits[0].Id != p1.Id {
		t.Fatalf("MySQL Contains escaped = (%#v, %v)", hits, err)
	}
	noHits, err := c.Post.Query().Where(query.Post.Title.Contains("50X_off\\")).Do(ctx)
	if err != nil || noHits == nil || len(noHits) != 0 {
		t.Fatalf("MySQL Contains literal percent failed: (%#v, %v)", noHits, err)
	}

	// UpsertOne: insert, update by the requested key, and no-update reload.
	up1, err := c.User.UpsertOne(ctx,
		query.User.Email.Equals("bob@example.com"),
		[]query.UserSetClause{query.User.Email.Set("bob@example.com"), query.User.Score.Set(5)},
		[]query.UserSetClause{query.User.Score.Set(55)},
	)
	if err != nil || up1 == nil || up1.Score != 5 {
		t.Fatalf("UpsertOne insert = (%#v, %v)", up1, err)
	}
	up2, err := c.User.UpsertOne(ctx,
		query.User.Email.Equals("bob@example.com"),
		[]query.UserSetClause{query.User.Email.Set("bob@example.com"), query.User.Score.Set(5)},
		[]query.UserSetClause{query.User.Score.Set(55)},
	)
	if err != nil || up2 == nil || up2.Score != 55 {
		t.Fatalf("UpsertOne update = (%#v, %v)", up2, err)
	}
	up3, err := c.User.UpsertOne(ctx,
		query.User.Email.Equals("bob@example.com"),
		[]query.UserSetClause{query.User.Email.Set("bob@example.com"), query.User.Score.Set(1)},
		nil,
	)
	if err != nil || up3 == nil || up3.Score != 55 {
		t.Fatalf("UpsertOne empty update = (%#v, %v)", up3, err)
	}

	key := query.User.Email.Equals("bob@example.com")
	same := []query.UserSetClause{query.User.Email.Set("bob@example.com"), query.User.Score.Set(55)}
	if _, err := c.User.UpsertOne(ctx, key, same, same); err != nil {
		t.Fatalf("same key assignment: %v", err)
	}
	if _, err := c.User.UpsertOne(ctx, key, same, []query.UserSetClause{query.User.Email.Set("moved@example.com")}); err == nil {
		t.Fatal("allowed a key change")
	}

	// Verify both code generation paths with a real guarded lookup.
	for _, limit := range []int{55, 56} {
		row, ok, err := c.User.UpsertOneIf(ctx, query.User.Email.Equals("bob@example.com"),
			[]query.UserSetClause{query.User.Email.Set("bob@example.com"), query.User.Score.Set(1)},
			[]query.UserSetClause{query.User.Score.Set(55)}, query.User.Score.Lt(limit))
		if err != nil || ok != (limit == 56) || ok != (row != nil) || ok && row.Score != 55 {
			t.Fatal(row, ok, err)
		}
	}
	err = c.Tx(ctx, func(tx *client.Client) error {
		_, err := tx.User.Query().ForUpdate(query.NoWait).Include(query.UserIncludeClause{Relation: "posts"}).Do(ctx)
		if err == nil || !strings.Contains(err.Error(), "ForUpdate") {
			return fmt.Errorf("expected Include rejection: %v", err)
		}
		_, err = tx.User.Query().ForUpdate(query.SkipLocked).Where(query.User.Email.Equals("bob@example.com")).First(ctx)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	// A different unique key must not redirect the update. Check the row
	// after the caller handles the error and commits the outer transaction.
	err = c.Tx(ctx, func(tx *client.Client) error {
		_, err := tx.User.UpsertOne(ctx, query.User.Email.Equals("new@example.com"),
			[]query.UserSetClause{query.User.Email.Set("new@example.com"), query.User.Code.Set(up1.Code)},
			[]query.UserSetClause{query.User.Score.Set(999)})
		var duplicate *mysql.MySQLError
		if !errors.As(err, &duplicate) || duplicate.Number != 1062 {
			return fmt.Errorf("expected unique violation, got %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := c.User.FindUnique(ctx, query.User.Code.Equals(up1.Code)); err != nil || got == nil || got.Score != 55 {
		t.Fatalf("unrelated unique-key row changed: %+v, %v", got, err)
	}

	// Even when both keys exist on different rows the requested key wins.
	selected, err := c.User.UpsertOne(ctx, query.User.Email.Equals(up1.Email),
		[]query.UserSetClause{query.User.Email.Set(up1.Email), query.User.Code.Set(u1.Code)},
		[]query.UserSetClause{query.User.Score.Set(56)})
	if err != nil || selected == nil || selected.Id != up1.Id || selected.Score != 56 {
		t.Fatalf("selected wrong row for email: %+v, %v", selected, err)
	}
	if got, err := c.User.FindUnique(ctx, query.User.Code.Equals(u1.Code)); err != nil || got == nil || got.Score != 10 {
		t.Fatalf("non-target user changed: %+v, %v", got, err)
	}

	// BulkCreate + OnConflictDoNothing + Skip without Take (LIMIT 18446744073709551615 OFFSET n).
	pubTrue := true
	nBulk, err := c.Post.BulkCreate([]query.PostCreateInput{
		{Id: p1.Id, Title: "duplicate ignored", Published: &pubTrue, AuthorId: &u1.Id},
		{Title: "second post", Published: &pubTrue, AuthorId: &u1.Id},
		{Title: "orphan post"},
	}).BatchSize(2).OnConflictDoNothing().Do(ctx)
	if err != nil || nBulk < 2 {
		t.Fatalf("BulkCreate = (%d, %v)", nBulk, err)
	}
	skipped, err := c.Post.Query().OrderBy(query.Post.Title.Asc()).Skip(1).Do(ctx)
	if err != nil || len(skipped) != 2 {
		t.Fatalf("MySQL Skip without Take = (%d, %v)", len(skipped), err)
	}

	// Bidirectional Include preloading (1:N & N:1 with optional FK).
	users, err := c.User.Query().Where(query.User.Id.Equals(u1.Id)).Include(query.User.Posts.Fetch()).Do(ctx)
	if err != nil || len(users) != 1 || len(users[0].Posts) != 2 {
		t.Fatalf("Include User.Posts = (%#v, %v)", users, err)
	}
	posts, err := c.Post.Query().Include(query.Post.Author.Fetch()).Do(ctx)
	if err != nil || len(posts) != 3 {
		t.Fatalf("Include Post.Author = (%#v, %v)", posts, err)
	}

	// Raw[T] & RawRows.
	type emailRow struct {
		Email string ` + "`" + `db:"email"` + "`" + `
	}
	rawUsers, err := client.Raw[emailRow](ctx, c, "SELECT email FROM users ORDER BY email")
	if err != nil || len(rawUsers) != 2 || rawUsers[0].Email != "alice@example.com" {
		t.Fatalf("Raw[emailRow] = (%#v, %v)", rawUsers, err)
	}

	// TxWithOptions + nested SAVEPOINT rollback & commit.
	err = c.TxWithOptions(ctx, nil, func(tx *client.Client) error {
		if _, err := tx.User.Create().Set(query.User.Email.Set("tx-outer@example.com")).Do(ctx); err != nil {
			return err
		}
		_ = tx.Tx(ctx, func(inner *client.Client) error {
			if _, err := inner.User.Create().Set(query.User.Email.Set("tx-inner@example.com")).Do(ctx); err != nil {
				return err
			}
			return errors.New("rollback inner savepoint")
		})
		return nil
	})
	if err != nil {
		t.Fatalf("TxWithOptions: %v", err)
	}
	if u, err := c.User.FindUnique(ctx, query.User.Email.Equals("tx-outer@example.com")); err != nil || u == nil {
		t.Fatalf("outer tx row should exist: (%#v, %v)", u, err)
	}
	if u, err := c.User.FindUnique(ctx, query.User.Email.Equals("tx-inner@example.com")); u != nil || !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("inner savepoint row should have rolled back: (%#v, %v)", u, err)
	}
}
`

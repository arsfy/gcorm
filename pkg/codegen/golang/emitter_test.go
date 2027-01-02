package golang

import (
	"bytes"
	"go/format"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arsfy/gcorm/pkg/schema/compiler"
	"github.com/arsfy/gcorm/pkg/schema/ir"
	"github.com/arsfy/gcorm/pkg/schema/parser"
)

func extremeSchema() *ir.Schema {
	return &ir.Schema{
		Datasource: &ir.Datasource{Provider: "postgresql"},
		Generators: []*ir.Generator{{Name: "client", Provider: "gco-go", Output: "./gen", Package: "db"}},
		Enums: []*ir.Enum{
			{
				Name: "Status",
				Values: []*ir.EnumValue{
					{Name: "ACTIVE", DBName: "active"},
					{Name: "ODD", DBName: `odd "quoted" value`},
				},
			},
			{
				Name:   "EmptyEnum",
				Values: nil,
			},
		},
		Models: []*ir.Model{
			{
				Name:   "Weird",
				DBName: "weird\"table`name",
				Schema: "audit",
				Fields: []*ir.Field{
					{Name: "id", DBName: "odd\"id`col", Type: ir.FieldKindScalar, ScalarType: "String", IsID: true, Default: &ir.DefaultValue{IsFunction: true, FuncName: "cuid"}},
					{Name: "status", Type: ir.FieldKindEnum, EnumType: "Status", Default: &ir.DefaultValue{Value: "ACTIVE"}},
					{Name: "tags", Type: ir.FieldKindScalar, ScalarType: "String", IsList: true},
					{Name: "meta", Type: ir.FieldKindScalar, ScalarType: "Json", IsOptional: true},
					{Name: "computed", Type: ir.FieldKindScalar, ScalarType: "String", IsGenerated: true},
					{Name: "updatedAt", Type: ir.FieldKindScalar, ScalarType: "DateTime", IsUpdatedAt: true},
				},
				PrimaryKey: &ir.PrimaryKey{Fields: []string{"id"}},
			},
			{
				Name:   "NoPK",
				Fields: []*ir.Field{{Name: "note", Type: ir.FieldKindScalar, ScalarType: "String", IsOptional: true}},
			},
			{
				Name:   "EmptyModel",
				Fields: nil,
			},
		},
	}
}

func TestGeneratedFilesAreGoFmtClean(t *testing.T) {
	fullSrc, err := os.ReadFile("../../../testdata/full_schema.gcorm")
	if err != nil {
		t.Fatal(err)
	}
	ds, err := parser.ParseMulti(map[string][]byte{"full_schema.gcorm": fullSrc})
	if err != nil {
		t.Fatal(err)
	}
	compiled := compiler.Compile(ds)
	if compiled.HasErrors() {
		t.Fatalf("compile errors: %v", compiled.Errors)
	}

	namesSrc, err := os.ReadFile("../../../testdata/gofmt.gcorm")
	if err != nil {
		t.Fatal(err)
	}
	names := compiler.CompileFile("gofmt.gcorm", namesSrc)
	if names.HasErrors() {
		t.Fatal(names.Errors)
	}
	single := *names.Schema
	single.Generators = nil

	schemas := []struct {
		name   string
		schema *ir.Schema
	}{
		{"full_schema", compiled.Schema},
		{"long_and_unicode_names", &single},
		{"long_and_unicode_names_split", names.Schema},
		{"golden", goldenSchema()},
		{"feature_postgres", featureSchema("postgresql")},
		{"feature_mysql", featureSchema("mysql")},
		{"feature_sqlite", featureSchema("sqlite")},
		{"extreme", extremeSchema()},
		{"empty", &ir.Schema{}},
	}

	for _, tc := range schemas {
		t.Run(tc.name, func(t *testing.T) {
			files, err := NewGenerator(tc.schema, WithModulePath("example.com/fmtcheck/gen")).Generate()
			if err != nil {
				t.Fatalf("Generate() error: %v", err)
			}
			for _, f := range files {
				formatted, err := format.Source(f.Content)
				if err != nil {
					t.Fatalf("%s: format.Source failed: %v", f.Path, err)
				}
				if !bytes.Equal(f.Content, formatted) {
					gotLines := bytes.Split(f.Content, []byte("\n"))
					wantLines := bytes.Split(formatted, []byte("\n"))
					for i := 0; i < len(gotLines) || i < len(wantLines); i++ {
						var g, w []byte
						if i < len(gotLines) {
							g = gotLines[i]
						}
						if i < len(wantLines) {
							w = wantLines[i]
						}
						if !bytes.Equal(g, w) {
							t.Errorf("%s differs from gofmt at line %d:\n got: %q\nwant: %q", f.Path, i+1, g, w)
							break
						}
					}
				}
			}
		})
	}
}

func TestEmitterRejectsInvalidIdentifiers(t *testing.T) {
	t.Run("invalid enum name", func(t *testing.T) {
		s := &ir.Schema{Enums: []*ir.Enum{{Name: "Bad-Enum"}}}
		if _, err := NewGenerator(s, WithModulePath("example.com/x")).Generate(); err == nil {
			t.Fatal("expected error for invalid enum name")
		}
	})
	t.Run("invalid model name", func(t *testing.T) {
		s := &ir.Schema{Models: []*ir.Model{{Name: "123Bad"}}}
		if _, err := NewGenerator(s, WithModulePath("example.com/x")).Generate(); err == nil {
			t.Fatal("expected error for invalid model name")
		}
	})
	t.Run("invalid field name", func(t *testing.T) {
		s := &ir.Schema{Models: []*ir.Model{{
			Name:   "Good",
			Fields: []*ir.Field{{Name: "bad-field", Type: ir.FieldKindScalar, ScalarType: "String"}},
		}}}
		if _, err := NewGenerator(s, WithModulePath("example.com/x")).Generate(); err == nil {
			t.Fatal("expected error for invalid field name")
		}
	})
}

func TestFastStringCaseHelpersEdgeCases(t *testing.T) {
	longLower := strings.Repeat("a", 80)
	longUpper := "A" + strings.Repeat("a", 79)
	if got := toUpperFirst(longLower); got != longUpper {
		t.Fatalf("toUpperFirst(long) mismatch")
	}
	if got := toLowerFirst(longUpper); got != longLower {
		t.Fatalf("toLowerFirst(long) mismatch")
	}
	if got := toUpperFirst(""); got != "" {
		t.Fatalf("toUpperFirst empty = %q", got)
	}
	if got := toLowerFirst(""); got != "" {
		t.Fatalf("toLowerFirst empty = %q", got)
	}
	if got := toUpperFirst("über"); got != "Über" {
		t.Fatalf("toUpperFirst unicode = %q, want %q", got, "Über")
	}
	if got := toLowerFirst("Éclair"); got != "éclair" {
		t.Fatalf("toLowerFirst unicode = %q, want %q", got, "éclair")
	}
	if got := toSnakeCase("already_snake"); got != "already_snake" {
		t.Fatalf("toSnakeCase lowercase = %q", got)
	}
	if got := toSnakeCase("createdAt"); got != "created_at" {
		t.Fatalf("toSnakeCase camel = %q", got)
	}
	if got := toSnakeCase("fooÜberBar"); got != "foo_über_bar" {
		t.Fatalf("toSnakeCase unicode = %q", got)
	}
	longCamel := strings.Repeat("aB", 40)
	if got := toSnakeCase(longCamel); !strings.HasPrefix(got, "a_ba_b") || len(got) != 120 {
		t.Fatalf("toSnakeCase long len=%d prefix=%q", len(got), got[:min(len(got), 10)])
	}
}

func TestFastAbsAcrossDirectoryChanges(t *testing.T) {
	d1 := t.TempDir()
	d2 := t.TempDir()
	if err := os.WriteFile(filepath.Join(d1, "go.mod"), []byte("module example.com/one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d2, "go.mod"), []byte("module example.com/two\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	s := &ir.Schema{
		Datasource: &ir.Datasource{Provider: "sqlite"},
		Generators: []*ir.Generator{{Name: "client", Provider: "gco-go", Output: "./gen", Package: "db"}},
		Models: []*ir.Model{{
			Name:   "Item",
			Fields: []*ir.Field{{Name: "id", Type: ir.FieldKindScalar, ScalarType: "String", IsID: true}},
		}},
	}

	t.Chdir(d1)
	f1, err := NewGenerator(s).Generate()
	if err != nil {
		t.Fatalf("d1 Generate() error: %v", err)
	}
	if !strings.Contains(fileContent(t, f1, "client/client.go"), `"example.com/one/gen/model"`) {
		t.Fatal("d1 did not resolve module example.com/one")
	}

	t.Chdir(d2)
	f2, err := NewGenerator(s).Generate()
	if err != nil {
		t.Fatalf("d2 Generate() error: %v", err)
	}
	if !strings.Contains(fileContent(t, f2, "client/client.go"), `"example.com/two/gen/model"`) {
		t.Fatal("d2 did not resolve module example.com/two after Chdir")
	}

	// Simulate Linux inode reuse: cache points to a deleted directory with the
	// same FileInfo as the current directory. fastAbs must not return the
	// deleted path.
	dot, err := os.Stat(".")
	if err != nil {
		t.Fatal(err)
	}
	cwdCacheMu.Lock()
	cwdCacheInfo = dot
	cwdCacheDir = filepath.Join(t.TempDir(), "deleted-dir")
	cwdCacheMu.Unlock()

	f3, err := NewGenerator(s).Generate()
	if err != nil {
		t.Fatalf("d2 Generate() after stale cache error: %v", err)
	}
	if !strings.Contains(fileContent(t, f3, "client/client.go"), `"example.com/two/gen/model"`) {
		t.Fatal("stale deleted cwdCacheDir was not invalidated")
	}
}

// TestGeneratedClientEndToEndSQLite verifies every optimized runtime code path
// in the generated client against a real SQLite database with -race enabled.
func TestGeneratedClientEndToEndSQLite(t *testing.T) {
	schemaSrc := `
datasource db {
  provider = "sqlite"
  url      = "file:test.db"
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
  id        String   @id @default(cuid())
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
  id        String    @id @default(cuid())
  title     String
  published Boolean   @default(false)
  views     Int       @default(0)
  authorId  String?
  author    User?     @relation(fields: [authorId], references: [id])
  createdAt DateTime  @default(now())
  updatedAt DateTime  @updatedAt

  @@map("posts")
}

model Rollup {
  id    Int @id
  value Int

  @@map("ExClUdEd")
}

model Payload {
  id Int @id
  body Bytes @map("body_bytes")
  label String
  @@map("payloads")
}

model Defaults {
  id    Int @id @default(autoincrement())
  tag   String @unique @default("entry")
  token Int @unique @default(7) @map("RowID")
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

	testPath := filepath.Join(dir, "gen", "client", "e2e_sqlite_test.go")
	if err := os.WriteFile(testPath, []byte(generatedSQLiteE2ETestSource), 0o644); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("go", "test", "-race", "-v", "./gen/client", "-run", "^(TestE2E|TestConditionalDefaults$)")
	cmd.Dir = dir
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("generated SQLite E2E tests failed: %v\n%s", err, output)
	}
	for _, name := range []string{"TestE2ECursorAfter", "TestE2EBinaryAggregates", "TestConditionalDefaults", "TestE2ECountsAndExec", "TestE2EExcludedTable", "TestE2EDefaultConflictTarget"} {
		if !bytes.Contains(output, []byte("--- PASS: "+name+" (")) {
			t.Fatalf("missing SQLite result for %s\n%s", name, output)
		}
		t.Logf("SQLite passed %s", name)
	}
}

// TestGeneratedClientTemplateFallbackSQLite verifies that the text/template
// fallback path in templates.go stays in sync with the direct emitter,
// including zero-row query behavior.
func TestGeneratedClientTemplateFallbackSQLite(t *testing.T) {
	old, oldQuery := clientTmpl, queryTmpl
	clientTmpl = clientTmpl + "\n"
	queryTmpl = queryTmpl + "\n"
	defer func() { clientTmpl, queryTmpl = old, oldQuery }()
	TestGeneratedClientEndToEndSQLite(t)
}

const generatedSQLiteE2ETestSource = `package client_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"example.com/gentest/gen/client"
	"example.com/gentest/gen/model"
	"example.com/gentest/gen/query"
)

func openTestSQLiteClient(t *testing.T) *client.Client {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "e2e.db")
	db, err := sql.Open("sqlite", "file:"+dbPath+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	ddl := []string{
		` + "`" + `CREATE TABLE "users" (
			"id" TEXT PRIMARY KEY NOT NULL,
			"email" TEXT NOT NULL UNIQUE,
			"name" TEXT,
			"role" TEXT NOT NULL DEFAULT 'USER',
			"score" INTEGER NOT NULL DEFAULT 0,
			"created_at" DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			"updated_at" DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
		)` + "`" + `,
		` + "`" + `CREATE TABLE "posts" (
			"id" TEXT PRIMARY KEY NOT NULL,
			"title" TEXT NOT NULL,
			"published" INTEGER NOT NULL DEFAULT 0,
			"views" INTEGER NOT NULL DEFAULT 0,
			"author_id" TEXT REFERENCES "users"("id"),
			"created_at" DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			"updated_at" DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
		)` + "`" + `,
	}
	for _, stmt := range ddl {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("exec DDL: %v", err)
		}
	}
	c := client.New(db, client.WithDialect("sqlite"))
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func TestE2ECursorAfter(t *testing.T) {
	ctx := t.Context()
	c := openTestSQLiteClient(t)
	_, err := c.RawExec(ctx, "INSERT INTO users (id,email,score) VALUES ('a','a',3),('b','b',3),('c','c',2),('d','d',1)")
	if err != nil {t.Fatal(err)}
	q := query.User
	order := []query.UserOrderByClause{q.Score.Desc(), q.Id.Asc()}
	after, err := q.CursorAfter(order, 3, "a")
	if err != nil {t.Fatal(err)}
	rows, err := c.User.Query().OrderBy(order[0]).OrderBy(order[1]).Where(after).Do(ctx)
	if err != nil || len(rows)!=3 || rows[0].Id!="b" || rows[1].Id!="c" || rows[2].Id!="d" {t.Fatal(rows,err)}
	three := []query.UserOrderByClause{q.Role.Asc(), q.Score.Desc(), q.Id.Asc()}
	after, err = q.CursorAfter(three, "USER", 3, "a")
	if err != nil {t.Fatal(err)}
	rows, err = c.User.Query().Where(after).OrderBy(three[0]).OrderBy(three[1]).OrderBy(three[2]).Do(ctx)
	if err != nil || len(rows)!=3 || rows[0].Id!="b" || rows[1].Id!="c" || rows[2].Id!="d" {t.Fatal(rows,err)}
	desc, err := q.CursorAfter(order[:1], 2)
	if err != nil {t.Fatal(err)}
	rows, err = c.User.FindMany(ctx, desc, order[0])
	if err != nil || len(rows)!=1 || rows[0].Id!="d" {t.Fatal(rows,err)}
	for _, values := range [][]any{
		nil, {1}, {1, nil}, {1, (*string)(nil)}, {1, []byte(nil)}, {1, "b", 2},
		{sql.NullInt64{Int64: 1}, "a"}, {1, sql.NullString{}}, {1, &sql.NullString{}},
		{sql.Null[int]{}, "a"}, {1, &sql.Null[string]{}}, {sql.NullTime{}, "a"},
	} {
		if _, err := q.CursorAfter(order, values...); err == nil {t.Errorf("accepted cursor %#v", values)}
	}
	after, err = q.CursorAfter(order, sql.Null[int]{V: 3, Valid: true}, &sql.NullString{String: "a", Valid: true})
	if err != nil {t.Fatal(err)}
	rows, err = c.User.FindMany(ctx, after, order[0], order[1])
	if err != nil || len(rows) != 3 || rows[0].Id != "b" {t.Fatal(rows, err)}
	type businessValue struct{ Valid bool }
	if _, err := q.CursorAfter(order, 0, businessValue{}); err != nil {t.Fatal(err)}
	if _,err:=q.CursorAfter(nil);err==nil {t.Fatal("empty cursor")}
	order[0].Direction = "bad"
	if _,err:=q.CursorAfter(order,1,"a");err==nil {t.Fatal("direction")}
}

func TestE2EBinaryAggregates(t *testing.T) {
	c := openTestSQLiteClient(t)
	ctx := t.Context()
	for _, stmt := range []string{
		"CREATE TABLE payloads(id INTEGER PRIMARY KEY, body_bytes BLOB, label TEXT)",
		"INSERT INTO payloads VALUES (1,x'00ff','a'), (2,x'fe00','b')",
	} {
		if _, err := c.RawExec(ctx, stmt); err != nil { t.Fatal(err) }
	}
	const col = query.PayloadBodyColumn
	opts := []query.PayloadAggregateOption{{Fn:"min",Field:col},{Fn:"max",Field:col},{Fn:"min",Field:"label"}}
	agg, err := c.Payload.Aggregate(ctx, opts...)
	if err != nil { t.Fatal(err) }
	check := func(value any, want string) {
		t.Helper()
		b, ok := value.([]byte)
		if !ok || string(b) != want { t.Fatalf("got %T %v, want binary %q", value, value, want) }
	}
	check(agg.Min[col], "\x00\xff")
	check(agg.Max[col], "\xfe\x00")
	if agg.Min["label"] != "a" { t.Fatal(agg.Min) }
	groups, err := c.Payload.GroupBy(ctx, []string{col}, opts...)
	if err != nil || len(groups) != 2 { t.Fatal(groups, err) }
	for _, group := range groups {
		label, ok := group.Min["label"].(string)
		if !ok { t.Fatalf("label = %T", group.Min["label"]) }
		want := map[string]string{"a":"\x00\xff", "b":"\xfe\x00"}[label]
		check(group.Group[col], want)
		check(group.Min[col], want)
		check(group.Max[col], want)
	}
}

func TestConditionalDefaults(t *testing.T) {
	c := openTestSQLiteClient(t)
	ctx := t.Context()
	f := query.User
	for i, score := range []int{1, 3, 2} {
		row, ok, err := c.User.UpsertOneIf(ctx, f.Email.Equals("sample@example.com"),
			[]query.UserSetClause{f.Email.Set("sample@example.com"), f.Score.Set(score)},
			[]query.UserSetClause{f.Score.SetExcluded()}, f.Score.LtExcluded())
		if err != nil || ok != (i < 2) || (row != nil) != ok || ok && row.Score != score {
			t.Fatal(row, ok, err)
		}
	}
	if _, err := c.User.Query().ForUpdate().Where(f.Score.Equals(3)).First(ctx); err == nil {
		t.Fatal("dropped lock")
	}
	if _, err := c.RawExec(ctx, "CREATE TRIGGER skip_write BEFORE UPDATE ON users BEGIN SELECT RAISE(IGNORE); END"); err != nil {
		t.Fatal(err)
	}
	row, ok, err := c.User.UpsertOneIf(ctx, f.Email.Equals("sample@example.com"),
		[]query.UserSetClause{f.Email.Set("sample@example.com"), f.Score.Set(4)},
		[]query.UserSetClause{f.Score.SetExcluded()}, f.Score.LtExcluded())
	if err != nil || ok || row != nil {
		t.Fatal(row, ok, err)
	}
}

func TestE2EDefaultConflictTarget(t *testing.T) {
	ctx, c := t.Context(), openTestSQLiteClient(t)
	if _, err := c.DB().ExecContext(ctx, "CREATE TABLE Defaults (id INTEGER PRIMARY KEY AUTOINCREMENT, tag TEXT UNIQUE DEFAULT 'entry', RowID INTEGER NOT NULL UNIQUE DEFAULT 7)"); err != nil {
		t.Fatal(err)
	}
	one := c.Defaults.BulkCreate([]query.DefaultsCreateInput{{}})
	target := one.OnConflictDoNothing(query.DefaultsTagColumn)
	rows, err := target.DoReturning(ctx)
	if err != nil || len(rows) != 1 || rows[0].Token != 7 || rows[0].Id <= 0 {
		t.Fatal(rows, err)
	}
	if n, err := target.Do(ctx); err != nil || n != 0 {
		t.Fatal("target conflict", n, err)
	}
	if _, err := c.DB().ExecContext(ctx, "UPDATE Defaults SET tag = 'other'"); err != nil {
		t.Fatal(err)
	}
	if _, err := target.DoReturningValues(ctx); err == nil {
		t.Error("ignored conflict on another unique index")
	}
	if n, err := one.OnConflictDoNothing().Do(ctx); err != nil || n != 0 {
		t.Fatal("untargeted unique conflict", n, err)
	}
	if _, err := c.DB().ExecContext(ctx, "CREATE TABLE owners (id INTEGER PRIMARY KEY)"); err != nil {
		t.Fatal(err)
	}
	for _, constraint := range []string{"NOT NULL", "DEFAULT 7 CHECK (RowID > 9)", "DEFAULT 7 REFERENCES owners(id)"} {
		if _, err := c.DB().ExecContext(ctx, "DROP TABLE Defaults; CREATE TABLE Defaults (id INTEGER PRIMARY KEY, tag TEXT UNIQUE DEFAULT 'entry', RowID INTEGER "+constraint+")"); err != nil {
			t.Fatal(err)
		}
		if _, err := target.Do(ctx); err == nil {
			t.Errorf("ignored %s", constraint)
		}
		if _, err := one.OnConflictDoNothing().Do(ctx); err == nil {
			t.Errorf("ignored %s without a target", constraint)
		}
	}
	if _, err := c.DB().ExecContext(ctx, "DROP TABLE Defaults; CREATE TABLE Defaults (id INTEGER PRIMARY KEY DEFAULT 1, tag TEXT UNIQUE DEFAULT 'entry', RowID INTEGER DEFAULT 7) WITHOUT ROWID"); err != nil {
		t.Fatal(err)
	}
	if _, err := target.Do(ctx); err == nil {
		t.Fatal("unsupported WITHOUT ROWID insert silently succeeded")
	}
	if n, err := one.Do(ctx); err != nil || n != 1 {
		t.Fatal(n, err)
	}
}

func TestE2EExcludedTable(t *testing.T) {
	c := openTestSQLiteClient(t)
	ctx, f := t.Context(), query.Rollup
	if _, err := c.DB().ExecContext(ctx, "CREATE TABLE excluded (id INTEGER PRIMARY KEY, value INTEGER NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	key := f.Id.Equals(1)
	create := []query.RollupSetClause{f.Id.Set(1), f.Value.Set(10)}
	update := []query.RollupSetClause{f.Value.SetExcluded()}
	if n, err := c.Rollup.UpsertOneExec(ctx, key, create, nil); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	create[1] = f.Value.Set(20)
	if row, err := c.Rollup.UpsertOne(ctx, key, create, update); err != nil || row == nil || row.Value != 20 {
		t.Error("UpsertOne", row, err)
	}
	create[1] = f.Value.Set(30)
	if n, err := c.Rollup.UpsertOneExec(ctx, key, create, update); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if row, err := c.Rollup.FindUnique(ctx, key); err != nil || row == nil || row.Value != 30 {
		t.Error("UpsertOneExec", row, err)
	}
	if n, err := c.Rollup.UpsertOneExec(ctx, f.Id.Equals(2), create, nil); err == nil || n != 0 {
		t.Error("accepted mismatched conflict key", n, err)
	}
	if row, err := c.Rollup.UpsertOne(ctx, f.Id.Equals(2), create, update); err == nil || row != nil {
		t.Error("UpsertOne accepted mismatched conflict key", row, err)
	}
}

func TestE2ECountsAndExec(t *testing.T) {
	c := openTestSQLiteClient(t)
	ctx, f := t.Context(), query.User
	create := []query.UserSetClause{f.Email.Set("one@example.test"), f.Score.Set(5)}
	key := f.Email.Equals("one@example.test")
	bad := client.New(c.DB(), client.WithDialect("unsupported"))
	if n, err := bad.User.UpsertOneExec(ctx, key, create, nil); n != 0 || err == nil {
		t.Fatal("unknown dialect accepted", n, err)
	}
	for _, want := range []int64{1, 0} {
		if n, err := c.User.UpsertOneExec(ctx, key, create, nil); err != nil || n != want {
			t.Fatal(n, err)
		}
	}
	create[1] = f.Score.Set(7)
	update := []query.UserSetClause{f.Score.SetExcluded()}
	if n, err := c.User.UpsertOneExec(ctx, key, create, update); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	row, err := c.User.FindUnique(ctx, key)
	if err != nil || row == nil || row.Score != 7 || row.UpdatedAt.IsZero() || row.Id == "" {
		t.Fatal(row, err)
	}
	create[1] = f.Score.Set(8)
	if row, err = c.User.UpsertOne(ctx, key, create, update); err != nil || row == nil || row.Score != 8 {
		t.Fatal(row, err)
	}
	if _, err = c.User.CreateOne(ctx, f.Email.Set("two@example.test"), f.Name.Set("Sam")); err != nil {
		t.Fatal(err)
	}
	var name sql.NullString
	var score int
	fields := []string{"name", "score"}
	dest := []any{&name, &score, "untouched"}
	seen := map[sql.NullString]int{}
	err = c.User.ScanGroupCounts(ctx, fields, []query.UserWhereClause{f.Score.Gte(0)}, dest[:2], func(n int64) error {
		if n != 1 { return fmt.Errorf("count = %d", n) }
		seen[name] = score
		return nil
	})
	if err != nil || len(seen) != 2 || seen[sql.NullString{}] != 8 || dest[2] != "untouched" {
		t.Fatal(seen, dest, err)
	}
	groups, err := c.User.GroupBy(ctx, fields)
	if err != nil || len(groups) != 2 { t.Fatal(groups, err) }
	groups[0].Avg["test"], groups[0].Sum["test"] = nil, nil
	groups[0].Min["test"], groups[0].Max["test"] = 1, 1
	if len(groups[1].Avg)+len(groups[1].Sum)+len(groups[1].Min)+len(groups[1].Max) != 0 {
		t.Fatal("shared aggregate maps")
	}
}

func TestE2EFullCRUDAndBuilders(t *testing.T) {
	c := openTestSQLiteClient(t)
	ctx := context.Background()

	// CreateOne with auto-filled cuid() and @updatedAt, plus DB defaults.
	u1, err := c.User.Create().
		Set(
			query.User.Email.Set("alice@example.com"),
			query.User.Name.Set("Alice"),
			query.User.Role.Set(model.RoleADMIN),
			query.User.Score.Set(10),
		).
		Do(ctx)
	if err != nil {
		t.Fatalf("Create user 1: %v", err)
	}
	if len(u1.Id) != 25 || u1.Id[0] != 'c' {
		t.Fatalf("expected 25-char CUID starting with 'c', got %q", u1.Id)
	}
	if u1.Role != model.RoleADMIN || u1.UpdatedAt.IsZero() {
		t.Fatalf("unexpected u1: %#v", u1)
	}

	// CreateBuilder immutability: branching from shared base.
	baseCreate := c.User.Create().Set(query.User.Score.Set(20))
	u2, err := baseCreate.Set(query.User.Email.Set("bob@example.com"), query.User.Name.Set("Bob")).Do(ctx)
	if err != nil {
		t.Fatalf("Create user 2: %v", err)
	}
	u3, err := baseCreate.Set(query.User.Email.Set("carol@example.com")).Do(ctx)
	if err != nil {
		t.Fatalf("Create user 3: %v", err)
	}
	if u2.Id == u3.Id || u3.Name != nil || u2.Score != 20 || u3.Score != 20 {
		t.Fatalf("builder isolation failed: u2=%#v u3=%#v", u2, u3)
	}

	// FindUnique hit & miss.
	got, err := c.User.FindUnique(ctx, query.User.Email.Equals("alice@example.com"))
	if err != nil || got == nil || got.Id != u1.Id {
		t.Fatalf("FindUnique hit = (%#v, %v)", got, err)
	}
	miss, err := c.User.FindUnique(ctx, query.User.Email.Equals("nobody@example.com"))
	if miss != nil || !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("FindUnique miss = (%#v, %v), want (nil, wrapped sql.ErrNoRows)", miss, err)
	}

	// FindFirst & Query().First miss return wrapped sql.ErrNoRows.
	firstMiss, err := c.User.Query().Where(query.User.Email.Equals("nobody@example.com")).First(ctx)
	if firstMiss != nil || !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("Query().First miss = (%#v, %v), want (nil, wrapped sql.ErrNoRows)", firstMiss, err)
	}
	findFirstMiss, err := c.User.FindFirst(ctx, query.User.Email.Equals("nobody@example.com"))
	if findFirstMiss != nil || !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("FindFirst miss = (%#v, %v), want (nil, wrapped sql.ErrNoRows)", findFirstMiss, err)
	}

	// Take(0), Skip without Take, First overriding Take while keeping Skip.
	zeroRows, err := c.User.Query().Take(0).Do(ctx)
	if err != nil || zeroRows == nil || len(zeroRows) != 0 {
		t.Fatalf("Take(0) = (%#v, %v), want non-nil empty slice", zeroRows, err)
	}
	if data, jerr := json.Marshal(zeroRows); jerr != nil || string(data) != "[]" {
		t.Fatalf("json.Marshal(zeroRows) = (%q, %v), want \"[]\"", string(data), jerr)
	}
	skipped, err := c.User.Query().OrderBy(query.User.Email.Asc()).Skip(1).Do(ctx)
	if err != nil || len(skipped) != 2 || skipped[0].Email != "bob@example.com" {
		t.Fatalf("Skip(1) without Take = (%#v, %v)", skipped, err)
	}
	firstSkipped, err := c.User.Query().OrderBy(query.User.Email.Asc()).Take(10).Skip(1).First(ctx)
	if err != nil || firstSkipped == nil || firstSkipped.Email != "bob@example.com" {
		t.Fatalf("First with Take(10).Skip(1) = (%#v, %v)", firstSkipped, err)
	}

	// IsNull, SetNull, In (empty & multi), NotIn (empty & multi), AND/OR/NOT.
	nullNameUsers, err := c.User.Query().Where(query.User.Name.IsNull()).Do(ctx)
	if err != nil || len(nullNameUsers) != 1 || nullNameUsers[0].Id != u3.Id {
		t.Fatalf("IsNull = (%#v, %v)", nullNameUsers, err)
	}
	emptyIn, err := c.User.Query().Where(query.User.Id.In()).Do(ctx)
	if err != nil || emptyIn == nil || len(emptyIn) != 0 {
		t.Fatalf("empty In = (%#v, %v), want non-nil empty slice", emptyIn, err)
	}
	emptyNotIn, err := c.User.Query().Where(query.User.Id.NotIn()).Do(ctx)
	if err != nil || len(emptyNotIn) != 3 {
		t.Fatalf("empty NotIn = (%d, %v)", len(emptyNotIn), err)
	}
	compound, err := c.User.Query().Where(
		query.User.OR(
			query.User.Email.Equals("alice@example.com"),
			query.User.AND(query.User.Score.Gte(20), query.User.NOT(query.User.Name.IsNull())),
		),
	).OrderBy(query.User.Email.Asc()).Do(ctx)
	if err != nil || len(compound) != 2 || compound[0].Email != "alice@example.com" || compound[1].Email != "bob@example.com" {
		t.Fatalf("compound OR/AND/NOT = (%#v, %v)", compound, err)
	}

	// UpdateOne refreshes @updatedAt & SetNull works.
	prevUpdated := u2.UpdatedAt
	time.Sleep(5 * time.Millisecond)
	updated, err := c.User.Update().
		Where(query.User.Id.Equals(u2.Id)).
		Set(query.User.Name.SetNull(), query.User.Score.Set(99)).
		Do(ctx)
	if err != nil || updated == nil || updated.Name != nil || updated.Score != 99 {
		t.Fatalf("UpdateOne = (%#v, %v)", updated, err)
	}
	if !updated.UpdatedAt.After(prevUpdated) {
		t.Fatalf("expected UpdatedAt to advance: prev=%v got=%v", prevUpdated, updated.UpdatedAt)
	}

	// UpdateOne miss returns (nil, nil).
	updatedMiss, err := c.User.Update().Where(query.User.Id.Equals("missing")).Set(query.User.Score.Set(1)).Do(ctx)
	if err != nil || updatedMiss != nil {
		t.Fatalf("UpdateOne miss = (%#v, %v)", updatedMiss, err)
	}

	// UpsertOne: insert, update on conflict, and DO NOTHING returning existing row.
	up1, err := c.User.UpsertOne(ctx,
		query.User.Email.Equals("dave@example.com"),
		[]query.UserSetClause{query.User.Email.Set("dave@example.com"), query.User.Score.Set(5)},
		[]query.UserSetClause{query.User.Score.Set(50)},
	)
	if err != nil || up1 == nil || up1.Score != 5 {
		t.Fatalf("UpsertOne insert = (%#v, %v)", up1, err)
	}
	up2, err := c.User.UpsertOne(ctx,
		query.User.Email.Equals("dave@example.com"),
		[]query.UserSetClause{query.User.Email.Set("dave@example.com"), query.User.Score.Set(5)},
		[]query.UserSetClause{query.User.Score.Set(50)},
	)
	if err != nil || up2 == nil || up2.Score != 50 {
		t.Fatalf("UpsertOne conflict update = (%#v, %v)", up2, err)
	}
	up3, err := c.User.UpsertOne(ctx,
		query.User.Email.Equals("dave@example.com"),
		[]query.UserSetClause{query.User.Email.Set("dave@example.com"), query.User.Score.Set(1)},
		nil,
	)
	if err != nil || up3 == nil || up3.Score != 50 {
		t.Fatalf("UpsertOne DO NOTHING = (%#v, %v)", up3, err)
	}

	// Count, Aggregate, AggregateWhere, GroupBy, GroupByWhere.
	cnt, err := c.User.Query().Where(query.User.Score.Gte(20)).Count(ctx)
	if err != nil || cnt != 3 {
		t.Fatalf("Count = (%d, %v), want 3", cnt, err)
	}
	agg, err := c.User.AggregateWhere(ctx,
		[]query.UserWhereClause{query.User.Score.Gt(0)},
		query.UserAggregateOption{Fn: "sum", Field: query.UserScoreColumn},
		query.UserAggregateOption{Fn: "MAX", Field: query.UserScoreColumn},
		query.UserAggregateOption{Fn: "avg", Field: query.UserScoreColumn},
	)
	if err != nil || agg.Count != 4 || agg.Sum["score"] == nil || *agg.Sum["score"] != 179 {
		t.Fatalf("AggregateWhere = (%#v, %v)", agg, err)
	}
	gb, err := c.User.GroupByWhere(ctx,
		[]string{query.UserRoleColumn},
		[]query.UserWhereClause{query.User.Score.Gt(0)},
		query.UserAggregateOption{Fn: "SUM", Field: query.UserScoreColumn},
	)
	if err != nil || len(gb) != 2 {
		t.Fatalf("GroupByWhere = (%#v, %v)", gb, err)
	}
	emptyGB, err := c.User.GroupByWhere(ctx,
		[]string{query.UserRoleColumn},
		[]query.UserWhereClause{query.User.Email.Equals("nobody@example.com")},
	)
	if err != nil || emptyGB == nil || len(emptyGB) != 0 {
		t.Fatalf("empty GroupByWhere = (%#v, %v), want non-nil empty slice", emptyGB, err)
	}

	// Empty Raw, RawRows, BulkCreate.DoReturning, BulkCreate.DoReturningValues return non-nil empty slices.
	emptyRaw, err := client.Raw[model.User](ctx, c, "SELECT id, email FROM users WHERE 1 = 0")
	if err != nil || emptyRaw == nil || len(emptyRaw) != 0 {
		t.Fatalf("empty Raw = (%#v, %v), want non-nil empty slice", emptyRaw, err)
	}
	emptyRawMaps, err := c.RawRows(ctx, "SELECT id, email FROM users WHERE 1 = 0")
	if err != nil || emptyRawMaps == nil || len(emptyRawMaps) != 0 {
		t.Fatalf("empty RawRows = (%#v, %v), want non-nil empty slice", emptyRawMaps, err)
	}
	emptyBulkRet, err := c.User.BulkCreate(nil).DoReturning(ctx)
	if err != nil || emptyBulkRet == nil || len(emptyBulkRet) != 0 {
		t.Fatalf("empty BulkCreate.DoReturning = (%#v, %v), want non-nil empty slice", emptyBulkRet, err)
	}
	conflictBulkRet, err := c.User.BulkCreate([]query.UserCreateInput{{Email: "alice@example.com"}}).
		OnConflictDoNothing(query.UserEmailColumn).
		DoReturning(ctx)
	if err != nil || conflictBulkRet == nil || len(conflictBulkRet) != 0 {
		t.Fatalf("conflict BulkCreate.DoReturning = (%#v, %v), want non-nil empty slice", conflictBulkRet, err)
	}
	emptyBulkVals, err := c.User.BulkCreate(nil).DoReturningValues(ctx)
	if err != nil || emptyBulkVals == nil || len(emptyBulkVals) != 0 {
		t.Fatalf("empty BulkCreate.DoReturningValues = (%#v, %v), want non-nil empty slice", emptyBulkVals, err)
	}
	conflictBulkVals, err := c.User.BulkCreate([]query.UserCreateInput{{Email: "alice@example.com"}}).
		OnConflictDoNothing(query.UserEmailColumn).
		Returning(query.UserEmailColumn).
		DoReturningValues(ctx)
	if err != nil || conflictBulkVals == nil || len(conflictBulkVals) != 0 {
		t.Fatalf("conflict BulkCreate.DoReturningValues = (%#v, %v), want non-nil empty slice", conflictBulkVals, err)
	}

	// DeleteOne & DeleteMany.
	delOne, err := c.User.Delete().Where(query.User.Id.Equals(up1.Id)).Do(ctx)
	if err != nil || delOne == nil || delOne.Email != "dave@example.com" {
		t.Fatalf("DeleteOne = (%#v, %v)", delOne, err)
	}
	delMiss, err := c.User.Delete().Where(query.User.Id.Equals(up1.Id)).Do(ctx)
	if err != nil || delMiss != nil {
		t.Fatalf("DeleteOne miss = (%#v, %v)", delMiss, err)
	}
}

func TestE2EIncludesLikeBulkRawAndConcurrency(t *testing.T) {
	c := openTestSQLiteClient(t)
	ctx := context.Background()

	u1, err := c.User.Create().Set(query.User.Email.Set("author1@example.com"), query.User.Name.Set("Author 1")).Do(ctx)
	if err != nil {
		t.Fatal(err)
	}
	u2, err := c.User.Create().Set(query.User.Email.Set("author2@example.com")).Do(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// BulkCreate with BatchSize, DoReturning, optional FK, and special LIKE chars.
	pubTrue := true
	views10 := 10
	created, err := c.Post.BulkCreate([]query.PostCreateInput{
		{Title: "50%_off\\sale", Published: &pubTrue, Views: &views10, AuthorId: &u1.Id},
		{Title: "普通文章_中文", Published: &pubTrue, AuthorId: &u1.Id},
		{Title: "orphan post", AuthorId: nil},
		{Title: "author2 post", AuthorId: &u2.Id},
	}).BatchSize(2).DoReturning(ctx)
	if err != nil || len(created) != 4 {
		t.Fatalf("BulkCreate DoReturning = (%d, %v)", len(created), err)
	}

	// LIKE wildcard escaping: %, _, \, Unicode, StartsWith, EndsWith, Contains.
	likeHits, err := c.Post.Query().Where(query.Post.Title.Contains("50%_off\\")).Do(ctx)
	if err != nil || len(likeHits) != 1 || likeHits[0].Title != "50%_off\\sale" {
		t.Fatalf("Contains escaped = (%#v, %v)", likeHits, err)
	}
	startsHits, err := c.Post.Query().Where(query.Post.Title.StartsWith("普通")).Do(ctx)
	if err != nil || len(startsHits) != 1 {
		t.Fatalf("StartsWith unicode = (%#v, %v)", startsHits, err)
	}
	endsHits, err := c.Post.Query().Where(query.Post.Title.EndsWith("post")).OrderBy(query.Post.Title.Asc()).Do(ctx)
	if err != nil || len(endsHits) != 2 {
		t.Fatalf("EndsWith = (%#v, %v)", endsHits, err)
	}

	// Bidirectional Include preloading: 1:N (User -> Posts) & N:1 (Post -> Author with nil FK).
	usersWithPosts, err := c.User.Query().
		OrderBy(query.User.Email.Asc()).
		Include(query.User.Posts.Fetch()).
		Do(ctx)
	if err != nil || len(usersWithPosts) != 2 {
		t.Fatalf("Include User.Posts = (%#v, %v)", usersWithPosts, err)
	}
	if len(usersWithPosts[0].Posts) != 2 || len(usersWithPosts[1].Posts) != 1 {
		t.Fatalf("preloaded post counts = %d, %d; want 2, 1", len(usersWithPosts[0].Posts), len(usersWithPosts[1].Posts))
	}

	postsWithAuthor, err := c.Post.Query().
		OrderBy(query.Post.Title.Asc()).
		Include(query.Post.Author.Fetch()).
		Do(ctx)
	if err != nil || len(postsWithAuthor) != 4 {
		t.Fatalf("Include Post.Author = (%#v, %v)", postsWithAuthor, err)
	}
	var orphanFound, ownedFound bool
	for _, p := range postsWithAuthor {
		if p.Title == "orphan post" {
			if p.Author != nil {
				t.Fatalf("expected nil Author for orphan post, got %#v", p.Author)
			}
			orphanFound = true
		}
		if p.Title == "50%_off\\sale" {
			if p.Author == nil || p.Author.Id != u1.Id {
				t.Fatalf("expected u1 Author, got %#v", p.Author)
			}
			ownedFound = true
		}
	}
	if !orphanFound || !ownedFound {
		t.Fatalf("missing expected posts in %#v", postsWithAuthor)
	}

	// Unknown include relation returns an error.
	if _, err := c.User.Query().Include(query.UserIncludeClause{Relation: "nonexistent"}).Do(ctx); err == nil {
		t.Fatal("expected error for unknown include relation")
	}

	// Raw[T] caching across two distinct struct types + db:"-" + unexported + extra columns.
	type postSummary struct {
		Title     string    ` + "`" + `db:"title"` + "`" + `
		CreatedAt time.Time ` + "`" + `db:"created_at"` + "`" + `
		Ignored   string    ` + "`" + `db:"-"` + "`" + `
		secret    string
	}
	type userTitle struct {
		Email string ` + "`" + `db:"email"` + "`" + `
	}
	for i := 0; i < 3; i++ {
		sums, err := client.Raw[postSummary](ctx, c, ` + "`" + `SELECT title, created_at, 'extra1' AS x1, 'extra2' AS x2 FROM posts ORDER BY title` + "`" + `)
		if err != nil || len(sums) != 4 || sums[0].CreatedAt.IsZero() || sums[0].Ignored != "" || sums[0].secret != "" {
			t.Fatalf("Raw[postSummary] iter %d = (%#v, %v)", i, sums, err)
		}
		ut, err := client.Raw[userTitle](ctx, c, ` + "`" + `SELECT email FROM users ORDER BY email` + "`" + `)
		if err != nil || len(ut) != 2 || ut[0].Email != "author1@example.com" {
			t.Fatalf("Raw[userTitle] iter %d = (%#v, %v)", i, ut, err)
		}
	}

	// RawRows with NULL values across multiple rows (verifies clear(values) reuse).
	rawMaps, err := c.RawRows(ctx, ` + "`" + `SELECT email, name FROM users ORDER BY email` + "`" + `)
	if err != nil || len(rawMaps) != 2 {
		t.Fatalf("RawRows = (%#v, %v)", rawMaps, err)
	}
	if rawMaps[0]["name"] != "Author 1" || rawMaps[1]["name"] != nil {
		t.Fatalf("RawRows NULL handling failed: row0=%#v row1=%#v", rawMaps[0], rawMaps[1])
	}

	// Nested TxWithOptions + SAVEPOINT rollback & commit.
	err = c.TxWithOptions(ctx, nil, func(tx *client.Client) error {
		if _, err := tx.User.Create().Set(query.User.Email.Set("outer@example.com")).Do(ctx); err != nil {
			return err
		}
		_ = tx.Tx(ctx, func(inner *client.Client) error {
			if _, err := inner.User.Create().Set(query.User.Email.Set("rolledback@example.com")).Do(ctx); err != nil {
				return err
			}
			return fmt.Errorf("force savepoint rollback")
		})
		return nil
	})
	if err != nil {
		t.Fatalf("TxWithOptions error: %v", err)
	}
	if u, err := c.User.FindUnique(ctx, query.User.Email.Equals("outer@example.com")); err != nil || u == nil {
		t.Fatalf("outer tx row should have committed: (%#v, %v)", u, err)
	}
	if u, err := c.User.FindUnique(ctx, query.User.Email.Equals("rolledback@example.com")); u != nil || !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("inner savepoint row should have rolled back: (%#v, %v)", u, err)
	}

	// The nested callback succeeds but its context expires before RELEASE.
	err = c.Tx(ctx, func(tx *client.Client) error {
		child, cancel := context.WithCancel(ctx)
		defer cancel()
		err := tx.Tx(child, func(inner *client.Client) error {
			_, err := inner.User.CreateOne(child, query.User.Email.Set("canceled@example.com"))
			cancel()
			return err
		})
		if !errors.Is(err, context.Canceled) {
			return fmt.Errorf("expected canceled savepoint, got %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.User.FindUnique(ctx, query.User.Email.Equals("canceled@example.com")); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("canceled savepoint persisted: %v", err)
	}

	// Concurrent shared QueryBuilder branching under -race.
	baseQ := c.Post.Query().Where(query.Post.Published.Equals(true))
	var wg sync.WaitGroup
	errCh := make(chan error, 16)
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 10; i++ {
				var q client.PostQueryBuilder
				if id%2 == 0 {
					q = baseQ.Where(query.Post.Title.Contains("50%_off\\")).Take(1)
				} else {
					q = baseQ.Where(query.Post.Title.StartsWith("普通")).OrderBy(query.Post.Title.Desc()).Take(5)
				}
				rows, err := q.Do(ctx)
				if err != nil {
					errCh <- err
					return
				}
				if len(rows) != 1 {
					errCh <- fmt.Errorf("goroutine %d got %d rows, want 1", id, len(rows))
					return
				}
			}
		}(g)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
}
`

func TestQueryMethodFieldCollisions(t *testing.T) {
	result := compiler.CompileFile("query.gcorm", []byte(`model Item {
 id Int @id
 where String?
 whereField String
 orderBy Int
 include Int
 take Int
 skip Int
 aND Int
 oR Int
 nOT Int
 cursor Int @map("position")
 cursorAfter Int @map("after_position")
}`))
	if result.HasErrors() {
		t.Fatal(result.Errors)
	}
	old := queryTmpl
	defer func() { queryTmpl = old }()
	for _, tmpl := range []string{old, old + "\n"} {
		queryTmpl = tmpl
		testGeneratedClient(t, result.Schema, `package client_test
import (
 "testing"
 "example.com/gentest/gen/query"
)
func TestQueryNames(t *testing.T) {
 q:=query.Item
 fields:=q.Where(q.WhereFieldField.Equals(nil),q.WhereField.Equals("x"),q.OrderByField.Equals(1),q.IncludeField.Equals(2),q.TakeField.Equals(3),q.SkipField.Equals(4),q.ANDField.Equals(5),q.ORField.Equals(6),q.NOTField.Equals(7),q.CursorField.Equals(8))
 if fields[0].Field!="where" || fields[1].Field!="where_field" || fields[9].Field!="position" {t.Fatal(fields)}
 var legacy func(string,any) query.ItemWhereClause = q.Cursor
 _ = legacy("id",1)
 if q.CursorAfterField.Equals(2).Field!="after_position" {t.Fatal("cursorAfter map")}
 if _,err:=q.CursorAfter([]query.ItemOrderByClause{q.CursorAfterField.Desc()},2);err!=nil{t.Fatal(err)}
}
`)
	}
}

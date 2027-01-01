package migrate

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arsfy/gcorm/pkg/schema/ast"
	"github.com/arsfy/gcorm/pkg/schema/compiler"
	"github.com/arsfy/gcorm/pkg/schema/ir"
	"github.com/arsfy/gcorm/pkg/tooling/internal/buildinfo"
)

// testSchemaGCO is a minimal .gcorm schema used by integration tests.
const testSchemaGCO = `datasource db {
  provider = "postgresql"
  url      = env("DATABASE_URL")
}

model User {
  id    String @id @default(uuid())
  email String @unique
  name  String?
}
`

// writeTestSchema creates a temporary directory with a .gcorm schema file and
// returns its path. The caller does not need to clean up; t.TempDir handles it.
func writeTestSchema(t *testing.T, content string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "schema")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "schema.gcorm"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestRunDiff(t *testing.T) {
	schemaDir := writeTestSchema(t, testSchemaGCO)
	migDir := filepath.Join(t.TempDir(), "migrations")

	err := runDiff([]string{"--name", "init", "--dir", migDir, "--schema", schemaDir})
	if err != nil {
		t.Fatalf("runDiff() error: %v", err)
	}

	// Check migration directory was created.
	entries, err := os.ReadDir(migDir)
	if err != nil {
		t.Fatalf("read migrations dir: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("expected 1 migration dir, got %d", len(entries))
	}

	migName := entries[0].Name()
	if !strings.Contains(migName, "init") {
		t.Errorf("migration dir %q doesn't contain 'init'", migName)
	}

	// Check files exist.
	migPath := filepath.Join(migDir, migName)
	for _, f := range []string{"up.sql", "down.sql", "manifest.json"} {
		if _, err := os.Stat(filepath.Join(migPath, f)); err != nil {
			t.Errorf("missing file %s: %v", f, err)
		}
	}

	// Verify manifest JSON.
	data, err := os.ReadFile(filepath.Join(migPath, "manifest.json"))
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}

	var manifest MigrationManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatalf("parse manifest: %v", err)
	}

	if manifest.Description != "init" {
		t.Errorf("manifest description = %q, want %q", manifest.Description, "init")
	}
	if manifest.Checksum == "" {
		t.Error("manifest checksum is empty")
	}
	if manifest.ToolVersion != buildinfo.Version() {
		t.Errorf("manifest toolVersion = %q, want %q", manifest.ToolVersion, buildinfo.Version())
	}
	if manifest.SchemaSnapshot == nil {
		t.Fatal("manifest schema snapshot is missing")
	}
	if manifest.SchemaSnapshot.Datasource == nil {
		t.Fatal("manifest schema snapshot datasource is missing")
	}
	if manifest.SchemaSnapshot.Datasource.URL != "" || manifest.SchemaSnapshot.Datasource.EnvVar != "" {
		t.Fatalf("manifest schema snapshot retained datasource credentials: %+v", manifest.SchemaSnapshot.Datasource)
	}
	if len(manifest.SchemaSnapshot.Generators) != 0 {
		t.Fatalf("manifest schema snapshot retained generators: %+v", manifest.SchemaSnapshot.Generators)
	}
}

func TestRunDiffUsesLatestSchemaSnapshot(t *testing.T) {
	initial := `datasource db {
  provider = "postgresql"
  url      = env("DATABASE_URL")
}

model User {
  id String @id
}
`
	updated := `datasource db {
  provider = "postgresql"
  url      = env("DATABASE_URL")
}

model User {
  id  String @id
  bio String?
}
`
	schemaDir := writeTestSchema(t, initial)
	migDir := filepath.Join(t.TempDir(), "migrations")

	if err := runDiff([]string{"--name", "change", "--dir", migDir, "--schema", schemaDir}); err != nil {
		t.Fatalf("first runDiff() error: %v", err)
	}
	if err := os.WriteFile(filepath.Join(schemaDir, "schema.gcorm"), []byte(updated), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := runDiff([]string{"--name", "change", "--dir", migDir, "--schema", schemaDir}); err != nil {
		t.Fatalf("second runDiff() error: %v", err)
	}

	entries, err := os.ReadDir(migDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("expected two migration directories, got %d", len(entries))
	}
	secondPath := filepath.Join(migDir, entries[1].Name())
	upSQL, err := os.ReadFile(filepath.Join(secondPath, "up.sql"))
	if err != nil {
		t.Fatal(err)
	}
	up := string(upSQL)
	if !strings.Contains(up, `ALTER TABLE "User" ADD COLUMN "bio" TEXT;`) {
		t.Fatalf("second migration should add only bio column:\n%s", up)
	}
	if strings.Contains(up, "CREATE TABLE") {
		t.Fatalf("second migration unexpectedly recreated the table:\n%s", up)
	}

	data, err := os.ReadFile(filepath.Join(secondPath, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest MigrationManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatal(err)
	}
	if len(manifest.Changes) != 1 || manifest.Changes[0].Type != string(AddColumn) || manifest.Changes[0].Field != "bio" {
		t.Fatalf("second migration changes = %+v, want one AddColumn User.bio", manifest.Changes)
	}
}

func TestCreateMigrationDirectoryAvoidsCollision(t *testing.T) {
	migDir := filepath.Join(t.TempDir(), "migrations")
	firstName, firstPath, err := createMigrationDirectory(migDir, "20260101_120000", "change")
	if err != nil {
		t.Fatal(err)
	}
	secondName, secondPath, err := createMigrationDirectory(migDir, "20260101_120000", "change")
	if err != nil {
		t.Fatal(err)
	}
	if firstName == secondName || firstPath == secondPath {
		t.Fatalf("collision reused migration directory %q", firstPath)
	}
	if secondName != "20260101_120000_change_001" {
		t.Fatalf("collision suffix = %q", secondName)
	}
}

func TestLoadPreviousSchemaRejectsLegacyManifest(t *testing.T) {
	migDir := filepath.Join(t.TempDir(), "migrations")
	migPath := filepath.Join(migDir, "20260101_120000_init")
	if err := os.MkdirAll(migPath, 0o755); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(MigrationManifest{ID: "20260101_120000_init"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(migPath, "manifest.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadPreviousSchema(migDir); err == nil || !strings.Contains(err.Error(), "no schema snapshot") {
		t.Fatalf("loadPreviousSchema() error = %v, want missing snapshot error", err)
	}
}

func TestLoadPreviousSchemaUsesCreatedAtBeforeDirectoryName(t *testing.T) {
	migDir := filepath.Join(t.TempDir(), "migrations")
	baseTime := time.Date(2026, time.January, 1, 12, 0, 0, 0, time.UTC)
	writeManifest := func(dirName string, createdAt time.Time, modelName string) {
		t.Helper()
		migPath := filepath.Join(migDir, dirName)
		if err := os.MkdirAll(migPath, 0o755); err != nil {
			t.Fatal(err)
		}
		manifest := MigrationManifest{
			ID:        dirName,
			CreatedAt: createdAt,
			SchemaSnapshot: &ir.Schema{Models: []*ir.Model{{
				Name: modelName,
			}}},
		}
		data, err := json.Marshal(manifest)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(migPath, "manifest.json"), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	writeManifest("20260101_120000_z", baseTime.Add(100*time.Millisecond), "Older")
	writeManifest("20260101_120000_a", baseTime.Add(900*time.Millisecond), "Newer")

	schema, err := loadPreviousSchema(migDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"20260101_120000_z", "20260101_120000_a"} {
		if err := os.WriteFile(filepath.Join(migDir, id, "up.sql"), []byte("SELECT 1;"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	pending, err := loadLocalMigrations(migDir)
	if err != nil || len(pending) != 2 || pending[0].ID != "20260101_120000_z" || pending[1].ID != "20260101_120000_a" {
		t.Fatalf("migration execution order differs from snapshot order: %+v %v", pending, err)
	}
	if schema == nil || len(schema.Models) != 1 || schema.Models[0].Name != "Newer" {
		t.Fatalf("loadPreviousSchema() = %#v, want snapshot from newer a migration", schema)
	}
}

func TestCredentialFreeSchemaSnapshotClearsSourceLocations(t *testing.T) {
	const sourcePath = "/Users/alice/private/project/schema/schema.gcorm"
	span := ast.Span{
		Start: ast.Position{File: sourcePath, Line: 1, Column: 1},
		End:   ast.Position{File: sourcePath, Line: 2, Column: 1},
	}
	schema := &ir.Schema{
		Datasource: &ir.Datasource{
			Provider: "postgresql",
			URL:      "postgresql://user:password@localhost/db",
			Span:     span,
		},
		Generators: []*ir.Generator{{Output: sourcePath, Span: span}},
		Models: []*ir.Model{{
			Name: "User",
			Span: span,
			Fields: []*ir.Field{{
				Name:       "id",
				Type:       ir.FieldKindScalar,
				ScalarType: "String",
				Span:       span,
			}},
			Relations: []*ir.Relation{{
				Field: &ir.Field{Name: "posts", Type: ir.FieldKindRelation, Span: span},
			}},
			Indexes: []*ir.Index{{Name: "idx_user_id", Fields: []string{"id"}, Span: span}},
		}},
		Enums: []*ir.Enum{{Name: "Role", Span: span}},
	}

	snapshot, err := credentialFreeSchemaSnapshot(schema)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), sourcePath) || strings.Contains(string(data), "password") {
		t.Fatalf("snapshot leaked source path or credentials: %s", data)
	}
	if snapshot.Datasource.Span != (ast.Span{}) ||
		snapshot.Models[0].Span != (ast.Span{}) ||
		snapshot.Models[0].Fields[0].Span != (ast.Span{}) ||
		snapshot.Models[0].Relations[0].Field.Span != (ast.Span{}) ||
		snapshot.Models[0].Indexes[0].Span != (ast.Span{}) ||
		snapshot.Enums[0].Span != (ast.Span{}) {
		t.Fatalf("snapshot retained source spans: %#v", snapshot)
	}
}

func TestValidateMigrationNameRejectsPathTraversal(t *testing.T) {
	for _, name := range []string{"../escape", `..\\escape`, ".", "..", "nested/name"} {
		if err := validateMigrationName(name); err == nil {
			t.Errorf("validateMigrationName(%q) unexpectedly succeeded", name)
		}
	}
	for _, name := range []string{"init", "add_users", "add-users-2"} {
		if err := validateMigrationName(name); err != nil {
			t.Errorf("validateMigrationName(%q) error: %v", name, err)
		}
	}
}

func TestRunDiffWithSchema(t *testing.T) {
	schema := `datasource db {
  provider = "postgresql"
  url      = env("DATABASE_URL")
}

model User {
  id    String @id @default(uuid())
  email String @unique
  name  String?
}

model Post {
  id    String @id @default(uuid())
  title String
}
`
	schemaDir := writeTestSchema(t, schema)
	migDir := filepath.Join(t.TempDir(), "migrations")

	err := runDiff([]string{"--name", "initial", "--schema", schemaDir, "--dir", migDir})
	if err != nil {
		t.Fatalf("runDiff() error: %v", err)
	}

	entries, err := os.ReadDir(migDir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected 1 migration entry, got err=%v entries=%d", err, len(entries))
	}

	migPath := filepath.Join(migDir, entries[0].Name())

	// Verify up.sql contains actual DDL, not stub SQL.
	upSQL, err := os.ReadFile(filepath.Join(migPath, "up.sql"))
	if err != nil {
		t.Fatal(err)
	}
	up := string(upSQL)
	if !strings.Contains(up, "CREATE TABLE") {
		t.Error("up.sql should contain CREATE TABLE")
	}
	if strings.Contains(up, "TODO") {
		t.Error("up.sql should not contain stub TODO comment")
	}

	// Verify down.sql has rollback SQL.
	downSQL, err := os.ReadFile(filepath.Join(migPath, "down.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(downSQL), "DROP TABLE") {
		t.Error("down.sql should contain DROP TABLE")
	}

	// Verify manifest includes changes and models.
	data, err := os.ReadFile(filepath.Join(migPath, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest MigrationManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatal(err)
	}
	if len(manifest.Changes) == 0 {
		t.Error("manifest should have changes")
	}
	if len(manifest.Models) != 2 {
		t.Errorf("manifest should list 2 models, got %d: %v", len(manifest.Models), manifest.Models)
	}
	// Verify each change has a CreateTable type.
	for _, cr := range manifest.Changes {
		if cr.Type != "CreateTable" {
			t.Errorf("unexpected change type %q for initial migration", cr.Type)
		}
	}
}

func TestRunDiffNoChanges(t *testing.T) {
	// A schema with no models produces zero diff against an empty previous schema.
	schema := `datasource db {
  provider = "postgresql"
  url      = env("DATABASE_URL")
}
`
	schemaDir := writeTestSchema(t, schema)
	migDir := filepath.Join(t.TempDir(), "migrations")

	err := runDiff([]string{"--name", "empty", "--schema", schemaDir, "--dir", migDir})
	if err != nil {
		t.Fatalf("runDiff() error: %v", err)
	}

	// No migration directory should be created.
	if entries, err := os.ReadDir(migDir); err == nil && len(entries) > 0 {
		t.Errorf("expected no migration directories, got %d", len(entries))
	}
}

func TestImplicitPostgresNames(t *testing.T) {
	for _, decl := range []string{
		`@@trigger(name:"NAME",timing:After,event:Insert,body:"BEGIN RETURN NEW; END;")`,
		`@@index([id], name:"NAME", expression:"abs(id)")`,
		`@@unique([id], name:"NAME")`,
	} {
		src := "model Item {\n id Int @id\n " + strings.Replace(decl, "NAME", strings.Repeat("x", 64), 1) + "\n}"
		dir := writeTestSchema(t, src)
		if err := runInitSQL([]string{"--schema", dir}); err == nil || !strings.Contains(err.Error(), "63 bytes") {
			t.Errorf("init-sql accepted %s: %v", decl, err)
		}
		if err := runDiff([]string{"--schema", dir, "--dir", t.TempDir(), "--name", "init"}); err == nil || !strings.Contains(err.Error(), "63 bytes") {
			t.Errorf("diff accepted %s: %v", decl, err)
		}
	}
}

func TestRunInitSQLWritesFullInitializationSQL(t *testing.T) {
	schema := `datasource db {
  provider = "sqlite"
  url      = "file:dev.db"
}

model User {
  id    String @id
  email String @unique
  name  String?
  posts Post[]
}

model Post {
  id       String @id
  title    String
  authorId String
  author   User   @relation(fields: [authorId], references: [id], onDelete: CASCADE)

  @@index([authorId])
}
`
	schemaDir := writeTestSchema(t, schema)
	outPath := filepath.Join(t.TempDir(), "db", "init.sql")

	if err := runInitSQL([]string{"--schema", schemaDir, "--output", outPath}); err != nil {
		t.Fatalf("runInitSQL() error: %v", err)
	}

	data, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read init sql: %v", err)
	}
	sql := string(data)
	for _, want := range []string{
		`CREATE TABLE "User"`,
		`CREATE TABLE "Post"`,
		`FOREIGN KEY ("author_id") REFERENCES "User" ("id") ON DELETE CASCADE`,
		`CREATE INDEX "idx_Post_author_id" ON "Post" ("author_id")`,
	} {
		if !strings.Contains(sql, want) {
			t.Fatalf("init sql missing %q:\n%s", want, sql)
		}
	}
}

func TestRunInitSQLDoesNotCreateMigrationDirectory(t *testing.T) {
	schemaDir := writeTestSchema(t, testSchemaGCO)
	dir := t.TempDir()
	outPath := filepath.Join(dir, "init.sql")

	oldWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(oldWD)
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}

	if err := runInitSQL([]string{"--schema", schemaDir, "--output", outPath}); err != nil {
		t.Fatalf("runInitSQL() error: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "migrations")); !os.IsNotExist(err) {
		t.Fatalf("migrations directory should not be created, stat err=%v", err)
	}
}

func TestRunSubcommands(t *testing.T) {
	// runDeploy with no migrations dir should not error.
	if err := runDeploy(nil); err != nil {
		t.Errorf("runDeploy(nil) error: %v", err)
	}
	// runResolve with no args should return a usage error.
	if err := runResolve(nil); err == nil {
		t.Error("runResolve(nil) should return usage error")
	}
}

func TestRunDeployListsMigrations(t *testing.T) {
	dir := t.TempDir()
	migDir := filepath.Join(dir, "migrations")

	// Create two migration directories with manifests.
	for _, name := range []string{"20240101_000000_first", "20240102_000000_second"} {
		p := filepath.Join(migDir, name)
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		manifest := MigrationManifest{ID: name, ToolVersion: "0.1.0"}
		data, _ := json.Marshal(manifest)
		if err := os.WriteFile(filepath.Join(p, "manifest.json"), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Should not error; just lists them.
	if err := runDeploy([]string{"--dir", migDir}); err != nil {
		t.Fatalf("runDeploy() error: %v", err)
	}
}

func TestRunResolveValidation(t *testing.T) {
	// No arguments → error.
	if err := runResolve(nil); err == nil {
		t.Error("expected error for missing args")
	}

	// Missing migration_id → error.
	if err := runResolve([]string{"--applied"}); err == nil {
		t.Error("expected error for --applied without migration id")
	}

	// Non-existent migration → error.
	dir := t.TempDir()
	migDir := filepath.Join(dir, "migrations")
	if err := os.MkdirAll(migDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := runResolve([]string{"--applied", "nonexistent", "--dir", migDir}); err == nil {
		t.Error("expected error for nonexistent migration")
	}

	// Valid migration → success.
	migName := "20240101_000000_test"
	if err := os.MkdirAll(filepath.Join(migDir, migName), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := runResolve([]string{"--applied", migName, "--dir", migDir}); err != nil {
		t.Errorf("runResolve() error: %v", err)
	}
}

func TestDetectDialect(t *testing.T) {
	tests := []struct {
		name   string
		schema *ir.Schema
		want   string
	}{
		{"nil schema", nil, "postgresql"},
		{"nil datasource", &ir.Schema{}, "postgresql"},
		{"postgresql", &ir.Schema{Datasource: &ir.Datasource{Provider: "postgresql"}}, "postgresql"},
		{"mysql", &ir.Schema{Datasource: &ir.Datasource{Provider: "mysql"}}, "mysql"},
		{"sqlite", &ir.Schema{Datasource: &ir.Datasource{Provider: "sqlite"}}, "sqlite"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := detectDialectFromSchema(tt.schema)
			if got != tt.want {
				t.Errorf("detectDialectFromSchema() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestRunUnknownSubcommand(t *testing.T) {
	err := Run([]string{"unknown"})
	if err == nil {
		t.Fatal("expected error for unknown subcommand")
	}
}

func TestRunNoSubcommand(t *testing.T) {
	err := Run(nil)
	if err == nil {
		t.Fatal("expected error for missing subcommand")
	}
}

func TestChecksumString(t *testing.T) {
	s1 := checksumString("hello")
	s2 := checksumString("hello")
	s3 := checksumString("world")

	if s1 != s2 {
		t.Error("same input should produce same checksum")
	}
	if s1 == s3 {
		t.Error("different input should produce different checksum")
	}
	if len(s1) != 64 { // sha256 hex
		t.Errorf("checksum length = %d, want 64", len(s1))
	}
}

func TestCreateMigrationsTable(t *testing.T) {
	for _, dialect := range []string{"postgresql", "mysql", "sqlite"} {
		sql := CreateMigrationsTable(dialect)
		if !strings.Contains(sql, "__gco_migrations") {
			t.Errorf("%s: missing table name", dialect)
		}
		if !strings.Contains(sql, "checksum") {
			t.Errorf("%s: missing checksum column", dialect)
		}
		if !strings.Contains(sql, "applied_at") {
			t.Errorf("%s: missing applied_at column", dialect)
		}
	}
}

func TestRunDevCreatesMigration(t *testing.T) {
	schemaDir := writeTestSchema(t, testSchemaGCO)
	migDir := filepath.Join(t.TempDir(), "migrations")

	if err := Run([]string{"dev", "--name", "init", "--dir", migDir, "--schema", schemaDir}); err != nil {
		t.Fatalf("Run(dev) error: %v", err)
	}

	entries, err := os.ReadDir(migDir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected 1 migration dir, got err=%v entries=%d", err, len(entries))
	}
}

func TestRunDeployThroughRun(t *testing.T) {
	migDir := filepath.Join(t.TempDir(), "migrations")
	if err := Run([]string{"deploy", "--dir", migDir}); err != nil {
		t.Fatalf("Run(deploy) error: %v", err)
	}
}

func TestRunDiffRejectsInvalidName(t *testing.T) {
	schemaDir := writeTestSchema(t, testSchemaGCO)
	migDir := filepath.Join(t.TempDir(), "migrations")

	err := runDiff([]string{"--name", "bad/name", "--dir", migDir, "--schema", schemaDir})
	if err == nil {
		t.Fatal("runDiff() should reject invalid migration name")
	}
}

func TestRunDiffMissingSchema(t *testing.T) {
	migDir := filepath.Join(t.TempDir(), "migrations")
	missing := filepath.Join(t.TempDir(), "no-such-schema")

	if err := runDiff([]string{"--name", "init", "--dir", migDir, "--schema", missing}); err == nil {
		t.Fatal("runDiff() should fail for a missing schema path")
	}
}

func TestRunInitSQLMissingSchema(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "no-such-schema")
	if err := runInitSQL([]string{"--schema", missing}); err == nil {
		t.Fatal("runInitSQL() should fail for a missing schema path")
	}
}

func TestLoadPreviousSchemaCorruptManifest(t *testing.T) {
	migDir := filepath.Join(t.TempDir(), "migrations")
	migPath := filepath.Join(migDir, "20260101_120000_init")
	if err := os.MkdirAll(migPath, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(migPath, "manifest.json"), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := loadPreviousSchema(migDir)
	if err == nil || !strings.Contains(err.Error(), "parse migration manifest") {
		t.Fatalf("loadPreviousSchema() error = %v, want parse error", err)
	}
}

func TestCredentialFreeSchemaSnapshotNil(t *testing.T) {
	snapshot, err := credentialFreeSchemaSnapshot(nil)
	if err != nil || snapshot != nil {
		t.Fatalf("credentialFreeSchemaSnapshot(nil) = %v, %v, want nil, nil", snapshot, err)
	}
}

func TestRunInitSQLThroughRun(t *testing.T) {
	schemaDir := writeTestSchema(t, testSchemaGCO)
	outPath := filepath.Join(t.TempDir(), "init.sql")

	if err := Run([]string{"init-sql", "--schema", schemaDir, "--output", outPath}); err != nil {
		t.Fatalf("Run(init-sql) error: %v", err)
	}
	data, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "CREATE TABLE") {
		t.Fatalf("init.sql missing CREATE TABLE:\n%s", data)
	}
}

func TestRunResolveThroughRun(t *testing.T) {
	migDir := filepath.Join(t.TempDir(), "migrations")
	migName := "20240101_000000_test"
	if err := os.MkdirAll(filepath.Join(migDir, migName), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := Run([]string{"resolve", "--rolled-back", migName, "--dir", migDir}); err != nil {
		t.Fatalf("Run(resolve) error: %v", err)
	}
}

// TestRunDiffResolvesMigrationDirRelativeToConfig verifies that a relative
// migrationDir from the configuration file is resolved against the directory
// containing that file, not the process working directory.
func TestRunDiffResolvesMigrationDirRelativeToConfig(t *testing.T) {
	dir := t.TempDir()
	projDir := filepath.Join(dir, "proj")
	if err := os.Mkdir(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	schemaDir := writeTestSchema(t, testSchemaGCO)

	cfgPath := filepath.Join(projDir, "gco.config.yaml")
	if err := os.WriteFile(cfgPath, []byte("migrationDir: dbmigs\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	err := runDiff([]string{"--name", "init", "--schema", schemaDir, "--config", cfgPath})
	if err != nil {
		t.Fatalf("runDiff() error: %v", err)
	}

	entries, err := os.ReadDir(filepath.Join(projDir, "dbmigs"))
	if err != nil {
		t.Fatalf("migration directory not created next to config file: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("expected 1 migration dir, got %d", len(entries))
	}

	// The default cwd-relative directory must not have been created.
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(cwd, "dbmigs")); !os.IsNotExist(err) {
		t.Errorf("migration directory should not be created relative to cwd")
	}
}

// TestRunDiffExplicitDirIgnoresConfig ensures an explicit --dir flag takes
// precedence over migrationDir from the configuration file.
func TestRunDiffExplicitDirIgnoresConfig(t *testing.T) {
	schemaDir := writeTestSchema(t, testSchemaGCO)
	migDir := filepath.Join(t.TempDir(), "migrations")

	cfgPath := filepath.Join(t.TempDir(), "gco.config.yaml")
	if err := os.WriteFile(cfgPath, []byte("migrationDir: dbmigs\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	err := runDiff([]string{"--name", "init", "--dir", migDir, "--schema", schemaDir, "--config", cfgPath})
	if err != nil {
		t.Fatalf("runDiff() error: %v", err)
	}

	entries, err := os.ReadDir(migDir)
	if err != nil {
		t.Fatalf("read migrations dir: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("expected 1 migration dir, got %d", len(entries))
	}
}

func TestRunDiffExplicitDefaultDirIgnoresConfig(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	schemaDir := writeTestSchema(t, testSchemaGCO)
	cfgPath := filepath.Join(t.TempDir(), "gco.config.yaml")
	if err := os.WriteFile(cfgPath, []byte("migrationDir: dbmigs\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := runDiff([]string{"--schema", schemaDir, "--config", cfgPath, "--dir", "migrations"}); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(filepath.Join(dir, "migrations"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("explicit migrations directory: entries=%v, error=%v", entries, err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(cfgPath), "dbmigs")); !os.IsNotExist(err) {
		t.Fatalf("config directory must not be used: %v", err)
	}
}

func TestRejectUnsafeMigrationFlags(t *testing.T) {
	for _, args := range [][]string{
		{"deploy", "--dry-run"}, {"dev", "--url", "--schema"}, {"init-sql", "--output="},
		{"diff", "--dir"}, {"status", "--url", "postgresql://user:secret@host", "--url", "other"},
		{"resolve", "--applied", "a", "--rolled-back", "b"},
	} {
		if err := Run(args); err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatalf("%q: %v", args, err)
		}
	}
	for _, provider := range []string{"postgresql", "mysql"} {
		_, _, err := openMigrateDB(provider, provider+"://user:secret@h%zz/db")
		if err == nil || strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: %v", provider, err)
		}
	}
}

func TestDeploymentRejectsIncompleteSourcesAndWrongProvider(t *testing.T) {
	root := writeTestSchema(t, testSchemaGCO+`
seed Initial {
 mode=Once
 source=sqlFile("missing.sql")
}
`)
	if err := Run([]string{"deploy", "--dir", t.TempDir(), "--schema", root}); err == nil || !strings.Contains(err.Error(), "missing.sql") {
		t.Fatalf("missing source downgraded to offline mode: %v", err)
	}
	if _, _, ok, err := resolveMigrateConnection("file:sample.db", "sqlite", root, ""); err != nil || !ok {
		t.Fatal("explicit deployment URL should not require original SQL files")
	}
	local := localMigration{ID: "example", Manifest: MigrationManifest{SchemaSnapshot: &ir.Schema{Datasource: &ir.Datasource{Provider: "postgresql"}}}}
	if _, err := openMigrationSession(t.Context(), nil, "sqlite", []localMigration{local}); err == nil || !strings.Contains(err.Error(), "targets postgresql") {
		t.Fatalf("provider mismatch: %v", err)
	}
}

func TestLegacyV029ManifestSnapshotRoundTrip(t *testing.T) {
	// Realistic v0.2.9 manifest.json: lacks Checks, UnmanagedIndexes, Identity,
	// Functions, Seeds, and multi-event/shared-function Trigger fields.
	const legacyManifest = `{
  "id": "20260419000000_init",
  "description": "init",
  "checksum": "legacy-checksum",
  "createdAt": "2026-04-19T00:00:00Z",
  "toolVersion": "0.2.9",
  "schemaSnapshot": {
    "Datasource": {"Name": "db", "Provider": "postgresql", "URL": "env(\"DATABASE_URL\")", "URLIsEnv": true, "EnvVar": "DATABASE_URL", "Schema": "aux"},
    "Models": [{
      "Name": "Item",
      "DBName": "item",
      "Schema": "aux",
      "Fields": [
        {"Name": "id", "DBName": "id", "Type": 0, "ScalarType": "BigInt", "IsID": true, "Default": {"IsFunction": true, "FuncName": "autoincrement"}},
        {"Name": "note", "DBName": "note", "Type": 0, "ScalarType": "String"}
      ],
      "PrimaryKey": {"Fields": ["id"]},
      "Triggers": [{
        "Name": "item_audit",
        "Timing": "AFTER",
        "Event": "UPDATE",
        "Columns": ["note"],
        "Body": "BEGIN RETURN NEW; END;"
      }]
    }]
  }
}`
	migDir := t.TempDir()
	entryDir := filepath.Join(migDir, "20260419000000_init")
	if err := os.MkdirAll(entryDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(entryDir, "manifest.json"), []byte(legacyManifest), 0o644); err != nil {
		t.Fatal(err)
	}

	prev, err := loadPreviousSchema(migDir)
	if err != nil {
		t.Fatalf("loadPreviousSchema() error = %v", err)
	}
	if prev == nil || len(prev.Models) != 1 || prev.Models[0].Fields[0].Identity != "" || len(prev.Models[0].Triggers) != 1 {
		t.Fatalf("unexpected legacy snapshot: %+v", prev)
	}

	// Same declaration using current compiler (with legacy autoincrement + single-event trigger) must be a no-op.
	const src = `datasource db {
  provider = "postgresql"
  url      = env("DATABASE_URL")
  schema   = "aux"
}
model Item {
  id   BigInt @id @default(autoincrement())
  note String
  @@map("item")
  @@schema("aux")
  @@trigger(name: "item_audit", timing: After, event: Update, columns: [note], body: "BEGIN RETURN NEW; END;")
}`
	compile := func(text string) *ir.Schema {
		t.Helper()
		res := compiler.CompileFile("schema.gcorm", []byte(text))
		if res.HasErrors() {
			t.Fatalf("compile error: %v", res.Errors)
		}
		return res.Schema
	}
	current := compile(src)
	if cs := Diff(prev, current); cs.Err != nil || len(cs.Changes) != 0 {
		t.Fatalf("expected zero diff against legacy v0.2.9 snapshot, got err=%v changes=%+v", cs.Err, cs.Changes)
	}
	// Switching to explicit @identity(ByDefault) is also compatible with legacy autoincrement().
	byDefault := compile(strings.Replace(src, "@default(autoincrement())", "@identity(ByDefault)", 1))
	if cs := Diff(prev, byDefault); cs.Err != nil || len(cs.Changes) != 0 {
		t.Fatalf("expected zero diff from legacy autoincrement() to @identity(ByDefault), got err=%v changes=%+v", cs.Err, cs.Changes)
	}
	// Switching to explicit @identity(Always) produces only AlterIdentity.
	always := compile(strings.Replace(src, "@default(autoincrement())", "@identity(Always)", 1))
	if cs := Diff(prev, always); cs.Err != nil || len(cs.Changes) != 1 || cs.Changes[0].Type != AlterIdentity {
		t.Fatalf("expected single AlterIdentity from legacy autoincrement() to @identity(Always), got err=%v changes=%+v", cs.Err, cs.Changes)
	}
}

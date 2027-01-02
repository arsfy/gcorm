package introspect

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"

	"github.com/arsfy/gcorm/pkg/schema/compiler"
)

// TestIntrospectMySQLSchemaCompiles introspects a live MySQL database and
// verifies the generated .gcorm schema compiles cleanly.
// Requires GCO_TEST_MYSQL_DSN or GCORM_TEST_MYSQL_DSN.
func TestIntrospectMySQLSchemaCompiles(t *testing.T) {
	rawDSN := os.Getenv("GCO_TEST_MYSQL_DSN")
	if rawDSN == "" {
		rawDSN = os.Getenv("GCORM_TEST_MYSQL_DSN")
	}
	if rawDSN == "" {
		t.Skip("GCO_TEST_MYSQL_DSN / GCORM_TEST_MYSQL_DSN not set")
	}

	cfg, err := mysql.ParseDSN(rawDSN)
	if err != nil {
		t.Fatalf("parse MySQL DSN: %v", err)
	}
	admin, err := sql.Open("mysql", rawDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()

	dbName := fmt.Sprintf("gco_introspect_%d", time.Now().UnixNano())
	if _, err := admin.Exec("CREATE DATABASE `" + dbName + "`"); err != nil {
		t.Fatalf("create database: %v", err)
	}
	defer admin.Exec("DROP DATABASE `" + dbName + "`")

	cfg.DBName = dbName
	dsn := cfg.FormatDSN()
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	statements := []string{
		`CREATE TABLE users (
			id INT NOT NULL AUTO_INCREMENT PRIMARY KEY,
			email VARCHAR(191) NOT NULL UNIQUE,
			name VARCHAR(100),
			literal VARCHAR(100) DEFAULT 'NULL',
			active TINYINT(1) NOT NULL DEFAULT 1,
			created_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3)
		) ENGINE=InnoDB`,
		`CREATE TABLE counters (
			id INT PRIMARY KEY,
			total INT NOT NULL DEFAULT 0,
			note VARCHAR(30) NOT NULL DEFAULT '',
			quota BIGINT NOT NULL DEFAULT 1,
			label VARCHAR(30) NOT NULL DEFAULT '0',
			code VARCHAR(30) NOT NULL DEFAULT '1',
			hidden TINYINT(1) NOT NULL DEFAULT 0,
			enabled TINYINT(1) NOT NULL DEFAULT 1
		) ENGINE=InnoDB`,
		`CREATE TABLE posts (
			id INT NOT NULL AUTO_INCREMENT PRIMARY KEY,
			title VARCHAR(255) NOT NULL,
			author_id INT NOT NULL,
			INDEX posts_author_idx (author_id),
			CONSTRAINT posts_author_fk FOREIGN KEY (author_id) REFERENCES users(id)
		) ENGINE=InnoDB`,
	}
	for _, stmt := range statements {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}

	outDir := t.TempDir()
	if err := Run([]string{"--url", dsn, "--provider", "mysql", "--output", outDir}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(outDir, "schema.gcorm"))
	if err != nil {
		t.Fatal(err)
	}
	content := string(data)
	if strings.Count(content, `@default("NULL")`) != 1 {
		t.Fatalf("expected only the literal NULL default:\n%s", content)
	}
	result := compiler.CompileFile("schema.gcorm", data)
	if result.HasErrors() {
		t.Fatalf("generated MySQL schema does not compile: %v\n%s", result.Errors, content)
	}
	normalized := strings.Join(strings.Fields(content), " ")
	for _, want := range []string{
		`note String @default("")`, "total Int @default(0)", "quota BigInt @default(1)",
		`label String @default("0")`, `code String @default("1")`,
		"hidden Boolean @default(false)", "enabled Boolean @default(true)",
	} {
		if !strings.Contains(normalized, want) {
			t.Errorf("introspected defaults missing %q", want)
		}
	}
	for _, want := range []string{"model User", "model Post", "@relation("} {
		if !strings.Contains(content, want) {
			t.Errorf("introspected schema missing %q:\n%s", want, content)
		}
	}
}

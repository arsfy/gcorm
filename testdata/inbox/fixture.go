// Package inbox holds the shared PostgreSQL acceptance fixtures.
package inbox

import (
	"embed"
	"io/fs"
	"os"
	"strings"
	"testing"
	"testing/fstest"
)

//go:embed schema
var Files embed.FS

//go:embed existing.sql
var existing string

// Existing provisions a pre-existing application without using gcorm DDL.
func Existing(base string) string { return strings.ReplaceAll(existing, "{{b}}", base) }

// Project assigns the isolated test namespaces to all schema and SQL inputs.
func Project(t testing.TB, base string) fstest.MapFS {
	t.Helper()
	files := fstest.MapFS{}
	err := fs.WalkDir(Files, "schema", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := Files.ReadFile(path)
		if err != nil {
			return err
		}
		files[strings.TrimPrefix(path, "schema/")] = &fstest.MapFile{Data: []byte(strings.ReplaceAll(string(data), "{{b}}", base)), Mode: 0600}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func Write(t testing.TB, files fs.FS) string {
	t.Helper()
	path := t.TempDir()
	if err := os.CopyFS(path, files); err != nil {
		t.Fatal(err)
	}
	return path
}

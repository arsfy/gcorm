package schemautil

import (
	"embed"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/arsfy/gcorm/pkg/schema/compiler"
	"github.com/arsfy/gcorm/pkg/schema/formatter"
	"github.com/arsfy/gcorm/pkg/schema/parser"
)

//go:embed testdata/sources
var sourceFS embed.FS

func TestSQLFileSourcesAndHash(t *testing.T) {
	const schema = "nested/body.gcorm"
	const sql = "nested/sql/body.sql"
	src, err := fs.Sub(sourceFS, "testdata/sources")
	if err != nil {
		t.Fatal(err)
	}
	data, err := fs.ReadFile(src, schema)
	if err != nil {
		t.Fatal(err)
	}
	body, err := fs.ReadFile(src, sql)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{schema: string(data), sql: string(body)}
	dir := writeSchemaDir(t, files)
	disk, err := LoadFromConfig(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	embedded, err := LoadFS(sourceFS, "testdata/sources")
	if err != nil {
		t.Fatal(err)
	}
	mem := fstest.MapFS{schema: {Data: data}, sql: {Data: body}, "unused.sql": {Data: []byte{0}}}
	memory, err := LoadFS(mem, "")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(disk, embedded) || !reflect.DeepEqual(disk, memory) {
		t.Fatalf("%+v %+v %+v", disk, embedded, memory)
	}
	if memory.Hash != HashFiles(map[string][]byte{schema: data, sql: body}) {
		t.Fatal("missing SQL hash input")
	}
	for _, trigger := range memory.Schema.Models[0].Triggers {
		if trigger.Source != sql || trigger.Body != strings.TrimSpace(string(body)) {
			t.Fatalf("%+v", trigger)
		}
	}
	mem["unused.sql"].Data = []byte("update")
	other, err := LoadFS(mem, ".")
	if err != nil || other.Hash != memory.Hash {
		t.Fatal(err)
	}
	mem[sql].Data = []byte("BEGIN RETURN NEW; END;")
	edited, err := LoadFS(mem, ".")
	if err != nil || edited.Hash == memory.Hash {
		t.Fatal(err)
	}
	ds, err := parser.ParseMulti(map[string][]byte{schema: data})
	if err != nil {
		t.Fatal(err)
	}
	reads := 0
	if r := compiler.CompileWithSQL(ds, func(path string) ([]byte, error) {
		reads++
		if path != sql {
			t.Fatal(path)
		}
		return body, nil
	}); r.HasErrors() || reads != 1 {
		t.Fatal(reads, r.Errors)
	}
	formatted := formatter.Format(ds.Documents[0])
	if !strings.Contains(formatted, `sqlFile("sql/body.sql")`) || strings.Contains(formatted, "PERFORM") {
		t.Fatal(formatted)
	}
	if r := compiler.CompileFile(schema, data); !strings.Contains(fmt.Sprint(r.Errors), "requires a SQL resolver") {
		t.Fatal(r.Errors)
	}
}

func TestSQLFileRejectsInvalidInput(t *testing.T) {
	const content = `datasource db { provider = "postgresql" url = "unused" }
model Item {
 id Int @id
 @@trigger(name:"t", timing:Before, event:Insert, body:sqlFile(%s))
}`
	for _, arg := range []string{`""`, `"../bad.sql"`, `"dir/../bad.sql"`, `"/bad.sql"`, `"https://example.org/source.sql"`, `"C:\\bad.sql"`, `env("SQL")`, `"a","b"`, `"missing.sql"`} {
		_, err := LoadFS(fstest.MapFS{"main.gcorm": {Data: []byte(fmt.Sprintf(content, arg))}}, ".")
		if err == nil || !strings.Contains(err.Error(), "main.gcorm:4:") || !strings.Contains(err.Error(), "sqlFile") {
			t.Errorf("%s: %v", arg, err)
		}
	}
	data := fmt.Sprintf(content, `"script.sql"`)
	for _, body := range [][]byte{nil, []byte("  "), {0xff}, {0}} {
		_, err := LoadFS(fstest.MapFS{"main.gcorm": {Data: []byte(data)}, "script.sql": {Data: body}}, ".")
		if err == nil || !strings.Contains(err.Error(), "main.gcorm:4:") || !strings.Contains(err.Error(), "script.sql") {
			t.Fatal(err)
		}
	}
	dir := writeSchemaDir(t, map[string]string{"main.gcorm": data})
	outside := writeSchemaDir(t, map[string]string{"outside.sql": "BEGIN RETURN NEW; END;"})
	if err := os.Symlink(filepath.Join(outside, "outside.sql"), filepath.Join(dir, "script.sql")); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadFromConfig(dir, ""); err == nil || !strings.Contains(err.Error(), "main.gcorm:4:") || !strings.Contains(err.Error(), "script.sql") {
		t.Fatal(err)
	}
	if _, err := LoadFS(os.DirFS(dir), "."); err == nil || !strings.Contains(err.Error(), "main.gcorm:4:") || !strings.Contains(err.Error(), "script.sql") {
		t.Fatal(err)
	}
}

func TestLegacyHashWithoutSQLSources(t *testing.T) {
	files := map[string][]byte{"schema/db.gcorm": []byte(validSchema)}
	got, err := LoadFS(fstest.MapFS{"schema/db.gcorm": {Data: files["schema/db.gcorm"]}}, "schema")
	if err != nil || got.Hash != HashFiles(files) {
		t.Fatalf("legacy hash changed: %v %v", got, err)
	}
}

func BenchmarkSQLFileCompilation(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		if _, err := LoadFS(sourceFS, "testdata/sources"); err != nil {
			b.Fatal(err)
		}
	}
}

package schemasource

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"
)

func functionSource(name string) []byte {
	return []byte(fmt.Sprintf(`function %s {
 schema = "inbox"
 name = %q
 parameters = []
 returns = "integer"
 language = "sql"
 body = sqlFile("sql/fn.sql")
}`, name, strings.ToLower(name)))
}

func writeSources(t *testing.T, root, name, body string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(root, "sql"), 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "main.gcorm")
	if err := os.WriteFile(file, functionSource(name), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "sql", "fn.sql"), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	return filepath.ToSlash(file)
}

func TestDiskMultipleRoots(t *testing.T) {
	loadProject := func() *Project {
		root := t.TempDir()
		first, second := filepath.Join(root, "first"), filepath.Join(root, "second")
		left := writeSources(t, first, "First", "SELECT 1;")
		right := writeSources(t, second, "Second", "SELECT 2;")
		project, err := Disk([]string{first, second}, []string{right, left})
		if err != nil {
			t.Fatal(err)
		}
		if len(project.Inputs) != 4 || len(project.SQLSources) != 2 || len(project.Schema.Functions) != 2 {
			t.Fatalf("incomplete project: %+v", project)
		}
		for i, fn := range project.Schema.Functions {
			want := fmt.Sprintf("root%d/sql/fn.sql", i)
			sql := fmt.Sprintf("SELECT %d;", i+1)
			if fn.Source != want || fn.Body != sql || string(project.SQLSources[want]) != sql || string(project.Inputs[want]) != sql {
				t.Fatalf("unexpected function %d: %+v", i, fn)
			}
		}
		if _, err := Disk([]string{first}, []string{right}); err == nil || !strings.Contains(err.Error(), "outside configured roots") {
			t.Fatal(err)
		}
		return project
	}
	if !reflect.DeepEqual(loadProject(), loadProject()) {
		t.Fatal("relocation changed the logical project")
	}
}

func TestSingleFileRoot(t *testing.T) {
	const body = "SELECT 7;"
	file := writeSources(t, t.TempDir(), "Single", body)
	disk, err := Disk([]string{file}, []string{file})
	if err != nil {
		t.Fatal(err)
	}
	files := fstest.MapFS{
		"schema/main.gcorm": {Data: functionSource("Single")},
		"schema/sql/fn.sql": {Data: []byte(body)},
		"sql/fn.sql":        {Data: []byte("SELECT 0;")},
	}
	for _, root := range []string{"./schema/", filepath.FromSlash("schema/main.gcorm")} {
		memory, err := FS(files, root, []string{"schema/main.gcorm"})
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(disk, memory) || string(memory.SQLSources["sql/fn.sql"]) != body {
			t.Fatalf("%s: %+v", root, memory)
		}
	}
}

func TestInvalidSQLFileTypeAndSymlinkParent(t *testing.T) {
	files := fstest.MapFS{"main.gcorm": {Data: functionSource("Example")}, "sql/fn.sql/entry": {Data: []byte("SELECT 0;")}}
	if _, err := FS(files, ".", []string{"main.gcorm"}); err == nil || !strings.Contains(err.Error(), "regular SQL file") {
		t.Fatal(err)
	}
	root, outside := t.TempDir(), t.TempDir()
	writeSources(t, outside, "Outside", "SELECT 9;")
	file := filepath.Join(root, "main.gcorm")
	if err := os.WriteFile(file, functionSource("Example"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "sql"), filepath.Join(root, "sql")); err != nil {
		t.Fatal(err)
	}
	check := func(err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "symbolic link") || !strings.Contains(err.Error(), "main.gcorm:") || !strings.Contains(err.Error(), "sql/fn.sql") {
			t.Fatal(err)
		}
	}
	_, err := Disk([]string{root}, []string{filepath.ToSlash(file)})
	check(err)
	_, err = FS(os.DirFS(root), ".", []string{"main.gcorm"})
	check(err)
}

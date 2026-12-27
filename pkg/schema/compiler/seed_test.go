package compiler

import (
	"fmt"
	"strings"
	"testing"

	"github.com/arsfy/gcorm/pkg/schema/formatter"
	"github.com/arsfy/gcorm/pkg/schema/parser"
)

func TestCompileSeed(t *testing.T) {
	const seed = `seed Init {
 mode=Once
 source=sqlFile("seeds/run_state.sql")
 dependsOn=[RunState]
}`
	compile := func(provider, block, sql string) *CompileResult {
		t.Helper()
		text := fmt.Sprintf(`datasource db {
 provider=%q
 url="unused"
}
model RunState {
 id Int @id
}
%s`, provider, block)
		files, err := parser.ParseMulti(map[string][]byte{"project/main.gcorm": []byte(text)})
		if err != nil {
			t.Fatal(err)
		}
		formatted := formatter.Format(files.Documents[0])
		doc, err := parser.Parse("main.gcorm", []byte(formatted))
		if err != nil || formatter.Format(doc) != formatted {
			t.Fatal(formatted, err)
		}
		return CompileWithSQL(files, func(name string) ([]byte, error) {
			if name != "project/seeds/run_state.sql" {
				t.Fatalf("bad source %s", name)
			}
			return []byte(sql), nil
		})
	}
	const sql = `INSERT INTO "RunState" VALUES (1);`
	r := compile("postgresql", seed, sql)
	if r.HasErrors() || len(r.Schema.Seeds) != 1 {
		t.Fatal(r.Errors)
	}
	s := r.Schema.Seeds[0]
	if len(s.Checksum) != 64 || len(s.Statements) != 1 || s.Source != "project/seeds/run_state.sql" || s.Mode != "Once" || s.Name != "Init" || s.DependsOn[0] != "RunState" {
		t.Fatal(s)
	}
	for _, tc := range []struct{ provider, block, src, want string }{
		{"mysql", seed, sql, "postgresql"},
		{"sqlite", seed, sql, "postgresql"},
		{"postgresql", strings.Replace(seed, "Once", "Always", 1), sql, "seed mode"},
		{"postgresql", strings.Replace(seed, `sqlFile("seeds/run_state.sql")`, `"literal"`, 1), sql, "sqlFile"},
		{"postgresql", strings.Replace(seed, "RunState", "Unknown", 1), sql, "unknown seed dependency"},
		{"postgresql", seed + "\n" + seed, sql, "duplicate seed"},
		{"postgresql", seed, sql + " /* hi */ COMMIT;", "transaction control"},
	} {
		r := compile(tc.provider, tc.block, tc.src)
		if !r.HasErrors() || !strings.Contains(fmt.Sprint(r.Errors), tc.want) || !strings.Contains(fmt.Sprint(r.Errors), "project/main.gcorm:") {
			t.Errorf("want %s, got %v", tc.want, r.Errors)
		}
	}
}

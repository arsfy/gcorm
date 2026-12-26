package compiler

import (
	"fmt"
	"strings"
	"testing"

	"github.com/arsfy/gcorm/pkg/schema/parser"
)

// Validate the same source under all providers. Unsupported operations must
// fail at compile time even when an SQL resolver supplies valid source files.
func TestCompilePostgresFeatureMatrix(t *testing.T) {
	const project = `datasource db { provider=%q url="unused" }
model Entry {
 id Int @id @identity(Always)
 code Int
 @@unique([code], name:"positive_codes", where:"code > 0")
 @@unmanagedIndex("by_code")
 @@check(name:"in_range", expression:"code > -1")
 @@trigger(name:"inline_hook", timing:Before, event:Insert, body:sqlFile("hook.sql"))
 @@trigger(name:"shared_hook", timing:After, events:[Insert, Update], function:Shared, args:["code"])
}
function Shared {
 schema="app"
 name="shared"
 parameters=[]
 returns="trigger"
 language="plpgsql"
 body=sqlFile("hook.sql")
}
seed Init {
 mode=Once
 source=sqlFile("init.sql")
 dependsOn=[Entry]
}`
	for _, provider := range []string{"postgresql", "mysql", "sqlite"} {
		t.Run(provider, func(t *testing.T) {
			docs, err := parser.ParseMulti(map[string][]byte{"matrix.gcorm": []byte(fmt.Sprintf(project, provider))})
			if err != nil {
				t.Fatal(err)
			}
			result := CompileWithSQL(docs, func(name string) ([]byte, error) {
				switch name {
				case "hook.sql":
					return []byte("BEGIN RETURN NEW; END;"), nil
				case "init.sql":
					return []byte(`INSERT INTO "Entry" (code) VALUES (1);`), nil
				default:
					return nil, fmt.Errorf("unexpected SQL source %q", name)
				}
			})
			if provider == "postgresql" {
				if result.HasErrors() {
					t.Fatal(result.Errors)
				}
				return
			}
			for _, feature := range []string{"@identity", "@@unmanagedIndex", "@@check", "@@trigger events", "@@trigger function", "sqlFile", "function", "seed"} {
				found := false
				for _, err := range result.Errors {
					if strings.Contains(err.Error(), "matrix.gcorm:") && strings.Contains(err.Error(), "error: "+feature+" is only supported by postgresql") {
						found = true
						break
					}
				}
				if !found {
					t.Errorf("missing %s provider diagnostic: %v", feature, result.Errors)
				}
			}
			partialRejected := strings.Contains(fmt.Sprint(result.Errors), "@@unique where")
			if partialRejected != (provider == "mysql") {
				t.Errorf("unexpected partial index support: %v", result.Errors)
			}
		})
	}
}

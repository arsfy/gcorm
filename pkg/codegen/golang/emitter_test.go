package golang

import (
	"bytes"
	"go/format"
	"os"
	"testing"

	"github.com/arsfy/gcorm/pkg/schema/compiler"
	"github.com/arsfy/gcorm/pkg/schema/ir"
	"github.com/arsfy/gcorm/pkg/schema/parser"
)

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

	schemas := []struct {
		name   string
		schema *ir.Schema
	}{
		{"full_schema", compiled.Schema},
		{"golden", goldenSchema()},
		{"feature_postgres", featureSchema("postgresql")},
		{"feature_mysql", featureSchema("mysql")},
		{"feature_sqlite", featureSchema("sqlite")},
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
					// Find first differing line for clear diagnostics.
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

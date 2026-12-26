package compiler

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/arsfy/gcorm/pkg/schema/parser"
)

func BenchmarkCompile(b *testing.B) {
	source, err := os.ReadFile("../../../testdata/full_schema.gcorm")
	if err != nil {
		b.Fatal(err)
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ds, err := parser.ParseMulti(map[string][]byte{"full_schema.gcorm": source})
		if err != nil {
			b.Fatal(err)
		}
		result := Compile(ds)
		if result.HasErrors() {
			b.Fatalf("compile errors: %v", result.Errors)
		}
	}
}

func BenchmarkParseOnly(b *testing.B) {
	source, err := os.ReadFile("../../../testdata/full_schema.gcorm")
	if err != nil {
		b.Fatal(err)
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, err := parser.ParseMulti(map[string][]byte{"full_schema.gcorm": source})
		if err != nil {
			b.Fatal(err)
		}
	}
}

// A wide model exercises repeated field lookups across constraints, including
// generated physical names and conditional indexes with mapped columns.
func BenchmarkCompileIndexedModel(b *testing.B) {
	var source strings.Builder
	source.WriteString("model Entry {\n id Int @id\n")
	for i := range 100 {
		fmt.Fprintf(&source, " field%d Int @map(\"f_%d\")\n", i, i)
	}
	for i := range 20 {
		fmt.Fprintf(&source, " @@unique([field%d, field%d])\n", i, i+20)
		fmt.Fprintf(&source, " @@unique([field%d], name:\"active_%d\", where:\"f_%d > 0\")\n", i+40, i, i+40)
	}
	source.WriteString("}\n")
	files := map[string][]byte{"wide.gcorm": []byte(source.String())}
	b.ReportAllocs()
	for b.Loop() {
		ds, err := parser.ParseMulti(files)
		if err != nil {
			b.Fatal(err)
		}
		if result := Compile(ds); result.HasErrors() {
			b.Fatal(result.Errors)
		}
	}
}

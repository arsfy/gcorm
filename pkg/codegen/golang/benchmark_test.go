package golang

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/arsfy/gcorm/pkg/schema/compiler"
	"github.com/arsfy/gcorm/pkg/schema/ir"
	"github.com/arsfy/gcorm/pkg/schema/parser"
)

func BenchmarkCodegen(b *testing.B) {
	source, err := os.ReadFile("../../../testdata/full_schema.gcorm")
	if err != nil {
		b.Fatal(err)
	}
	ds, err := parser.ParseMulti(map[string][]byte{"full_schema.gcorm": source})
	if err != nil {
		b.Fatal(err)
	}
	result := compiler.Compile(ds)
	if result.HasErrors() {
		b.Fatalf("compile errors: %v", result.Errors)
	}

	for b.Loop() {
		gen := NewGenerator(result.Schema)
		_, err := gen.Generate()
		if err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkCodeSize(b *testing.B) {
	source, err := os.ReadFile("../../../testdata/full_schema.gcorm")
	if err != nil {
		b.Fatal(err)
	}
	ds, err := parser.ParseMulti(map[string][]byte{"full_schema.gcorm": source})
	if err != nil {
		b.Fatal(err)
	}
	result := compiler.Compile(ds)
	if result.HasErrors() {
		b.Fatalf("compile errors: %v", result.Errors)
	}

	gen := NewGenerator(result.Schema)
	files, err := gen.Generate()
	if err != nil {
		b.Fatal(err)
	}

	var total int
	for _, f := range files {
		total += len(f.Content)
	}

	b.ReportMetric(float64(total), "bytes/op")
	b.ReportMetric(float64(total)/float64(len(source)), "x-bloat")
}

// BenchmarkGeneratedBuild measures a rebuild with cached standard library
// packages. Run separately from runtime benchmarks on a quiet machine.
func BenchmarkGeneratedBuild(b *testing.B) {
	if os.Getenv("GCO_RUN_BUILD_BENCH") != "1" {
		b.Skip("set GCO_RUN_BUILD_BENCH=1 for full generated builds")
	}
	for _, tc := range []struct {
		name     string
		models   int
		features *ir.GeneratorFeatures
	}{
		{"single", 1, nil},
		{"full", 100, nil},
		{"core", 100, &ir.GeneratorFeatures{}},
	} {
		b.Run(tc.name, func(b *testing.B) {
			files := sizeFixture(b, tc.models, 12, tc.features)
			dir := b.TempDir()
			write := func(rel string, data []byte) {
				b.Helper()
				path := filepath.Join(dir, rel)
				if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
					b.Fatal(err)
				}
				if err := os.WriteFile(path, data, 0644); err != nil {
					b.Fatal(err)
				}
			}
			var total int
			for _, file := range files {
				write(filepath.Join("gen", file.Path), file.Content)
				total += len(file.Content)
			}
			write("go.mod", []byte("module example.com/gentest\n\ngo 1.26.0\n"))
			// Only link the program. No driver or database is required.
			write("main.go", []byte(`package main
import (
 "context"
 "fmt"
 "example.com/gentest/gen/client"
 "example.com/gentest/gen/query"
)
func main(){
 c:=client.New(nil)
 fmt.Println(c.Item000.Query().Where(query.Item000.Id.Equals(17)).First(context.Background()))
}
`))
			out := filepath.Join(dir, "probe")
			i := 0
			for b.Loop() {
				// A unique, unmatched trimpath rule invalidates just the
				// fixture packages. Leave optimizations and inlining enabled.
				flags := fmt.Sprintf("-gcflags=example.com/gentest/...=-trimpath=/__gcorm_%s_%d", filepath.Base(filepath.Dir(dir)), i)
				i++
				cmd := exec.Command("go", "build", "-ldflags=-s -w", flags, "-o", out, ".")
				cmd.Dir = dir
				cmd.Env = append(os.Environ(), "GOWORK=off", "GOPROXY=off")
				if msg, err := cmd.CombinedOutput(); err != nil {
					b.Fatalf("build: %v\n%s", err, msg)
				}
			}
			st, err := os.Stat(out)
			if err != nil {
				b.Fatal(err)
			}
			b.ReportMetric(float64(st.Size()), "binary-B")
			b.ReportMetric(float64(total), "source-B")
		})
	}
}

package golang

import (
	"bytes"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/arsfy/gcorm/pkg/schema/compiler"
	"github.com/arsfy/gcorm/pkg/schema/ir"
	"github.com/arsfy/gcorm/pkg/schema/parser"
)

// TestCodegenBloatThreshold verifies that generated code line count stays
// within a regression threshold.
//
// Keep this historical ratio for the same fixture. Absolute size and
// incremental budgets below also cover small schemas and wide models.
func TestCodegenBloatThreshold(t *testing.T) {
	const (
		maxBytes        = 234000
		regressionLimit = 115.0 // includes streaming counts and execution-only upserts
	)

	schemaSource, err := os.ReadFile("../../../testdata/full_schema.gcorm")
	if err != nil {
		t.Fatal(err)
	}

	ds, err := parser.ParseMulti(map[string][]byte{"full_schema.gcorm": schemaSource})
	if err != nil {
		t.Fatal(err)
	}

	result := compiler.Compile(ds)
	if result.HasErrors() {
		t.Fatalf("compile errors: %v", result.Errors)
	}

	gen := NewGenerator(result.Schema)
	files, err := gen.Generate()
	if err != nil {
		t.Fatal(err)
	}

	schemaLines := countLines(schemaSource)

	var totalGenLines int
	var totalGenBytes int
	for _, f := range files {
		totalGenLines += countLines(f.Content)
		totalGenBytes += len(f.Content)
	}

	lineRatio := float64(totalGenLines) / float64(schemaLines)
	byteRatio := float64(totalGenBytes) / float64(len(schemaSource))

	t.Logf("Schema: %d lines (%d bytes)", schemaLines, len(schemaSource))
	t.Logf("Generated: %d lines (%d bytes) across %d files", totalGenLines, totalGenBytes, len(files))
	t.Logf("Line ratio: %.1fx (regression limit: %.0fx)", lineRatio, regressionLimit)
	t.Logf("Byte ratio: %.1fx", byteRatio)

	if lineRatio > regressionLimit {
		t.Errorf("Bloat regression: generated code is %.1fx schema lines (limit %.0fx)", lineRatio, regressionLimit)
	}
	if totalGenBytes > maxBytes {
		t.Errorf("full schema: %d bytes exceeds budget of %d", totalGenBytes, maxBytes)
	}
}

func countLines(data []byte) int {
	if len(data) == 0 {
		return 0
	}
	n := bytes.Count(data, []byte{'\n'})
	if data[len(data)-1] != '\n' {
		n++
	}
	return n
}

// Use fixed-width names and a repeating scalar mix so every added model
// contributes the same number of bytes, independent of the checkout path.
func sizeFixture(t testing.TB, models, width int, features *ir.GeneratorFeatures) []*GeneratedFile {
	t.Helper()
	var src strings.Builder
	src.WriteString("datasource db { provider = \"postgresql\" url = \"unused\" }\n")
	types := []string{"Int", "String", "String?", "DateTime", "Int", "String"}
	for i := range models {
		fmt.Fprintf(&src, "model Item%03d {\n id Int @id\n", i)
		for j := 1; j < width; j++ {
			fmt.Fprintf(&src, " value%03d %s\n", j, types[j%len(types)])
		}
		src.WriteString("}\n")
	}
	r := compiler.CompileFile("size.gcorm", []byte(src.String()))
	if r.HasErrors() {
		t.Fatal(r.Errors)
	}
	r.Schema.Generators = []*ir.Generator{{Features: features}}
	files, err := NewGenerator(r.Schema, WithModulePath("example.com/gentest/gen")).Generate()
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func TestCodegenSizeBudgets(t *testing.T) {
	measure := func(n, width int, features *ir.GeneratorFeatures) int {
		t.Helper()
		files := sizeFixture(t, n, width, features)
		total, lines := 0, 0
		for _, file := range files {
			total += len(file.Content)
			lines += countLines(file.Content)
		}
		t.Logf("models=%d width=%d selected=%t bytes=%d lines=%d", n, width, features != nil, total, lines)
		return total
	}
	one := measure(1, 12, nil)
	ten := measure(10, 12, nil)
	hundred := measure(100, 12, nil)
	narrow := measure(1, 64, nil)
	wide := measure(1, 65, nil)
	perModel := (hundred - one + 98) / 99
	// Include helper code emitted only on the first model in the intercept.
	check := func(label string, got, limit int) {
		t.Helper()
		if got > limit {
			t.Errorf("%s: %d bytes exceeds budget of %d", label, got, limit)
		}
	}
	// Batch write guards are shared across models. Keep the one-model budget unchanged.
	check("fixed", one-perModel, 53500)
	check("per model", perModel, 59500)
	check("10 models", ten, 660000)
	check("100 models", hundred, 6150000)
	check("per field", (narrow-one+51)/52, 2200)
	check("wide bulk fallback", wide-narrow, 4300)
	check("128 fields", measure(1, 128, nil), 365000)
	check("without aggregate/groupBy", measure(10, 12, &ir.GeneratorFeatures{Bulk: true, Relations: true, Upsert: true, Raw: true, Locking: true}), ten-30000)
	check("core", measure(10, 12, &ir.GeneratorFeatures{}), ten*3/4)
}

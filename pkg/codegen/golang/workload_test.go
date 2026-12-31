package golang

import (
	"os"
	"testing"

	"github.com/arsfy/gcorm/pkg/schema/compiler"
)

func TestGeneratedClientWorkload(t *testing.T) {
	read := func(file string) []byte {
		t.Helper()
		src, err := os.ReadFile("testdata/" + file)
		if err != nil {
			t.Fatal(err)
		}
		return src
	}
	result := compiler.CompileFile("workload.gcorm", read("workload.gcorm"))
	if result.HasErrors() {
		t.Fatal(result.Errors)
	}
	testGeneratedClientFiles(t, result.Schema, map[string]string{
		"workload_test.go":        string(read("workload_test.go")),
		"workload_sqlite_test.go": string(read("workload_sqlite_test.go")),
		"optimized_test.go":       string(read("optimized_test.go")),
	})
}

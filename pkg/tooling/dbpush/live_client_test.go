package dbpush

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/arsfy/gcorm/pkg/codegen/golang"
	"github.com/arsfy/gcorm/pkg/tooling/internal/schemautil"
)

// Generate from the same source that Push applied. Each child process gets
// only its own schema, database or file as the workload target.
func TestLiveGeneratedClient(t *testing.T) {
	mode := os.Getenv("GCO_RUN_LIVE")
	if mode != "1" && mode != "load" && mode != "builder" {
		t.Skip("set GCO_RUN_LIVE=1 to run the live client workload")
	}
	for _, provider := range []string{"postgresql", "mysql", "sqlite"} {
		t.Run(provider, func(t *testing.T) {
			db, dsn := openReliabilityDB(t, provider)
			src := ledgerSchema(provider, 1, "@@unique([tenant, code])")
			pushTriggerSchema(t, db, dsn, src, false)
			project, err := schemautil.LoadFS(triggerFS(src), "")
			if err != nil {
				t.Fatal(err)
			}
			files, err := golang.NewGenerator(project.Schema, golang.WithModulePath("github.com/arsfy/gcorm/gen")).Generate()
			if err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			for _, path := range []string{"../../../go.mod", "../../../go.sum", "testdata/ledger_test.go", "testdata/builder_test.go"} {
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, filepath.Base(path)), data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			for _, f := range files {
				path := filepath.Join(dir, "gen", f.Path)
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, f.Content, 0600); err != nil {
					t.Fatal(err)
				}
			}
			args := []string{"test", "-count=1", "-v"}
			if mode == "load" {
				args = append(args, "-run", "^TestMixedLoad$")
			} else if mode == "builder" {
				args = append(args, "-run", "^TestBuilder")
			}
			cmd := exec.CommandContext(t.Context(), "go", append(args, ".")...)
			cmd.Dir = dir
			cmd.Env = append(cmd.Environ(), "GOWORK=off", "GOPROXY=off", "LEDGER_DRIVER="+driverName(provider), "LEDGER_DSN="+dsn)
			out, err := cmd.CombinedOutput()
			t.Logf("%s", out)
			if err != nil {
				t.Errorf("generated client: %v", err)
			}
			requireTriggerNoop(t, db, dsn, src)
		})
	}
}

package dbpush

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Exercise process boundaries as well as the independent pools used by Push.
// The connection string is passed only through the environment.
func TestPostgresPushSeedCLIProcesses(t *testing.T) {
	p := openPostgresPushDB(t)
	root := t.TempDir()
	bin := filepath.Join(root, "gco")
	build := exec.CommandContext(t.Context(), "go", "build", "-o", bin, "../../../cmd/gco")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build gco: %v\n%s", err, out)
	}
	files := runStateSeedFiles(p)
	files["schema.gcorm"].Data = []byte(strings.Replace(p.content(seedSchema), `"unused"`, `env("GCORM_SEED_DSN")`, 1))
	for path, f := range files {
		if err := os.WriteFile(filepath.Join(root, path), f.Data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	cli := func(preview bool) *exec.Cmd {
		args := []string{"db", "push", "--schema", root}
		if preview {
			args = append(args, "--dry-run")
		}
		cmd := exec.CommandContext(t.Context(), bin, args...)
		cmd.Dir = root
		cmd.Env = append(cmd.Environ(), "GCORM_SEED_DSN="+p.dsn)
		return cmd
	}
	verifyOutput := func(out string, err error) {
		t.Helper()
		if strings.Contains(out, p.dsn) || strings.Contains(out, "a;b") || strings.Contains(out, "UPDATE run_state") {
			t.Fatal("CLI exposed seed or connection data")
		}
		if err != nil {
			t.Fatalf("db push: %v\n%s", err, out)
		}
	}
	preview, err := cli(true).CombinedOutput()
	verifyOutput(string(preview), err)
	if strings.Count(string(preview), "Planned seed ") != 2 {
		t.Fatalf("preview: %s", preview)
	}
	p.check("true", "SELECT to_regclass('run_state') IS NULL AND to_regclass('__gco_seeds') IS NULL")
	var out [2]bytes.Buffer
	writers := []*exec.Cmd{cli(false), cli(false)}
	for i, cmd := range writers {
		cmd.Stdout, cmd.Stderr = &out[i], &out[i]
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
	}
	var logs strings.Builder
	for i, cmd := range writers {
		err := cmd.Wait()
		verifyOutput(out[i].String(), err)
		logs.Write(out[i].Bytes())
	}
	if strings.Count(logs.String(), "Applied seed Count (Once,") != 1 ||
		strings.Count(logs.String(), "Applied seed EnsureRunState (Idempotent,") != 2 ||
		strings.Count(logs.String(), "no structural changes") != 1 {
		t.Fatalf("inconsistent reports: %s", logs.String())
	}
	p.check("1:1", "SELECT count(*)||':'||sum(updates) FROM run_state")
	p.check("1", "SELECT count(*) FROM __gco_seeds")
	p.exec("UPDATE run_state SET revision=99")
	again, err := cli(false).CombinedOutput()
	verifyOutput(string(again), err)
	p.check("99:1", "SELECT revision||':'||updates FROM run_state")
	p.exec("DELETE FROM run_state")
	again, err = cli(false).CombinedOutput()
	verifyOutput(string(again), err)
	p.check("0:0", "SELECT revision||':'||updates FROM run_state")
}

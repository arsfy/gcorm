// Package gcofmt implements the `gco fmt` command for formatting schema files.
package gcofmt

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/arsfy/gcorm/internal/config"
	"github.com/arsfy/gcorm/pkg/schema/formatter"
	"github.com/arsfy/gcorm/pkg/schema/parser"
)

// Run executes the fmt command.
func Run(args []string) error {
	check := false
	var targets, roots []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--check":
			check = true
		case arg == "--schema" || strings.HasPrefix(arg, "--schema="):
			_, value, attached := strings.Cut(arg, "=")
			if !attached && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				i++
				value = args[i]
			}
			if strings.TrimSpace(value) == "" {
				return fmt.Errorf("--schema requires a path")
			}
			roots = append(roots, value)
		case strings.HasPrefix(arg, "--"):
			return fmt.Errorf("unknown fmt flag %q", arg)
		default:
			targets = append(targets, arg)
		}
	}
	if len(targets)+len(roots) == 0 {
		targets = []string{"."}
	}

	// Explicit schema roots follow the same discovery rules as validate
	// and generate. A positional directory keeps its original shallow scope.
	files, err := config.DiscoverSchemaFiles(roots)
	if err != nil {
		return err
	}
	for _, t := range targets {
		info, err := os.Stat(t)
		if err != nil {
			return fmt.Errorf("stat %s: %w", t, err)
		}
		if info.IsDir() {
			entries, err := os.ReadDir(t)
			if err != nil {
				return err
			}
			for _, e := range entries {
				if !e.IsDir() && filepath.Ext(e.Name()) == ".gcorm" {
					files = append(files, filepath.Join(t, e.Name()))
				}
			}
		} else {
			if filepath.Ext(t) != ".gcorm" {
				return fmt.Errorf("fmt requires a .gcorm file or schema directory")
			}
			files = append(files, t)
		}
	}

	if len(files) == 0 {
		return fmt.Errorf("no .gcorm files found")
	}

	unformatted := 0
	for _, f := range files {
		info, err := os.Lstat(f)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("fmt requires a regular schema file: %s", f)
		}
		data, err := os.ReadFile(f)
		if err != nil {
			return fmt.Errorf("read %s: %w", f, err)
		}

		doc, err := parser.Parse(f, data)
		if err != nil {
			return fmt.Errorf("parse %s: %w", f, err)
		}

		formatted := formatter.Format(doc)

		if check {
			if string(data) != formatted {
				fmt.Fprintf(os.Stderr, "%s: not formatted\n", f)
				unformatted++
			}
		} else {
			if string(data) == formatted {
				fmt.Printf("Unchanged %s\n", f)
				continue
			}
			if err := os.WriteFile(f, []byte(formatted), 0o644); err != nil {
				return fmt.Errorf("write %s: %w", f, err)
			}
			fmt.Printf("Formatted %s\n", f)
		}
	}

	if check && unformatted > 0 {
		return fmt.Errorf("%d file(s) need formatting", unformatted)
	}

	return nil
}

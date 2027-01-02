package introspect

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/arsfy/gcorm/pkg/schema/compiler"
	"github.com/arsfy/gcorm/pkg/schema/parser"
)

// Keep directory semantics for existing directories and trailing separators.
func schemaOutput(output string) (dir, filename string) {
	if strings.EqualFold(filepath.Ext(output), ".gcorm") {
		if info, err := os.Stat(output); err != nil || !info.IsDir() {
			return filepath.Dir(output), filepath.Base(output)
		}
	}
	return output, "schema.gcorm"
}

// Verify the exact output in memory before writing it. Only references in
// the new project may copy bytes from the original, trusted source set.
func writeProject(dir, filename, content string, sources map[string][]byte) error {
	ds, err := parser.ParseMulti(map[string][]byte{filename: []byte(content)})
	if err != nil {
		return fmt.Errorf("parse generated project: %w", err)
	}
	var used []string
	compiled := compiler.CompileWithSQL(ds, func(name string) ([]byte, error) {
		data, ok := sources[name]
		if !ok {
			return nil, fs.ErrNotExist
		}
		if strings.EqualFold(name, filename) {
			return nil, fmt.Errorf("SQL source conflicts with schema filename")
		}
		used = append(used, name)
		return data, nil
	})
	if compiled.HasErrors() {
		return fmt.Errorf("generated schema is invalid: %w", compiled.Errors[0])
	}
	if len(used) > 0 {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return err
		}
		root, err := os.OpenRoot(dir)
		if err != nil {
			return err
		}
		defer root.Close()
		for _, name := range used {
			if err := copySQL(root, name, sources[name]); err != nil {
				return fmt.Errorf("export SQL source %q: %w", name, err)
			}
		}
	}
	return WriteSchemaFile(dir, filename, content)
}

// Do not replace edited SQL in a previous export or write through links.
func copySQL(root *os.Root, name string, data []byte) error {
	current := ""
	for _, elem := range strings.Split(name, "/") {
		current = path.Join(current, elem)
		local := filepath.FromSlash(current)
		info, err := root.Lstat(local)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if current != name {
			if info == nil {
				if err := root.Mkdir(local, 0755); err != nil {
					return err
				}
			} else if !info.IsDir() {
				return fmt.Errorf("expected a directory at %q", current)
			}
			continue
		}
		if info != nil {
			if !info.Mode().IsRegular() {
				return fmt.Errorf("expected a regular file")
			}
			old, err := root.ReadFile(local)
			if err != nil {
				return err
			}
			if !bytes.Equal(old, data) {
				return fmt.Errorf("refusing to overwrite different SQL")
			}
			return nil
		}
		file, err := root.OpenFile(local, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		_, writeErr := file.Write(data)
		return errors.Join(writeErr, file.Close())
	}
	return fs.ErrInvalid
}

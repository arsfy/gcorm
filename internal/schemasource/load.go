// Package schemasource compiles disk and embedded projects using the same
// logical filenames and explicit SQL source resolution.
package schemasource

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/arsfy/gcorm/pkg/schema/compiler"
	"github.com/arsfy/gcorm/pkg/schema/ir"
	"github.com/arsfy/gcorm/pkg/schema/parser"
)

// Project retains the exact hash inputs, including the historical filenames
// for projects that have no external SQL.
type Project struct {
	Schema     *ir.Schema
	Inputs     map[string][]byte
	SQLSources map[string][]byte
}

type sourceRoot struct {
	prefix string
	files  fs.FS
	base   string
	mount  string
}

func Disk(roots, files []string) (*Project, error) {
	var dirs []sourceRoot
	for i, name := range roots {
		dir, err := filepath.Abs(name)
		if err != nil {
			return nil, err
		}
		if info, err := os.Lstat(dir); err == nil && info.Mode()&fs.ModeSymlink != 0 {
			dir, err = filepath.EvalSymlinks(dir)
			if err != nil {
				return nil, err
			}
		}
		info, err := os.Stat(dir)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			dir = filepath.Dir(dir)
		}
		root, err := os.OpenRoot(dir)
		if err != nil {
			return nil, err
		}
		defer root.Close()
		prefix := ""
		if len(roots) > 1 {
			prefix = fmt.Sprintf("root%d/", i)
		}
		dirs = append(dirs, sourceRoot{base: filepath.ToSlash(dir), files: root.FS(), prefix: prefix})
	}
	return load(dirs, files)
}

func FS(fsys fs.FS, root string, files []string) (*Project, error) {
	root = path.Clean(strings.TrimSpace(filepath.ToSlash(root)))
	if len(files) == 1 && files[0] == root {
		root = path.Dir(root)
	}
	return load([]sourceRoot{{files: fsys, base: root, mount: root}}, files)
}

func load(roots []sourceRoot, files []string) (*Project, error) {
	legacy := make(map[string][]byte, len(files))
	inputs := make(map[string][]byte, len(files))
	for _, file := range files {
		for _, root := range roots {
			name := file
			if root.base != "." {
				var ok bool
				name, ok = strings.CutPrefix(file, strings.TrimSuffix(root.base, "/")+"/")
				if !ok {
					continue
				}
			}
			if !fs.ValidPath(name) {
				return nil, fmt.Errorf("invalid schema path %q", file)
			}
			data, err := fs.ReadFile(root.files, root.physical(name))
			if err != nil {
				return nil, fmt.Errorf("read %s: %w", file, err)
			}
			inputs[root.prefix+name] = data
			legacy[file] = data
			break
		}
		if _, ok := legacy[file]; !ok {
			return nil, fmt.Errorf("schema file outside configured roots: %s", file)
		}
	}
	ds, err := parser.ParseMulti(inputs)
	if err != nil {
		return nil, fmt.Errorf("parse error: %w", err)
	}
	var sqlSources map[string][]byte
	result := compiler.CompileWithSQL(ds, func(name string) ([]byte, error) {
		for _, r := range roots {
			rel, ok := strings.CutPrefix(name, r.prefix)
			if !ok {
				continue
			}
			data, err := readSQL(r.files, r.physical(rel))
			if err != nil {
				return nil, err
			}
			if sqlSources == nil {
				sqlSources = make(map[string][]byte)
			}
			sqlSources[name] = data
			inputs[name] = data
			return data, nil
		}
		return nil, fs.ErrNotExist
	})
	if result.HasErrors() {
		return nil, fmt.Errorf("schema compilation failed with %d error(s): %w", len(result.Errors), errors.Join(result.Errors...))
	}
	if len(sqlSources) == 0 {
		inputs = legacy
	}
	return &Project{Schema: result.Schema, Inputs: inputs, SQLSources: sqlSources}, nil
}

func (r sourceRoot) physical(name string) string {
	return path.Join(r.mount, name)
}

// Disk roots additionally use os.Root to prevent races with link replacement.
// For caller-supplied FS implementations, reject exposed symlinks at every level.
func readSQL(fsys fs.FS, name string) ([]byte, error) {
	if !fs.ValidPath(name) {
		return nil, fs.ErrInvalid
	}
	current := ""
	for _, elem := range strings.Split(name, "/") {
		current = path.Join(current, elem)
		info, err := fs.Lstat(fsys, current)
		if err != nil {
			return nil, err
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			return nil, fmt.Errorf("symbolic link in SQL path %q", current)
		}
		if current == name && !info.Mode().IsRegular() {
			return nil, fmt.Errorf("expected regular SQL file %q", name)
		}
	}
	return fs.ReadFile(fsys, name)
}

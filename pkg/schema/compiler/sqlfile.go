package compiler

import (
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/arsfy/gcorm/pkg/schema/ast"
)

// SQLResolver reads an explicitly referenced source by root-relative slash
// path. Callers supply a confined file system and logical AST filenames.
type SQLResolver func(name string) ([]byte, error)

type sqlLoader struct {
	read    SQLResolver
	sources map[string]string
}

func (l *sqlLoader) literal(call ast.FunctionCall) (ast.StringLiteral, error) {
	pos := call.Span.Start
	prefix := fmt.Sprintf("%s:%d:%d: sqlFile", pos.File, pos.Line, pos.Column)
	var arg ast.StringLiteral
	if len(call.Args) == 1 {
		arg, _ = call.Args[0].(ast.StringLiteral)
	}
	ref := arg.Value
	if !fs.ValidPath(ref) || ref == "." || strings.ContainsAny(ref, "\\:") || strings.TrimSpace(ref) == "" || strings.ContainsFunc(ref, unicode.IsControl) {
		return ast.StringLiteral{}, fmt.Errorf("%s(%q) requires a literal relative path without '.' or '..' components", prefix, ref)
	}
	if l.read == nil {
		return ast.StringLiteral{}, fmt.Errorf("%s(%q) requires a SQL resolver", prefix, ref)
	}
	if !fs.ValidPath(pos.File) {
		return ast.StringLiteral{}, fmt.Errorf("%s(%q): declaring filename must be root-relative", prefix, ref)
	}
	name := path.Join(path.Dir(pos.File), ref)
	s, ok := l.sources[name]
	if !ok {
		data, err := l.read(name)
		if err != nil {
			return ast.StringLiteral{}, fmt.Errorf("%s(%q): %w", prefix, name, err)
		}
		s = string(data)
		if strings.TrimSpace(s) == "" || !utf8.ValidString(s) || strings.IndexByte(s, 0) >= 0 {
			return ast.StringLiteral{}, fmt.Errorf("%s(%q) must be non-empty UTF-8 SQL without NUL", prefix, name)
		}
		if l.sources == nil {
			l.sources = map[string]string{}
		}
		l.sources[name] = s
	}
	return ast.StringLiteral{Value: s, Source: name, Span: call.Span}, nil
}

func (l *sqlLoader) blocks(decls []ast.SQLDecl, key string) ([]ast.SQLDecl, error) {
	var out []ast.SQLDecl
	for i, d := range decls {
		for j, e := range d.Entries {
			call, ok := e.Value.(ast.FunctionCall)
			if e.Key != key || !ok || call.Name != "sqlFile" {
				continue
			}
			val, err := l.literal(call)
			if err != nil {
				return nil, err
			}
			if out == nil {
				out = slices.Clone(decls)
			}
			out[i].Entries = slices.Clone(out[i].Entries)
			out[i].Entries[j].Value = val
		}
	}
	return out, nil
}

// CompileWithSQL compiles with an explicit SQL source resolver. It leaves the
// caller's AST intact so subsequent formatting retains sqlFile references.
func CompileWithSQL(ds *ast.DocumentSet, read SQLResolver) *CompileResult {
	if ds == nil {
		return compile(ds)
	}
	loader := sqlLoader{read: read}
	var copySet *ast.DocumentSet
	for i, doc := range ds.Documents {
		if doc == nil {
			continue
		}
		var updated *ast.Document
		edit := func() *ast.Document {
			if updated == nil {
				if copySet == nil {
					v := *ds
					v.Documents = slices.Clone(ds.Documents)
					copySet = &v
				}
				v := *doc
				updated = &v
				copySet.Documents[i] = updated
			}
			return updated
		}
		if funcs, err := loader.blocks(doc.Functions, "body"); err != nil {
			return &CompileResult{Errors: []error{err}}
		} else if funcs != nil {
			edit().Functions = funcs
		}
		if seeds, err := loader.blocks(doc.Seeds, "source"); err != nil {
			return &CompileResult{Errors: []error{err}}
		} else if seeds != nil {
			edit().Seeds = seeds
		}
		clonedModels := false
		for j, m := range doc.Models {
			clonedAttrs := false
			for k, a := range m.Attributes {
				if a.Name != "trigger" {
					continue
				}
				for n, arg := range a.Args {
					call, ok := arg.Value.(ast.FunctionCall)
					if arg.Name != "body" || !ok || call.Name != "sqlFile" {
						continue
					}
					val, err := loader.literal(call)
					if err != nil {
						return &CompileResult{Errors: []error{err}}
					}
					d := edit()
					if !clonedModels {
						d.Models = slices.Clone(d.Models)
						clonedModels = true
					}
					model := &d.Models[j]
					if !clonedAttrs {
						model.Attributes = slices.Clone(model.Attributes)
						clonedAttrs = true
					}
					attr := &model.Attributes[k]
					attr.Args = slices.Clone(attr.Args)
					attr.Args[n].Value = val
				}
			}
		}
	}
	if copySet != nil {
		ds = copySet
	}
	return compile(ds)
}

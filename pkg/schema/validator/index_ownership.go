package validator

import (
	"fmt"
	"strings"

	"github.com/arsfy/gcorm/pkg/schema/ast"
)

func (v *validator) validateIndexOwnership(m ast.ModelDecl) {
	protected := map[string]bool{}
	table := m.Name
	for _, a := range m.Attributes {
		if a.Name == "map" && len(a.Args) == 1 {
			if lit, ok := a.Args[0].Value.(ast.StringLiteral); ok {
				table = lit.Value
			}
		}
		if a.Name != "unmanagedIndex" {
			continue
		}
		if v.provider != "" && v.provider != "postgresql" {
			v.addError(a.Span.Start, "@@unmanagedIndex is only supported by postgresql")
		}
		var name string
		if len(a.Args) == 1 && a.Args[0].Name == "" {
			if lit, ok := a.Args[0].Value.(ast.StringLiteral); ok {
				name = lit.Value
			}
		}
		if !validDatabaseName(name, "postgresql") {
			v.addError(a.Span.Start, "@@unmanagedIndex requires one non-empty index name of at most 63 bytes")
			continue
		}
		if protected[name] {
			v.addError(a.Span.Start, fmt.Sprintf("duplicate @@unmanagedIndex %q", name))
		}
		protected[name] = true
	}
	if len(protected) == 0 {
		return
	}
	check := func(pos ast.Position, name string) {
		if protected[name] {
			v.addError(pos, fmt.Sprintf("@@unmanagedIndex %q conflicts with a managed index or key", name))
		}
	}
	fields := map[string]string{}
	for _, f := range m.Fields {
		col := f.Name
		for _, a := range f.Attributes {
			if a.Name == "map" && len(a.Args) == 1 {
				if lit, ok := a.Args[0].Value.(ast.StringLiteral); ok {
					col = lit.Value
				}
			}
		}
		fields[f.Name] = col
		if fieldHasAttr(f, "id") {
			check(f.Span.Start, table+"_pkey")
		}
		if fieldHasAttr(f, "unique") {
			check(f.Span.Start, "uq_"+table+"_"+col)
		}
	}
	for _, a := range m.Attributes {
		if a.Name != "index" && a.Name != "unique" && a.Name != "id" {
			continue
		}
		if a.Name == "id" {
			check(a.Span.Start, table+"_pkey")
		}
		var name string
		for _, arg := range a.Args {
			if arg.Name == "name" {
				if lit, ok := arg.Value.(ast.StringLiteral); ok {
					name = lit.Value
				}
			}
		}
		if name == "" {
			prefix := "idx_"
			if a.Name == "unique" {
				prefix = "uq_"
			}
			arg, _ := indexFieldsArg(a)
			arr, _ := arg.Value.(ast.ArrayLiteral)
			var cols []string
			for _, elem := range arr.Elements {
				if id, ok := elem.(ast.Identifier); ok {
					cols = append(cols, fields[id.Name])
				}
			}
			name = prefix + table + "_" + strings.Join(cols, "_")
		}
		check(a.Span.Start, name)
	}
}

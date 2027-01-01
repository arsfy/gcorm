package validator

import (
	"fmt"
	"strings"

	"github.com/arsfy/gcorm/internal/sqlname"
	"github.com/arsfy/gcorm/pkg/schema/ast"
)

type indexKey struct {
	scope, name string
}

type indexOwner struct {
	model    string
	external bool
}

// validateIndexOwnership uses physical identifiers because migrations compare
// indexes by name. Distinct predicates on the same columns must stay distinct.
func (v *validator) validateIndexOwnership(m ast.ModelDecl) map[string]bool {
	keys := make(map[string]bool)
	fields := v.modelFields[m.Name]
	table := mappedName(m.Attributes, "map", m.Name)
	scope := mappedName(m.Attributes, "schema", v.datasourceSchema)
	if scope == "" && len(v.datasourceSchemas) == 1 {
		scope = v.datasourceSchemas[0]
	}
	switch v.provider {
	case "mysql":
		scope = table
	case "sqlite":
		scope = ""
	}
	pg := v.provider == "" || v.provider == "postgresql"
	if pg && scope == "" {
		scope = "public"
	}
	register := func(pos ast.Position, name string, external bool) {
		if (pg || v.provider == "sqlite") && sqlname.IsInternalTable(v.provider, name) {
			v.addError(pos, fmt.Sprintf("index on %s conflicts with reserved GCORM internal table %q", m.Name, name))
			return
		}
		key := indexKey{scope, name}
		if !pg {
			key.name = strings.ToLower(name)
		}
		if previous, ok := v.indexNames[key]; ok {
			switch {
			case previous.external && external:
				v.addError(pos, fmt.Sprintf("duplicate @@unmanagedIndex %q (already declared on %s)", name, previous.model))
			case previous.external || external:
				v.addError(pos, fmt.Sprintf("@@unmanagedIndex %q conflicts with a managed index or key (%s, %s)", name, previous.model, m.Name))
			default:
				v.addError(pos, fmt.Sprintf("duplicate index name %q on %s and %s", name, previous.model, m.Name))
			}
			return
		}
		v.indexNames[key] = indexOwner{m.Name, external}
	}
	for _, f := range m.Fields {
		if pg && fieldHasAttr(f, "id") {
			keys[sqlname.PrimaryKey(table)] = true
			register(f.Span.Start, sqlname.PrimaryKey(table), false)
		}
		if v.provider != "sqlite" && fieldHasAttr(f, "unique") && !hasModelUnique(m, f.Name) {
			col := mappedName(f.Attributes, "map", sqlname.SnakeCase(f.Name))
			name := sqlname.Index(v.provider, table, []string{col}, true)
			keys[name] = true
			register(f.Span.Start, name, false)
		}
	}
	for _, a := range m.Attributes {
		switch a.Name {
		case "unmanagedIndex":
			if !pg {
				v.addError(a.Span.Start, "@@unmanagedIndex is only supported by postgresql")
				continue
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
			register(a.Span.Start, name, true)
		case "id":
			if pg {
				keys[sqlname.PrimaryKey(table)] = true
				register(a.Span.Start, sqlname.PrimaryKey(table), false)
			}
		case "unique", "index":
			// SQLite assigns its own sqlite_autoindex_* names to table constraints.
			if v.provider == "sqlite" && a.Name == "unique" && !hasArgument(a, "where") {
				continue
			}
			var name string
			for _, arg := range a.Args {
				if arg.Name == "name" {
					if lit, ok := arg.Value.(ast.StringLiteral); ok {
						name = lit.Value
						if v.provider == "" && !validDatabaseName(name, "") {
							v.addError(arg.Span.Start, "@@"+a.Name+" name must be a valid, non-empty database identifier")
						}
						if v.provider == "postgresql" && !validDatabaseName(name, v.provider) {
							v.addError(arg.Span.Start, "@@"+a.Name+" name must be a valid PostgreSQL identifier of at most 63 bytes")
							// Also report collisions using the physical truncated name.
							name = sqlname.ClipUTF8(name, sqlname.MaxIdentifierBytes)
						}
					}
				}
			}
			if name == "" {
				arg, _ := indexFieldsArg(a)
				arr, _ := arg.Value.(ast.ArrayLiteral)
				cols := make([]string, 0, len(arr.Elements))
				for _, elem := range arr.Elements {
					if id, ok := elem.(ast.Identifier); ok {
						if f := fields[id.Name]; f != nil {
							cols = append(cols, mappedName(f.Attributes, "map", sqlname.SnakeCase(f.Name)))
						}
					}
				}
				name = sqlname.Index(v.provider, table, cols, a.Name == "unique")
			}
			if a.Name == "unique" && !hasArgument(a, "where") && !attributeHasIndexExpression(a) {
				keys[name] = true
			}
			register(a.Span.Start, name, false)
		}
	}
	return keys
}

// Older introspection output uses both @unique and a named @@unique for
// the same global key. The planner gives the model declaration precedence.
func hasModelUnique(m ast.ModelDecl, field string) bool {
	for _, a := range m.Attributes {
		if a.Name != "unique" || hasArgument(a, "where") || attributeHasIndexExpression(a) {
			continue
		}
		arg, ok := indexFieldsArg(a)
		arr, valid := arg.Value.(ast.ArrayLiteral)
		if !ok || !valid || len(arr.Elements) != 1 {
			continue
		}
		if id, ok := arr.Elements[0].(ast.Identifier); ok && id.Name == field {
			return true
		}
	}
	return false
}

func mappedName(attrs []ast.Attribute, attr, fallback string) string {
	for _, a := range attrs {
		if a.Name == attr && len(a.Args) == 1 {
			if lit, ok := a.Args[0].Value.(ast.StringLiteral); ok && lit.Value != "" {
				return lit.Value
			}
		}
	}
	return fallback
}

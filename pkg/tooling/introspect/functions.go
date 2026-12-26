package introspect

import (
	"fmt"
	"strings"

	"github.com/arsfy/gcorm/pkg/schema/ast"
	"github.com/arsfy/gcorm/pkg/schema/formatter"
	"github.com/arsfy/gcorm/pkg/schema/ir"
)

// GenerateProject renders live managed objects. A prior declaration supplies
// the logical model names referenced by functions across schema boundaries.
func GenerateProject(provider, dbSchema string, schema, prior *ir.Schema) string {
	tables := tablesFromIR(schema)
	if prior != nil {
		for i, t := range tables {
			for _, m := range prior.Models {
				if m.TableName() == t.DBName && m.Schema == t.Schema {
					tables[i].LogicalName = m.Name
					break
				}
			}
		}
	}
	enums := enumsFromIR(schema)
	var b strings.Builder
	b.WriteString(GenerateSchemaForDatasource(provider, dbSchema, tables, enums))
	if schema == nil || len(schema.Functions) == 0 {
		return b.String()
	}
	names := newSchemaNames(tables, enums)
	known := map[string]bool{}
	for _, name := range names.models {
		known[name] = true
	}
	for _, f := range schema.Functions {
		if !f.External && f.Unsupported == "" {
			known[f.Name] = true
		}
	}
	quote := func(s string) string { return formatter.FormatExpression(ast.StringLiteral{Value: s}) }
	for _, f := range schema.Functions {
		if f.External || f.Unsupported != "" {
			fmt.Fprintf(&b, "\n// WARNING: omitted external or unsupported function %q.%q (%s)\n", f.Schema, f.DBName, f.Unsupported)
			continue
		}
		var params, deps []string
		for _, p := range f.Parameters {
			params = append(params, "param("+quote(p.Name)+", "+quote(p.Type)+")")
		}
		for _, name := range f.DependsOn {
			if known[name] {
				deps = append(deps, name)
			} else {
				fmt.Fprintf(&b, "\n// WARNING: cannot reconstruct dependency %q of %s without its schema\n", name, f.Name)
			}
		}
		fmt.Fprintf(&b, "\nfunction %s {\n  schema = %s\n  name = %s\n  parameters = [%s]\n  returns = %s\n  language = %s\n  body = %s\n  dependsOn = [%s]\n}\n",
			f.Name, quote(f.Schema), quote(f.DBName), strings.Join(params, ", "), quote(f.Returns), quote(f.Language), quote(strings.TrimSpace(f.Body)), strings.Join(deps, ", "))
	}
	return b.String()
}

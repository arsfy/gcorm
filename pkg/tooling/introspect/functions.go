package introspect

import (
	"fmt"
	"strings"

	"github.com/arsfy/gcorm/pkg/schema/ast"
	"github.com/arsfy/gcorm/pkg/schema/formatter"
	"github.com/arsfy/gcorm/pkg/schema/ir"
	"github.com/arsfy/gcorm/pkg/tooling/migrate"
)

// GenerateProject renders live managed objects. A prior declaration supplies
// logical names, unchanged SQL source references, and explicit seeds.
// The database alone cannot identify initialization DML or its mode.
func GenerateProject(provider, dbSchema string, schema, prior *ir.Schema) string {
	tables := tablesFromIR(schema)
	original := make(map[string]*ir.Function)
	if prior != nil {
		for _, f := range prior.Functions {
			original[f.Key()] = f
		}
		for i, t := range tables {
			for _, m := range prior.Models {
				if m.TableName() == t.DBName && m.Schema == t.Schema {
					tables[i].LogicalName = m.Name
					tables[i].Triggers = withTriggerSources(t.Triggers, m.Triggers)
					break
				}
			}
		}
	}
	enums := enumsFromIR(schema)
	var b strings.Builder
	b.WriteString(GenerateSchemaForDatasource(provider, dbSchema, tables, enums))
	if schema == nil {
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
		body := quote(strings.TrimSpace(f.Body))
		if prev := original[f.Key()]; prev != nil && prev.Source != "" && migrate.SameFunctionDefinition(prev, f) {
			body = "sqlFile(" + quote(prev.Source) + ")"
		}
		fmt.Fprintf(&b, "\nfunction %s {\n  schema = %s\n  name = %s\n  parameters = [%s]\n  returns = %s\n  language = %s\n  body = %s\n  dependsOn = [%s]\n}\n",
			f.Name, quote(f.Schema), quote(f.DBName), strings.Join(params, ", "), quote(f.Returns), quote(f.Language), body, strings.Join(deps, ", "))
	}
	if prior != nil {
		for _, seed := range prior.Seeds {
			fmt.Fprintf(&b, "\nseed %s {\n  mode = %s\n  source = sqlFile(%s)\n  dependsOn = [%s]\n}\n", seed.Name, seed.Mode, quote(seed.Source), strings.Join(seed.DependsOn, ", "))
		}
	}
	return b.String()
}

func withTriggerSources(live, declared []*ir.Trigger) []*ir.Trigger {
	var out []*ir.Trigger
	for _, tr := range live {
		for _, d := range declared {
			if d.Name == tr.Name && d.Source != "" && tr.Function == "" && strings.TrimSpace(d.Body) == strings.TrimSpace(tr.Body) {
				copy := *tr
				copy.Source = d.Source
				tr = &copy
				break
			}
		}
		out = append(out, tr)
	}
	return out
}

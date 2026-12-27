package validator

import (
	"fmt"
	"strings"

	"github.com/arsfy/gcorm/internal/pgsql"
	"github.com/arsfy/gcorm/pkg/schema/ast"
)

func (v *validator) validateFunctions(ds *ast.DocumentSet) {
	functions := map[string]ast.SQLDecl{}
	identities := map[string]string{}
	var order []string
	for _, doc := range ds.Documents {
		for _, d := range doc.Functions {
			if _, exists := functions[d.Name]; exists || v.typeKinds[d.Name] != "" {
				v.addError(d.Span.Start, "duplicate logical name "+d.Name)
				continue
			}
			functions[d.Name] = d
			order = append(order, d.Name)
			key := v.validateFunction(d)
			if other, exists := identities[key]; exists {
				v.addError(d.Span.Start, fmt.Sprintf("function %q duplicates the PostgreSQL signature of %q", d.Name, other))
			}
			identities[key] = d.Name
		}
	}
	states := map[string]int{}
	var stack []string
	var visit func(string)
	visit = func(name string) {
		d := functions[name]
		switch states[name] {
		case 2:
			return
		case 1:
			v.addError(d.Span.Start, "cyclic function dependency: "+strings.Join(append(stack, name), " -> "))
			return
		}
		states[name] = 1
		stack = append(stack, name)
		v.validateDependencies(d, func(id ast.Identifier) {
			if _, ok := functions[id.Name]; ok {
				visit(id.Name)
			} else if v.typeKinds[id.Name] != "model" {
				v.addError(id.Span.Start, fmt.Sprintf("unknown dependency %q of %s", id.Name, name))
			}
		})
		stack = stack[:len(stack)-1]
		states[name] = 2
	}
	for _, name := range order {
		visit(name)
	}
}

func (v *validator) validateDependencies(d ast.SQLDecl, check func(ast.Identifier)) {
	for _, e := range d.Entries {
		if e.Key != "dependsOn" {
			continue
		}
		deps, ok := e.Value.(ast.ArrayLiteral)
		if !ok {
			v.addError(e.Span.Start, "dependsOn must be an array of logical names")
			continue
		}
		seen := map[string]bool{}
		for _, elem := range deps.Elements {
			id, ok := elem.(ast.Identifier)
			if !ok || seen[id.Name] {
				v.addError(elem.ExprSpan().Start, "dependsOn requires distinct logical names")
				continue
			}
			seen[id.Name] = true
			check(id)
		}
	}
}

func (v *validator) validateFunction(d ast.SQLDecl) string {
	if v.provider != "" && v.provider != "postgresql" {
		v.addError(d.Span.Start, "function is only supported by postgresql")
	}
	keys := map[string]bool{}
	var schema, name, returns, language string
	var types []string
	for _, e := range d.Entries {
		pos := e.Span.Start
		if keys[e.Key] {
			v.addError(pos, "duplicate function option "+e.Key)
			continue
		}
		keys[e.Key] = true
		s, ok := e.Value.(ast.StringLiteral)
		switch e.Key {
		case "schema", "name":
			if !ok || !validDatabaseName(s.Value, "postgresql") || strings.HasPrefix(s.Value, "__gco_") {
				v.addError(pos, "function "+e.Key+" must be a valid non-reserved PostgreSQL name")
			}
			if e.Key == "schema" {
				schema = s.Value
				if len(v.datasourceSchemas) > 0 && !containsString(v.datasourceSchemas, schema) {
					v.addError(pos, fmt.Sprintf("function schema %q is not listed in datasource schemas", schema))
				}
			} else {
				name = s.Value
			}
		case "language":
			language = s.Value
			if !ok || language != "sql" && language != "plpgsql" {
				v.addError(pos, "function language must be sql or plpgsql")
			}
		case "strict":
			if _, ok := e.Value.(ast.BooleanLiteral); !ok {
				v.addError(pos, "function strict must be true or false")
			}
		case "parallel":
			id, ok := e.Value.(ast.Identifier)
			if !ok || id.Name != "Safe" && id.Name != "Restricted" && id.Name != "Unsafe" {
				v.addError(pos, "function parallel must be Safe, Restricted or Unsafe")
			}
		case "volatility":
			id, ok := e.Value.(ast.Identifier)
			if !ok || id.Name != "Immutable" && id.Name != "Stable" && id.Name != "Volatile" {
				v.addError(pos, "function volatility must be Immutable, Stable or Volatile")
			}
		case "parameters":
			params, ok := e.Value.(ast.ArrayLiteral)
			if !ok || len(params.Elements) > 100 {
				v.addError(pos, "parameters must be an array of at most 100 param(name, type) entries")
				continue
			}
			names := map[string]bool{}
			for _, elem := range params.Elements {
				p, ok := elem.(ast.FunctionCall)
				if !ok || p.Name != "param" || len(p.Args) != 2 {
					v.addError(elem.ExprSpan().Start, "expected param(name, type)")
					continue
				}
				n, _ := p.Args[0].(ast.StringLiteral)
				t, _ := p.Args[1].(ast.StringLiteral)
				if !validDatabaseName(n.Value, "postgresql") || names[n.Value] {
					v.addError(p.Span.Start, "invalid or duplicate function parameter name")
				}
				names[n.Value] = true
				typ := pgsql.ScalarType(t.Value)
				if typ == "" {
					v.addError(p.Span.Start, "unsupported function input type "+t.Value)
				}
				types = append(types, typ)
			}
		case "body":
			if !ok || strings.TrimSpace(s.Value) == "" || strings.IndexByte(s.Value, 0) >= 0 {
				v.addError(pos, "function body must be non-empty SQL or sqlFile(...)")
			}
		case "returns":
			returns = pgsql.ReturnType(s.Value)
			if returns == "" {
				v.addError(pos, "unsupported function return type "+s.Value)
			}
		case "dependsOn":
		default:
			v.addError(pos, "unknown function option "+e.Key)
		}
	}
	for _, k := range []string{"schema", "name", "parameters", "returns", "language", "body"} {
		if !keys[k] {
			v.addError(d.Span.Start, "function requires "+k)
		}
	}
	if returns == "trigger" && (len(types) > 0 || language != "plpgsql") {
		v.addError(d.Span.Start, "trigger functions require plpgsql and zero SQL parameters")
	}
	return schema + "\x00" + name + "\x00" + strings.Join(types, ",")
}

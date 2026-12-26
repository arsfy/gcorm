package validator

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/arsfy/gcorm/pkg/schema/ast"
)

func (v *validator) validateTriggers(ds *ast.DocumentSet) {
	provider := datasourceProvider(ds)
	triggerFunctions := map[string]bool{}
	modelNames := make(map[string]bool)
	for _, doc := range ds.Documents {
		for _, d := range doc.Functions {
			for _, e := range d.Entries {
				if e.Key == "returns" {
					if s, ok := e.Value.(ast.StringLiteral); ok && strings.EqualFold(strings.TrimSpace(s.Value), "trigger") {
						triggerFunctions[d.Name] = true
					}
				}
			}
		}
		for _, model := range doc.Models {
			modelNames[model.Name] = true
		}
	}
	databaseNames := make(map[string]bool)
	for _, doc := range ds.Documents {
		for _, model := range doc.Models {
			names := databaseNames
			if provider == "postgresql" {
				names = make(map[string]bool)
			}
			for _, attr := range model.Attributes {
				if attr.Name != "trigger" {
					continue
				}
				name := v.validateTrigger(attr, provider, model, modelNames, triggerFunctions)
				if name == "" {
					continue
				}
				key := name
				if provider == "sqlite" {
					key = strings.Map(func(r rune) rune {
						if r >= 'A' && r <= 'Z' {
							return r + ('a' - 'A')
						}
						return r
					}, key)
				}
				if names[key] {
					v.addError(attr.Span.Start, fmt.Sprintf("duplicate trigger name %q", name))
				}
				names[key] = true
			}
		}
	}
}

func (v *validator) validateTrigger(attr ast.Attribute, provider string, model ast.ModelDecl, modelNames, triggerFunctions map[string]bool) string {
	seen := make(map[string]bool)
	var name string
	events := map[string]bool{}
	var columnsPos ast.Position
	for _, arg := range attr.Args {
		pos := arg.Span.Start
		if seen[arg.Name] {
			v.addError(pos, fmt.Sprintf("@@trigger repeats argument %q", arg.Name))
			continue
		}
		seen[arg.Name] = true
		switch arg.Name {
		case "name":
			literal, ok := arg.Value.(ast.StringLiteral)
			if !ok || !validDatabaseName(literal.Value, provider) {
				v.addError(pos, "@@trigger name must be a valid, non-empty database identifier string")
			} else {
				name = literal.Value
			}
		case "timing":
			id, ok := arg.Value.(ast.Identifier)
			if !ok || !keywordMatches(id.Name, "BEFORE", "AFTER") {
				v.addError(pos, "@@trigger timing must be Before or After")
			}
		case "event":
			id, ok := arg.Value.(ast.Identifier)
			if !ok || !keywordMatches(id.Name, "INSERT", "UPDATE", "DELETE") {
				v.addError(pos, "@@trigger event must be Insert, Update, or Delete")
			} else {
				events[strings.ToUpper(id.Name)] = true
			}
		case "events":
			if provider != "postgresql" {
				v.addError(pos, "@@trigger events is only supported by postgresql")
			}
			list, ok := arg.Value.(ast.ArrayLiteral)
			if !ok || len(list.Elements) == 0 {
				v.addError(pos, "@@trigger events must be a non-empty list")
				continue
			}
			for _, el := range list.Elements {
				id, ok := el.(ast.Identifier)
				key := strings.ToUpper(id.Name)
				if !ok || !keywordMatches(key, "INSERT", "DELETE", "UPDATE") {
					v.addError(el.ExprSpan().Start, "invalid trigger event")
					continue
				}
				if events[key] {
					v.addError(el.ExprSpan().Start, "duplicate trigger event "+key)
				}
				events[key] = true
			}
		case "function":
			if provider != "postgresql" {
				v.addError(pos, "@@trigger function is only supported by postgresql")
			}
			id, ok := arg.Value.(ast.Identifier)
			if !ok || !triggerFunctions[id.Name] {
				v.addError(pos, "@@trigger function must reference a declared function returning trigger with no parameters")
			}
		case "args":
			list, ok := arg.Value.(ast.ArrayLiteral)
			if !ok {
				v.addError(pos, "@@trigger args must be a list of strings")
				continue
			}
			for _, el := range list.Elements {
				s, ok := el.(ast.StringLiteral)
				if !ok || strings.IndexByte(s.Value, 0) >= 0 {
					v.addError(el.ExprSpan().Start, "trigger args must be strings without NUL")
				}
			}
		case "columns":
			columnsPos = pos
			v.validateTriggerColumns(arg, model, modelNames)
		case "body":
			literal, ok := arg.Value.(ast.StringLiteral)
			if literal.Source != "" && provider != "postgresql" {
				v.addError(pos, "sqlFile is only supported by postgresql")
			}
			if !ok || strings.TrimSpace(literal.Value) == "" || strings.ContainsRune(literal.Value, 0) {
				v.addError(pos, "@@trigger body must be a non-empty SQL string without NUL bytes")
			}
		default:
			if arg.Name == "" {
				v.addError(pos, "@@trigger requires named arguments")
			} else {
				v.addError(pos, fmt.Sprintf("unknown @@trigger argument %q", arg.Name))
			}
		}
	}
	if seen["event"] && seen["events"] {
		v.addError(attr.Span.Start, "@@trigger event and events are mutually exclusive")
	}
	if seen["body"] && seen["function"] {
		v.addError(attr.Span.Start, "@@trigger body and function are mutually exclusive")
	}
	if seen["args"] && !seen["function"] {
		v.addError(attr.Span.Start, "@@trigger args requires function")
	}
	for _, required := range []string{"name", "timing", "event", "body"} {
		if required == "event" && seen["events"] || required == "body" && seen["function"] {
			continue
		}
		if !seen[required] {
			v.addError(attr.Span.Start, fmt.Sprintf("@@trigger requires the %q argument", required))
		}
	}
	if seen["columns"] {
		if !events["UPDATE"] {
			v.addError(columnsPos, "@@trigger columns requires event: Update")
		}
		if provider == "mysql" {
			v.addError(columnsPos, "@@trigger columns (UPDATE OF) is not supported by MySQL")
		}
	}
	return name
}

// validateTriggerColumns checks the UPDATE OF column list: a non-empty array
// of distinct scalar fields of the trigger's model.
func (v *validator) validateTriggerColumns(arg ast.AttributeArg, model ast.ModelDecl, modelNames map[string]bool) {
	arr, ok := arg.Value.(ast.ArrayLiteral)
	if !ok || len(arr.Elements) == 0 {
		v.addError(arg.Span.Start, "@@trigger columns must be a non-empty array of fields")
		return
	}
	fields := make(map[string]ast.FieldDecl, len(model.Fields))
	for _, field := range model.Fields {
		fields[field.Name] = field
	}
	seen := make(map[string]bool, len(arr.Elements))
	for _, elem := range arr.Elements {
		id, ok := elem.(ast.Identifier)
		if !ok {
			v.addError(elem.ExprSpan().Start, "@@trigger columns must be field names")
			continue
		}
		field, ok := fields[id.Name]
		switch {
		case !ok:
			v.addError(id.Span.Start, fmt.Sprintf("@@trigger columns references unknown field %q in model %q", id.Name, model.Name))
		case modelNames[field.Type.Name]:
			v.addError(id.Span.Start, fmt.Sprintf("@@trigger columns cannot reference relation field %q", id.Name))
		case seen[id.Name]:
			v.addError(id.Span.Start, fmt.Sprintf("@@trigger columns repeats field %q", id.Name))
		}
		seen[id.Name] = true
	}
}

func validDatabaseName(name, provider string) bool {
	if name == "" || strings.TrimSpace(name) != name || strings.ContainsFunc(name, unicode.IsControl) {
		return false
	}
	switch provider {
	case "sqlite":
		return !strings.HasPrefix(strings.ToLower(name), "sqlite_")
	case "mysql":
		return utf8.RuneCountInString(name) <= 64 && !strings.ContainsFunc(name, func(r rune) bool { return r > '\uFFFF' })
	default:
		return len(name) <= 63
	}
}

func keywordMatches(value string, keywords ...string) bool {
	for _, keyword := range keywords {
		if strings.EqualFold(value, keyword) {
			return true
		}
	}
	return false
}

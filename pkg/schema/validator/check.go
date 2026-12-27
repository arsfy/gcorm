package validator

import (
	"fmt"
	"strings"

	"github.com/arsfy/gcorm/internal/pgsql"
	"github.com/arsfy/gcorm/pkg/schema/ast"
)

func (v *validator) validateCheck(a ast.Attribute, names, keys map[string]bool) {
	if v.provider != "" && v.provider != "postgresql" {
		v.addError(a.Span.Start, "@@check is only supported by postgresql")
	}
	seen := map[string]bool{}
	for _, arg := range a.Args {
		pos := arg.Span.Start
		if seen[arg.Name] {
			v.addError(pos, "duplicate @@check argument "+arg.Name)
		}
		seen[arg.Name] = true
		val, ok := arg.Value.(ast.StringLiteral)
		switch arg.Name {
		case "name":
			if !ok || !validDatabaseName(val.Value, "postgresql") {
				v.addError(pos, "@@check name must be a non-empty database identifier of at most 63 bytes")
				continue
			}
			if keys[val.Value] {
				v.addError(pos, fmt.Sprintf("@@check name %q conflicts with a primary or unique constraint", val.Value))
			}
			if names[val.Value] {
				v.addError(pos, fmt.Sprintf("duplicate @@check name %q", val.Value))
			}
			names[val.Value] = true
		case "expression":
			if !ok || strings.TrimSpace(val.Value) == "" {
				v.addError(pos, "@@check expression must be a non-empty SQL string")
				continue
			}
			if err := pgsql.CheckExpression(val.Value); err != nil {
				v.addError(pos, "@@check expression: "+err.Error())
			}
		default:
			v.addError(pos, fmt.Sprintf("unknown @@check argument %q", arg.Name))
		}
	}
	if !seen["name"] || !seen["expression"] {
		v.addError(a.Span.Start, "@@check requires name and expression")
	}
}

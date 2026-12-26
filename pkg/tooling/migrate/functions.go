package migrate

import (
	"fmt"
	"slices"
	"strings"

	"github.com/arsfy/gcorm/internal/pgsql"
	"github.com/arsfy/gcorm/pkg/schema/ir"
)

// SameFunctionDefinition compares executable definitions, ignoring only
// leading/trailing whitespace. Whitespace inside SQL strings is significant.
func SameFunctionDefinition(a, b *ir.Function) bool {
	return a.Key() == b.Key() && a.Returns == b.Returns && a.Language == b.Language && slices.Equal(a.Parameters, b.Parameters) && strings.TrimSpace(a.Body) == strings.TrimSpace(b.Body)
}

func functionOrder(list []*ir.Function) []*ir.Function {
	names := make(map[string]*ir.Function, len(list))
	for _, f := range list {
		if !f.External {
			names[f.Name] = f
		}
	}
	seen := map[string]bool{}
	ordered := make([]*ir.Function, 0, len(list))
	var visit func(*ir.Function)
	visit = func(f *ir.Function) {
		if f == nil || f.External || seen[f.Key()] {
			return
		}
		seen[f.Key()] = true
		for _, name := range f.DependsOn {
			visit(names[name])
		}
		ordered = append(ordered, f)
	}
	for _, f := range list {
		visit(f)
	}
	return ordered
}

func compareFunctions(cs *Changeset, before, after *ir.Schema) {
	if len(before.Functions)+len(after.Functions) == 0 {
		return
	}
	old := map[string]*ir.Function{}
	target := map[string]*ir.Function{}
	for _, f := range before.Functions {
		old[f.Key()] = f
	}
	for _, f := range after.Functions {
		target[f.Key()] = f
	}
	drops := functionOrder(before.Functions)
	slices.Reverse(drops)
	for _, f := range drops {
		if target[f.Key()] != nil {
			continue
		}
		if f.Unsupported != "" {
			cs.Err = fmt.Errorf("cannot drop %s.%s(%s): %s", f.Schema, f.DBName, f.InputTypes(), f.Unsupported)
			return
		}
		cs.add(Change{Type: DropFunction, Schema: f.Schema, Model: f.DBName + "(" + f.InputTypes() + ")", OldFunction: f, Rollback: DestructiveRollback})
	}
	for _, f := range functionOrder(after.Functions) {
		prev := old[f.Key()]
		c := Change{Schema: f.Schema, Model: f.DBName + "(" + f.InputTypes() + ")", OldFunction: prev, NewFunction: f, Rollback: SafeRollback}
		switch {
		case prev == nil:
			c.Type = CreateFunction
		case prev.Unsupported != "":
			cs.Err = fmt.Errorf("cannot manage %s.%s: %s", c.Schema, c.Model, prev.Unsupported)
			return
		case prev.External:
			cs.Err = fmt.Errorf("external function %s.%s requires explicit adoption of %s", c.Schema, c.Model, f.Name)
			return
		case prev.Returns != f.Returns || !slices.Equal(prev.Parameters, f.Parameters):
			cs.Err = fmt.Errorf("%s.%s: changing return type or parameter names requires an explicit migration", c.Schema, c.Model)
			return
		case !SameFunctionDefinition(prev, f):
			c.Type = ReplaceFunction
			if prev.ExternalDependents {
				c.Rollback = ReviewRequired
			}
		case prev.Name != f.Name || !slices.Equal(prev.DependsOn, f.DependsOn):
			c.Type = RecordFunction
		default:
			continue
		}
		cs.add(c)
	}
	checkConstraintOrder(cs, after)
}

// A CHECK is installed before new functions. Refuse ambiguous ordering
// instead of letting a same-named function in search_path satisfy the rule.
func checkConstraintOrder(cs *Changeset, after *ir.Schema) {
	newNames := map[string]bool{}
	for _, c := range cs.Changes {
		if c.Type == CreateFunction {
			newNames[c.NewFunction.DBName] = true
		}
	}
	if len(newNames) == 0 {
		return
	}
	check := func(table, name, expr string) {
		var prev string
		_ = pgsql.Scan(expr, func(t pgsql.Token) error {
			if t.Text == "(" && newNames[prev] {
				cs.Err = fmt.Errorf("CHECK %s.%s may call new function %s before creation; migrate the function first", table, name, prev)
			}
			prev = strings.ToLower(t.Text)
			if strings.HasPrefix(t.Text, "\"") {
				prev = strings.ReplaceAll(strings.Trim(t.Text, "\""), "\"\"", "\"")
			}
			return nil
		})
	}
	for _, c := range cs.Changes {
		switch c.Type {
		case CreateTable:
			if m := findTableModel(after, c.Schema, c.Model); m != nil {
				for _, rule := range m.Checks {
					check(c.Model, rule.Name, rule.Expression)
				}
			}
		case AddCheck:
			check(c.Model, c.Field, c.NewValue)
		}
	}
}

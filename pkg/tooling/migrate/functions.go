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
	return a.Key() == b.Key() && a.Returns == b.Returns && a.Language == b.Language && a.EffectiveVolatility() == b.EffectiveVolatility() &&
		slices.Equal(a.Parameters, b.Parameters) && strings.TrimSpace(a.Body) == strings.TrimSpace(b.Body)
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
		if _, ok := functionVolatilities[f.EffectiveVolatility()]; !ok {
			cs.Err = fmt.Errorf("unsupported volatility %q for function %s", f.Volatility, f.Name)
			return
		}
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
	checkFunctionOrder(cs, after)
}

// Table defaults and checks precede new functions. Index expressions and
// predicates can instead be installed separately after immutable functions.
func checkFunctionOrder(cs *Changeset, after *ir.Schema) {
	if cs.Err != nil {
		return
	}
	newNames := map[string]bool{}
	affected := map[string]bool{}
	for _, c := range cs.Changes {
		if c.Type == CreateFunction {
			newNames[c.NewFunction.DBName] = true
		}
		if c.Type == CreateFunction || c.Type == ReplaceFunction {
			affected[c.NewFunction.Name] = true
		}
	}
	if len(affected) == 0 {
		return
	}
	// A changed helper can alter the result of an unchanged indexed caller.
	immutable := map[string]bool{}
	for _, f := range functionOrder(after.Functions) {
		if affected[f.Name] || slices.ContainsFunc(f.DependsOn, func(dep string) bool { return affected[dep] }) {
			affected[f.Name] = true
			if f.EffectiveVolatility() == "Immutable" {
				immutable[f.DBName] = true
			}
		}
	}
	check := func(c Change, kind, name, expr string) {
		if expr == "" || cs.Err != nil {
			return
		}
		var prev string
		_ = pgsql.Scan(expr, func(t pgsql.Token) error {
			if t.Comment {
				return nil
			}
			if t.Text == "(" && kind == "INDEX" && immutable[prev] {
				if cs.functionIndexes == nil {
					cs.functionIndexes = make(map[[2]string]bool)
				}
				cs.functionIndexes[[2]string{c.Schema, name}] = true
			} else if t.Text == "(" && newNames[prev] {
				cs.Err = fmt.Errorf("%s %s.%s may call new function %s before creation; migrate the function first", kind, c.Model, name, prev)
				return cs.Err
			}
			prev = strings.ToLower(t.Text)
			if t.Text[0] == '"' {
				prev = strings.ReplaceAll(t.Text[1:len(t.Text)-1], `""`, `"`)
			}
			return nil
		})
	}
	checkDefault := func(c Change, f *ir.Field) {
		if f != nil && f.Default != nil && f.Default.IsFunction && f.Default.FuncName == "dbgenerated" && len(f.Default.FuncArgs) > 0 {
			check(c, "DEFAULT", columnName(f), dbGeneratedExpr(f.Default.FuncArgs[0]))
		}
	}
	for _, c := range cs.Changes {
		switch c.Type {
		case CreateTable:
			if m := findTableModel(after, c.Schema, c.Model); m != nil {
				for _, rule := range m.Checks {
					check(c, "CHECK", rule.Name, rule.Expression)
				}
				for _, idx := range m.Indexes {
					name := effectiveIndexName("postgresql", m, idx)
					check(c, "INDEX", name, idx.Where)
					for _, col := range idx.Columns {
						check(c, "INDEX", name, col.Expression)
					}
				}
				for _, f := range m.ScalarFields() {
					checkDefault(c, f)
				}
			}
		case AddCheck:
			check(c, "CHECK", c.Field, c.NewValue)
		case AddIndex:
			check(c, "INDEX", c.NewValue, c.Details["where"])
			for _, expr := range splitIndexExpressions(c.Details["expressions"]) {
				check(c, "INDEX", c.NewValue, expr)
			}
		case AddColumn, AlterDefault, AlterType:
			checkDefault(c, c.NewField)
		}
	}
}

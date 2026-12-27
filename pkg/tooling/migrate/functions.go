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
	return a.Key() == b.Key() && a.Returns == b.Returns && a.Language == b.Language &&
		a.Strict == b.Strict && a.EffectiveParallel() == b.EffectiveParallel() && a.EffectiveVolatility() == b.EffectiveVolatility() &&
		slices.Equal(a.Parameters, b.Parameters) && strings.TrimSpace(a.Body) == strings.TrimSpace(b.Body)
}

func parallelOnly(old, next *ir.Function) bool {
	if old.EffectiveParallel() == next.EffectiveParallel() {
		return false
	}
	adjusted := *old
	adjusted.Parallel = next.Parallel
	return SameFunctionDefinition(&adjusted, next)
}

// The catalog returns [] for no arguments, whereas the compiler records nil.
func matchesRegistration(f *ir.Function) bool {
	if f.RegisteredDigest == functionDigest(f) {
		return true
	}
	if len(f.Parameters) != 0 {
		return false
	}
	empty := *f
	empty.Parameters = nil
	return f.RegisteredDigest == functionDigest(&empty)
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
		if _, ok := functionParallelModes[f.EffectiveParallel()]; !ok {
			cs.Err = fmt.Errorf("unsupported parallel safety %q for function %s", f.Parallel, f.Name)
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
			if before.Live && (prev.Strict != f.Strict || prev.EffectiveParallel() != f.EffectiveParallel()) && !matchesRegistration(prev) {
				c.Rollback = ReviewRequired
				cs.Warnings = append(cs.Warnings, fmt.Sprintf("function %s.%s differs from its registered definition: strict %t -> %t, parallel %s -> %s", c.Schema, c.Model, prev.Strict, f.Strict, prev.EffectiveParallel(), f.EffectiveParallel()))
			}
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

// Build tables before their functions, then install the expressions that call
// those functions. Keep ADD COLUMN ... DEFAULT intact for PostgreSQL backfill.
func checkFunctionOrder(cs *Changeset, after *ir.Schema) {
	if cs.Err != nil {
		return
	}
	newNames := map[string]bool{}
	affected := map[string]bool{}
	changed := map[string]bool{}
	for _, c := range cs.Changes {
		if c.Type == CreateFunction {
			newNames[c.NewFunction.DBName] = true
		}
		if c.Type == ReplaceFunction && !parallelOnly(c.OldFunction, c.NewFunction) {
			changed[c.NewFunction.Name] = true
		}
		if c.Type == CreateFunction || c.Type == ReplaceFunction {
			affected[c.NewFunction.Name] = true
		}
	}
	if len(affected) == 0 {
		return
	}
	// A changed helper can alter the result of an unchanged caller.
	names, immutable := map[string]bool{}, map[string]bool{}
	recheck := map[string]bool{}
	for _, f := range functionOrder(after.Functions) {
		if changed[f.Name] || slices.ContainsFunc(f.DependsOn, func(dep string) bool { return changed[dep] }) {
			changed[f.Name] = true
			recheck[f.DBName] = true
		}
		if affected[f.Name] || slices.ContainsFunc(f.DependsOn, func(dep string) bool { return affected[dep] }) {
			affected[f.Name] = true
			names[f.DBName] = true
			if f.EffectiveVolatility() == "Immutable" {
				immutable[f.DBName] = true
				delete(newNames, f.DBName)
			}
		}
	}
	if len(recheck) > 0 {
		cs.revalidateFunctionChecks(after, recheck)
	}
	calls := functionCalls{affected: names, immutable: immutable, newNonImmutable: newNames}
	lateColumns := map[string]bool{}
	for i := range cs.Changes {
		c := &cs.Changes[i]
		switch c.Type {
		case CreateTable:
			if m := findTableModel(after, c.Schema, c.Model); m != nil {
				c.createModel = calls.initialTable(cs, *c, m)
			}
		case AddCheck:
			c.afterFunctions = pgsql.CalledName(c.NewValue, names) != ""
		case AddIndex:
			c.afterFunctions = calls.index(cs, *c, c.NewValue, c.Details["where"])
			for _, expr := range splitIndexExpressions(c.Details["expressions"]) {
				c.afterFunctions = calls.index(cs, *c, c.NewValue, expr) || c.afterFunctions
			}
		case AddColumn:
			if calls.columnDefault(cs, *c, c.NewField) {
				c.afterFunctions = true
				lateColumns[tableKey(c.Schema, c.Model)] = true
			}
		case AlterDefault, AlterType:
			if !calls.columnDefault(cs, *c, c.NewField) {
				continue
			}
			if c.Type == AlterType && isAutoIncrementDefault(fieldDefaultSignature(c.OldField)) ||
				c.Type == AlterDefault && postgresAlterTypeSetsDefault(cs, *c) {
				continue
			}
			// Remove the old default before dropping its function or casting
			// the column. Restore it on rollback after the old function exists.
			if c.Type == AlterDefault && c.OldValue == "" {
				c.afterFunctions = true
				continue
			}
			cs.deferDefault(*c, c.NewField)
			c.splitDefault = true
		}
	}
	if len(lateColumns) > 0 {
		for i := range cs.Changes {
			c := &cs.Changes[i]
			switch c.Type {
			case AddFK:
				// Either end of a foreign key may use a newly added column.
				c.afterFunctions = true
			case AddCheck, AddIndex, AddUnique, ChangePK:
				if lateColumns[tableKey(c.Schema, c.Model)] && !(c.Type == ChangePK && c.NewValue == "") {
					c.afterFunctions = true
				}
			}
		}
	}
}

type functionCalls struct {
	affected, immutable, newNonImmutable map[string]bool
}

func (calls functionCalls) index(cs *Changeset, c Change, name, expr string) bool {
	if fn := pgsql.CalledName(expr, calls.newNonImmutable); fn != "" {
		cs.Err = fmt.Errorf("INDEX %s.%s may call new function %s which is not declared Immutable", c.Model, name, fn)
	}
	return pgsql.CalledName(expr, calls.immutable) != ""
}

func (calls functionCalls) columnDefault(cs *Changeset, c Change, f *ir.Field) bool {
	if f == nil || f.Default == nil || !f.Default.IsFunction || f.Default.FuncName != "dbgenerated" || len(f.Default.FuncArgs) == 0 {
		return false
	}
	if pgsql.CalledName(dbGeneratedExpr(f.Default.FuncArgs[0]), calls.affected) == "" {
		return false
	}
	if f.IsGenerated {
		cs.Err = fmt.Errorf("generated column %s.%s requires its function in an earlier migration", c.Model, columnName(f))
		return false
	}
	return true
}

// Work on a copy. Snapshots and subsequent diff operations need the full model.
func (calls functionCalls) initialTable(cs *Changeset, c Change, m *ir.Model) *ir.Model {
	initial := *m
	initial.Fields = slices.Clone(m.Fields)
	for j, f := range m.Fields {
		if calls.columnDefault(cs, c, f) {
			initial.Fields[j] = withoutDefault(f)
			cs.deferDefault(c, f)
		}
	}
	initial.Checks = nil
	for _, rule := range m.Checks {
		if pgsql.CalledName(rule.Expression, calls.affected) == "" {
			initial.Checks = append(initial.Checks, rule)
			continue
		}
		cs.functionExtras = append(cs.functionExtras, Change{Type: AddCheck, Schema: c.Schema, Model: c.Model,
			Field: rule.Name, NewValue: rule.Expression, Rollback: SafeRollback})
	}
	initial.Indexes = nil
	for _, idx := range m.Indexes {
		name := effectiveIndexName("postgresql", m, idx)
		deferIndex := calls.index(cs, c, name, idx.Where)
		for _, col := range idx.Columns {
			deferIndex = calls.index(cs, c, name, col.Expression) || deferIndex
		}
		if !deferIndex {
			initial.Indexes = append(initial.Indexes, idx)
			continue
		}
		cs.functionExtras = append(cs.functionExtras, Change{Type: AddIndex, Schema: c.Schema, Model: c.Model,
			NewValue: name, Details: indexDetails(normalizedIndex("postgresql", m, idx)), Rollback: SafeRollback})
	}
	return &initial
}

func withoutDefault(f *ir.Field) *ir.Field {
	clone := *f
	clone.Default, clone.IsUpdatedAt = nil, false
	return &clone
}

func (cs *Changeset) deferDefault(c Change, f *ir.Field) {
	cs.functionExtras = append(cs.functionExtras, Change{Type: AlterDefault, Schema: c.Schema, Model: c.Model, Field: columnName(f),
		NewField: f, NewValue: fieldDefaultSignature(f), afterFunctions: true, Rollback: SafeRollback})
}

// Install each default's prerequisites before ADD COLUMN and its readers
// afterwards. A function used by the default may read the pre-add table.
func orderFunctionColumns(schema *ir.Schema, functions, columns []Change) []Change {
	if len(columns) == 0 {
		return functions
	}
	byTable := map[string][]int{}
	needs := make([]map[string]bool, len(columns))
	decls := functionOrder(schema.Functions)
	for i, c := range columns {
		m := findTableModel(schema, c.Schema, c.Model)
		byTable[m.Name] = append(byTable[m.Name], i)
		expr := dbGeneratedExpr(c.NewField.Default.FuncArgs[0])
		needs[i] = map[string]bool{}
		// Walk backwards so an unchanged wrapper also pulls in changed helpers.
		for j := len(decls) - 1; j >= 0; j-- {
			f := decls[j]
			if !needs[i][f.Name] && pgsql.CalledName(expr, map[string]bool{f.DBName: true}) == "" {
				continue
			}
			needs[i][f.Name] = true
			for _, dep := range f.DependsOn {
				needs[i][dep] = true
			}
		}
	}
	var ordered []Change
	done := map[string]bool{}
	active := map[string]bool{}
	var visit func(Change)
	var addColumn func(int)
	addColumn = func(i int) {
		for name := range needs[i] {
			if active[name] {
				return
			}
		}
		required := needs[i]
		needs[i] = nil
		for _, c := range functions {
			if required[c.NewFunction.Name] {
				visit(c)
			}
		}
		ordered = append(ordered, columns[i])
	}
	visit = func(c Change) {
		f := c.NewFunction
		if done[f.Name] {
			return
		}
		active[f.Name] = true
		for _, dep := range f.DependsOn {
			for _, i := range byTable[dep] {
				if needs[i] != nil {
					addColumn(i)
				}
			}
		}
		delete(active, f.Name)
		done[f.Name] = true
		ordered = append(ordered, c)
	}
	for i := range columns {
		if needs[i] != nil {
			addColumn(i)
		}
	}
	for _, c := range functions {
		visit(c)
	}
	return ordered
}

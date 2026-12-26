package migrate

import (
	"fmt"
	"strings"

	"github.com/arsfy/gcorm/pkg/schema/ir"
)

func compareChecks(cs *Changeset, before, after *ir.Model) {
	if after == nil {
		for _, c := range before.Checks {
			if c.Unsupported != "" {
				cs.Err = fmt.Errorf("cannot drop %s with CHECK %q: %s", qualifiedModel(before), c.Name, c.Unsupported)
				return
			}
		}
		return
	}
	if len(before.Checks)+len(after.Checks) == 0 {
		return
	}
	index := func(m *ir.Model) map[string]*ir.Check {
		out := make(map[string]*ir.Check, len(m.Checks))
		for _, c := range m.Checks {
			out[c.Name] = c
		}
		return out
	}
	old, target := index(before), index(after)
	for _, name := range mergedSortedKeys(old, target) {
		a, b := old[name], target[name]
		if a != nil && a.Unsupported != "" {
			msg := fmt.Sprintf("cannot manage CHECK %s.%s: %s", qualifiedModel(before), name, a.Unsupported)
			if b != nil {
				cs.Err = fmt.Errorf("%s", msg)
			} else {
				cs.Warnings = append(cs.Warnings, msg)
				// PostgreSQL drops a column's CHECK implicitly, even without CASCADE.
				for _, col := range a.DependentColumns {
					if !findColumnInModel(after, col) {
						cs.Err = fmt.Errorf("cannot drop column %s.%s with CHECK %q: %s", qualifiedModel(before), col, a.Name, a.Unsupported)
						return
					}
				}
			}
			continue
		}
		if a != nil && b != nil && strings.TrimSpace(a.Expression) == strings.TrimSpace(b.Expression) {
			continue
		}
		if a != nil {
			cs.add(Change{Type: DropCheck, Model: after.TableName(), Field: name, OldValue: a.Expression})
		}
		if b != nil {
			cs.add(Change{Type: AddCheck, Model: after.TableName(), Field: name, NewValue: b.Expression})
		}
	}
}

func (g DDLGenerator) checkSQL(c Change, add bool, expression string) string {
	table := g.tableRef(c.Schema, c.Model)
	if add {
		return fmt.Sprintf("ALTER TABLE %s ADD CONSTRAINT %s CHECK (%s);", table, g.quoteID(c.Field), expression)
	}
	return fmt.Sprintf("ALTER TABLE %s DROP CONSTRAINT %s;", table, g.quoteID(c.Field))
}

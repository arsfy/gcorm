package migrate

import (
	"fmt"
	"slices"
	"strings"

	"github.com/arsfy/gcorm/internal/sqlname"
	"github.com/arsfy/gcorm/pkg/schema/ir"
)

func qualifiedModel(m *ir.Model) string {
	if m.Schema != "" {
		return m.Schema + "." + m.TableName()
	}
	return m.TableName()
}

// IndexOwnershipChange records an explicit handoff separately from structural DDL.
// An empty Schema refers to the project's default namespace.
type IndexOwnershipChange struct {
	Schema    string `json:"schema,omitempty"`
	Table     string `json:"table"`
	Index     string `json:"index"`
	Protected bool   `json:"protected"`
}

func (change IndexOwnershipChange) String() string {
	table := change.Table
	if change.Schema != "" {
		table = change.Schema + "." + table
	}
	action := "release"
	if change.Protected {
		action = "protect"
	}
	return action + " " + table + "." + change.Index
}

func (cs *Changeset) recordIndexOwnership(old, target *ir.Model) {
	moved := old != nil && old.Schema != target.Schema
	if old != nil && !moved && slices.Equal(old.UnmanagedIndexes, target.UnmanagedIndexes) {
		return
	}
	if old != nil {
		for _, name := range old.UnmanagedIndexes {
			if moved || !target.ProtectsIndex(name) {
				cs.IndexOwnership = append(cs.IndexOwnership, IndexOwnershipChange{Schema: old.Schema, Table: old.TableName(), Index: name})
			}
		}
	}
	for _, name := range target.UnmanagedIndexes {
		if moved || !old.ProtectsIndex(name) {
			cs.IndexOwnership = append(cs.IndexOwnership, IndexOwnershipChange{Schema: target.Schema, Table: target.TableName(), Index: name, Protected: true})
		}
	}
	cs.OwnershipChanged = len(cs.IndexOwnership) > 0
}

// Offline snapshots cannot establish equivalence to an external index,
// including one now declared as a unique constraint.
func (cs *Changeset) deferIndexAdoption(old *ir.Model, name string) bool {
	if !old.ProtectsIndex(name) || cs.Old != nil && cs.Old.Live {
		return false
	}
	cs.Warnings = append(cs.Warnings, "verify external index "+qualifiedModel(old)+"."+name+" with db push before adoption")
	return true
}

// Key constraints cannot be delegated as standalone indexes. Preserve their
// storage and enforcement attributes even under destructive-change approval.
func (cs *Changeset) guardCatalogKeys(model *ir.Model, changes []Change) {
	for _, key := range model.UnsupportedKeys {
		name := qualifiedModel(model) + "." + key.Name
		cs.Warnings = append(cs.Warnings, fmt.Sprintf("preserving key %s: %s", name, key.Reason))
		for _, c := range changes {
			if c.Type == DropTable ||
				c.Type == DropColumn && slices.Contains(key.Columns, c.Field) ||
				c.Type == ChangePK && key.Name == model.PrimaryKeyName ||
				c.Type == DropUnique && key.Name == c.OldValue ||
				(c.Type == AddIndex || c.Type == AddUnique) && key.Name == c.NewValue {
				cs.Err = fmt.Errorf("cannot apply %s to key %s with %s; migrate it explicitly", c.Type, name, key.Reason)
				return
			}
		}
	}
}

// checkIndexOwnership runs before index comparison, while both live indexes
// and the target's declaration of ownership are still available.
func (cs *Changeset) checkIndexOwnership(old, target *ir.Model) {
	if target == nil {
		for _, idx := range old.Indexes {
			if idx.Unsupported != "" {
				cs.Err = fmt.Errorf("cannot drop %s with unrepresentable index %q: %s", qualifiedModel(old), idx.Name, idx.Unsupported)
				return
			}
		}
		if len(old.UnmanagedIndexes) > 0 {
			cs.Err = fmt.Errorf("cannot drop %s with protected index %q; release protection first", qualifiedModel(old), old.UnmanagedIndexes[0])
		}
		return
	}
	cs.recordIndexOwnership(old, target)
	table := qualifiedModel(target)
	if old != nil {
		for _, idx := range old.Indexes {
			if idx.Unsupported == "" || target.ProtectsIndex(idx.Name) {
				continue
			}
			cs.Warnings = append(cs.Warnings, fmt.Sprintf("preserving %s.%s: %s", table, idx.Name, idx.Unsupported))
			for _, declared := range target.Indexes {
				if effectiveIndexName("postgresql", target, declared) == idx.Name {
					cs.Err = fmt.Errorf("cannot replace index %s.%s: %s", table, idx.Name, idx.Unsupported)
					return
				}
			}
			cs.guardIndexColumns(old, target, idx.Name, idx)
			if cs.Err != nil {
				return
			}
		}
	}
	for _, name := range target.UnmanagedIndexes {
		for _, m := range []*ir.Model{old, target} {
			if m == nil {
				continue
			}
			if m.PrimaryKeyName == name || m.PrimaryKey != nil && name == PostgresPrimaryKeyName(m.TableName()) {
				cs.Err = fmt.Errorf("%s.%s is a primary key and cannot be protected as an index", table, name)
				return
			}
			for _, uc := range mapUniqueConstraints(m) {
				if uc.Name == name || uc.Name == "" && (DefaultUniqueName(m.TableName(), uc.Fields) == name || PostgresUniqueKeyName(m.TableName(), uc.Fields) == name) {
					cs.Err = fmt.Errorf("%s.%s is a unique constraint, not a standalone index", table, name)
					return
				}
			}
		}
		for _, idx := range target.Indexes {
			if effectiveIndexName("postgresql", target, idx) == name {
				cs.Err = fmt.Errorf("%s.%s cannot be both managed and unmanaged", table, name)
				return
			}
		}
		var live *ir.Index
		if old != nil {
			for _, idx := range old.Indexes {
				if effectiveIndexName("postgresql", old, idx) == name {
					live = idx
					break
				}
			}
			// Offline snapshots cannot disprove a dependency on a newly
			// protected external index whose definition is unavailable.
			if live != nil || !cs.Old.Live {
				cs.guardIndexColumns(old, target, name, live)
			}
		}
		if live == nil && (cs.Old == nil || cs.Old.Live || !old.ProtectsIndex(name)) {
			cs.Warnings = append(cs.Warnings, fmt.Sprintf("external index %s.%s is missing; gcorm will not create it", table, name))
		}
	}
}

func (cs *Changeset) guardIndexColumns(old, target *ir.Model, name string, idx *ir.Index) {
	// Snapshots omit external definitions. Without a catalog dependency list,
	// conservatively block column removal for expression and predicate indexes.
	targetCols := make(map[string]struct{}, len(target.Fields))
	for _, f := range target.Fields {
		if f.Type != ir.FieldKindRelation {
			targetCols[columnName(f)] = struct{}{}
		}
	}
	var depCols map[string]struct{}
	if idx != nil {
		if idx.DependentColumns != nil {
			depCols = make(map[string]struct{}, len(idx.DependentColumns))
			for _, col := range idx.DependentColumns {
				depCols[col] = struct{}{}
			}
		} else if !indexHasExpressions(idx) && strings.TrimSpace(idx.Where) == "" {
			fields := normalizeFieldNames(old, idx.Fields)
			depCols = make(map[string]struct{}, len(fields))
			for _, col := range fields {
				depCols[col] = struct{}{}
			}
		}
	}
	for _, f := range old.Fields {
		if f.Type == ir.FieldKindRelation {
			continue
		}
		column := columnName(f)
		if _, ok := targetCols[column]; ok {
			continue
		}
		if depCols != nil {
			if _, ok := depCols[column]; !ok {
				continue
			}
		}
		if idx != nil && idx.Unsupported != "" && !target.ProtectsIndex(name) {
			cs.Err = fmt.Errorf("cannot drop column %s.%s with unrepresentable index %q: %s", qualifiedModel(target), column, name, idx.Unsupported)
			return
		}
		cs.Err = fmt.Errorf("cannot drop column %s.%s with protected index %q; release protection first", qualifiedModel(target), column, name)
		return
	}
}

func findColumnInModel(m *ir.Model, col string) bool {
	for _, f := range m.Fields {
		if f.Type != ir.FieldKindRelation && columnName(f) == col {
			return true
		}
	}
	return false
}

func (g DDLGenerator) indexOwnershipSteps(cs *Changeset, reverse bool) []DDLStep {
	if g.Dialect != "postgresql" || len(cs.IndexOwnership) == 0 {
		return nil
	}
	table := g.metadataTable(sqlname.IndexRegistry)
	var steps []DDLStep
	changes := cs.IndexOwnership
	if reverse {
		changes = slices.Clone(changes)
		slices.Reverse(changes)
	}
	for _, change := range changes {
		// Down leaves newly created protected tables in place for review.
		if reverse && change.Protected && slices.ContainsFunc(cs.Changes, func(c Change) bool {
			return c.Type == CreateTable && c.Model == change.Table && c.Schema == change.Schema
		}) {
			continue
		}
		if len(steps) == 0 {
			steps = append(steps, DDLStep{SQL: "CREATE TABLE IF NOT EXISTS " + table + " (ns TEXT NOT NULL,tbl TEXT NOT NULL,idx TEXT NOT NULL,PRIMARY KEY(ns,tbl,idx));", SingleStatement: true})
		}
		ns := "current_schema()"
		if change.Schema != "" {
			ns = quotePostgresString(change.Schema)
		}
		tbl, idx := quotePostgresString(change.Table), quotePostgresString(change.Index)
		var sql string
		if change.Protected != reverse {
			sql = fmt.Sprintf("INSERT INTO %s (ns,tbl,idx) VALUES (%s,%s,%s) ON CONFLICT DO NOTHING;", table, ns, tbl, idx)
		} else {
			sql = fmt.Sprintf("DELETE FROM %s WHERE ns=%s AND tbl=%s AND idx=%s;", table, ns, tbl, idx)
		}
		steps = append(steps, DDLStep{SQL: sql, SingleStatement: true})
	}
	return steps
}

package dbpush

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/arsfy/gcorm/internal/pgsql"
	"github.com/arsfy/gcorm/pkg/schema/ir"
	"github.com/arsfy/gcorm/pkg/tooling/migrate"
)

const (
	postgresIndexProbeSavepoint = "gco_push_index_probe"
	postgresIndexProbeOne       = "gco_push_index_probe_one"
)

func newProbeTableName() string {
	return "gco_probe_" + strings.ToLower(rand.Text())
}

// A pooled connection can already own temporary tables. Use a fresh name
// for each probe and surface setup errors instead of planning a rebuild.
func createProbeTable(ctx context.Context, tx sqlRunner, source string) (string, error) {
	name := newProbeTableName()
	stmt := "CREATE TEMP TABLE " + quotePostgresIdent(name) + " (LIKE " + source + ")"
	if _, err := tx.ExecContext(ctx, stmt); err != nil {
		return "", fmt.Errorf("create temporary probe table for %s: %w", source, err)
	}
	return name, nil
}

// A candidate can refer to columns not added yet. Permission and read-only
// failures, however, say nothing about the candidate definition.
func probeAccessError(err error) bool {
	var state interface{ SQLState() string }
	return errors.As(err, &state) && (state.SQLState() == "42501" || state.SQLState() == "25006")
}

// postgresIndexRebuild is a DropIndex immediately followed by an AddIndex of
// the same index, which the planner emits when the textual definitions differ.
type postgresIndexRebuild struct {
	drop, add int
}

// dropEquivalentPostgresIndexRebuilds removes index rebuilds whose target
// definition PostgreSQL deparses exactly like the live index.
//
// Index predicates and expressions are raw SQL that PostgreSQL rewrites when
// it stores them (operators, casts, parentheses, literal formats that depend
// on the session TimeZone, ...). Text normalization cannot cover all of that,
// so each candidate is created on an empty TEMP copy of its table inside a
// savepoint and compared through pg_get_indexdef. Nothing persists: the
// savepoint is always rolled back.
func dropEquivalentPostgresIndexRebuilds(ctx context.Context, tx *sql.Tx, cs *migrate.Changeset, target *ir.Schema) (*migrate.Changeset, error) {
	rebuilds := postgresIndexRebuildCandidates(cs, target)
	if len(rebuilds) == 0 {
		return cs, nil
	}

	gen := migrate.DDLGenerator{Dialect: "postgresql", Schema: target}
	equivalent := make(map[int]bool)
	byTable := make(map[string][]postgresIndexRebuild)
	var tables []string
	for _, r := range rebuilds {
		c := cs.Changes[r.add]
		key := postgresTableKey(c.Schema, c.Model)
		if _, ok := byTable[key]; !ok {
			tables = append(tables, key)
		}
		byTable[key] = append(byTable[key], r)
	}

	for _, key := range tables {
		group := byTable[key]
		first := cs.Changes[group[0].add]
		if err := probePostgresTableIndexes(ctx, tx, gen, cs, first.Schema, first.Model, group, equivalent); err != nil {
			return nil, err
		}
	}
	if len(equivalent) == 0 {
		return cs, nil
	}

	out := *cs
	out.Changes = make([]migrate.Change, 0, len(cs.Changes))
	for i, c := range cs.Changes {
		if !equivalent[i] {
			out.Changes = append(out.Changes, c)
		}
	}
	return &out, nil
}

func probePostgresTableIndexes(ctx context.Context, tx *sql.Tx, gen migrate.DDLGenerator, cs *migrate.Changeset, schemaName, table string, group []postgresIndexRebuild, equivalent map[int]bool) (err error) {
	if _, err := tx.ExecContext(ctx, "SAVEPOINT "+postgresIndexProbeSavepoint); err != nil {
		return fmt.Errorf("index probe: %w", err)
	}
	defer func() {
		if _, rbErr := tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT "+postgresIndexProbeSavepoint); rbErr != nil && err == nil {
			err = fmt.Errorf("index probe: %w", rbErr)
			return
		}
		if _, relErr := tx.ExecContext(ctx, "RELEASE SAVEPOINT "+postgresIndexProbeSavepoint); relErr != nil && err == nil {
			err = fmt.Errorf("index probe: %w", relErr)
		}
	}()

	source := quotePostgresIdent(table)
	if schemaName != "" {
		source = quotePostgresIdent(schemaName) + "." + source
	}
	liveNames := make([]string, 0, len(group))
	for _, r := range group {
		liveNames = append(liveNames, cs.Changes[r.drop].OldValue)
	}
	liveDefs, err := postgresTableIndexDefinitions(ctx, tx, source, liveNames)
	if err != nil {
		return err
	}
	if len(liveDefs) == 0 {
		return nil
	}

	// LIKE copies column names, types, and collations; an empty copy makes
	// index creation instant regardless of the live table's size.
	probeTable, err := createProbeTable(ctx, tx, source)
	if err != nil {
		return err
	}

	probedCandidates := make(map[string]postgresIndexRebuild, len(group))
	for n, r := range group {
		if _, ok := liveDefs[cs.Changes[r.drop].OldValue]; !ok {
			continue
		}

		probeName := fmt.Sprintf("%s_%d", probeTable, n)
		probe := cs.Changes[r.add]
		probe.Schema = "pg_temp"
		probe.Model = probeTable
		probe.NewValue = probeName
		createSQL := gen.AddIndexSQL(probe)

		if _, err := tx.ExecContext(ctx, "SAVEPOINT "+postgresIndexProbeOne); err != nil {
			return fmt.Errorf("index probe: %w", err)
		}
		_, createErr := tx.ExecContext(ctx, createSQL)
		if probeAccessError(createErr) {
			return fmt.Errorf("probe index on %s: %w", source, createErr)
		}
		if createErr != nil {
			if _, rbErr := tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT "+postgresIndexProbeOne); rbErr != nil {
				return fmt.Errorf("index probe: %w", rbErr)
			}
		} else {
			probedCandidates[probeName] = r
		}
		if _, relErr := tx.ExecContext(ctx, "RELEASE SAVEPOINT "+postgresIndexProbeOne); relErr != nil {
			return fmt.Errorf("index probe: %w", relErr)
		}
	}
	if len(probedCandidates) == 0 {
		return nil
	}
	probedDefs, err := postgresTableIndexDefinitions(ctx, tx, "pg_temp."+quotePostgresIdent(probeTable), nil)
	if err != nil {
		return err
	}
	for probeName, r := range probedCandidates {
		if probed, ok := probedDefs[probeName]; ok && probed == liveDefs[cs.Changes[r.drop].OldValue] {
			equivalent[r.drop] = true
			equivalent[r.add] = true
		}
	}
	return nil
}

// postgresTableIndexDefinitions returns pg_get_indexdef for indexes on a table
// without the "CREATE ... INDEX name ON table" prefix, keeping UNIQUE, the
// access method, columns, options, and predicate.
func postgresTableIndexDefinitions(ctx context.Context, tx *sql.Tx, qualifiedTable string, names []string) (map[string]string, error) {
	var (
		rows *sql.Rows
		err  error
	)
	if len(names) > 0 {
		rows, err = tx.QueryContext(ctx, `
SELECT c.relname, ix.indisunique, pg_catalog.pg_get_indexdef(ix.indexrelid)
FROM pg_catalog.pg_index ix
JOIN pg_catalog.pg_class c ON c.oid = ix.indexrelid
WHERE ix.indrelid = pg_catalog.to_regclass($1)
  AND c.relname = ANY($2::text[])`, qualifiedTable, postgresTextArray(names))
	} else {
		rows, err = tx.QueryContext(ctx, `
SELECT c.relname, ix.indisunique, pg_catalog.pg_get_indexdef(ix.indexrelid)
FROM pg_catalog.pg_index ix
JOIN pg_catalog.pg_class c ON c.oid = ix.indexrelid
WHERE ix.indrelid = pg_catalog.to_regclass($1)`, qualifiedTable)
	}
	if err != nil {
		return nil, fmt.Errorf("index probe: read %s: %w", qualifiedTable, err)
	}
	defer rows.Close()

	defs := make(map[string]string, len(names))
	for rows.Next() {
		var name, def string
		var unique bool
		if err := rows.Scan(&name, &unique, &def); err != nil {
			return nil, fmt.Errorf("index probe: read %s: %w", qualifiedTable, err)
		}
		// A quoted table or index name may itself contain ON or USING.
		using := -1
		if err := pgsql.Scan(def, func(t pgsql.Token) error {
			if using < 0 && t.Text == "USING" {
				using = t.Start
			}
			return nil
		}); err != nil {
			return nil, fmt.Errorf("parse index %s.%s: %w", qualifiedTable, name, err)
		}
		if using >= 0 {
			defs[name] = fmt.Sprintf("unique=%t %s", unique, def[using:])
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("index probe: read %s: %w", qualifiedTable, err)
	}
	return defs, nil
}

// postgresIndexRebuildCandidates finds DropIndex/AddIndex pairs for the same
// index on a table whose existing columns are left alone by the changeset.
func postgresIndexRebuildCandidates(cs *migrate.Changeset, target *ir.Schema) []postgresIndexRebuild {
	if cs == nil {
		return nil
	}
	unsafe := postgresIndexProbeUnsafeTables(cs, target)
	var out []postgresIndexRebuild
	for i := 0; i+1 < len(cs.Changes); i++ {
		drop, add := cs.Changes[i], cs.Changes[i+1]
		if drop.Type != migrate.DropIndex || add.Type != migrate.AddIndex {
			continue
		}
		if drop.Model != add.Model || drop.Schema != add.Schema || drop.OldValue == "" {
			continue
		}
		name := add.NewValue
		if name == "" {
			name = migrate.DefaultIndexNameFor("postgresql", add.Model, strings.Split(add.Details["fields"], ","), add.Details["unique"] == "true")
		}
		if name != drop.OldValue || unsafe[postgresTableKey(add.Schema, add.Model)] {
			continue
		}
		out = append(out, postgresIndexRebuild{drop: i, add: i + 1})
		i++
	}
	return out
}

// postgresIndexProbeUnsafeTables lists tables whose existing columns change in this
// push. Probing them against the current columns could hide a rebuild the new
// column definitions require.
func postgresIndexProbeUnsafeTables(cs *migrate.Changeset, target *ir.Schema) map[string]bool {
	unsafe := make(map[string]bool)
	changedEnums := make(map[string]bool)
	for _, c := range cs.Changes {
		switch c.Type {
		case migrate.AlterType, migrate.DropColumn, migrate.RenameColumn,
			migrate.SetTableSchema, migrate.RenameTable, migrate.DropTable, migrate.CreateTable:
			unsafe[postgresTableKey(c.Schema, c.Model)] = true
		case migrate.AlterEnum, migrate.RenameEnum, migrate.DropEnum, migrate.CreateEnum:
			for _, name := range []string{c.Model, c.OldValue, c.NewValue} {
				if name != "" {
					changedEnums[name] = true
				}
			}
		}
	}
	if len(changedEnums) > 0 && target != nil {
		for _, m := range target.Models {
			for _, f := range m.Fields {
				if f.Type == ir.FieldKindEnum && changedEnums[f.EnumType] {
					unsafe[postgresTableKey(m.Schema, m.TableName())] = true
					break
				}
			}
		}
	}
	return unsafe
}

func quotePostgresIdent(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

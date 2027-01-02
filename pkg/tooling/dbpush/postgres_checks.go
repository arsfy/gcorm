package dbpush

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/arsfy/gcorm/pkg/schema/ir"
)

func loadPostgresChecks(ctx context.Context, db sqlRunner, schemas []string, catalog *postgresCatalog) error {
	rows, err := db.QueryContext(ctx, `
SELECT ns.nspname,t.relname,c.conname,pg_catalog.pg_get_expr(c.conbin,c.conrelid),
 CASE WHEN NOT c.convalidated THEN 'NOT VALID'
      WHEN NOT c.conislocal OR c.coninhcount>0 OR c.conparentid<>0 THEN 'inherited'
      WHEN c.connoinherit THEN 'NO INHERIT'
      ELSE '' END,
 CASE WHEN NOT c.convalidated OR NOT c.conislocal OR c.coninhcount>0 OR c.conparentid<>0 OR c.connoinherit
      THEN ARRAY(SELECT a.attname FROM pg_catalog.pg_attribute a
                 WHERE a.attrelid=c.conrelid AND a.attnum=ANY(c.conkey))::text
      ELSE '' END
FROM pg_catalog.pg_constraint c
JOIN pg_catalog.pg_class t ON c.conrelid=t.oid
JOIN pg_catalog.pg_namespace ns ON t.relnamespace=ns.oid
WHERE c.contype='c' AND ns.nspname=ANY($1::text[]) AND NOT t.relispartition
ORDER BY ns.nspname,t.relname,c.conname`, postgresTextArray(schemas))
	if err != nil {
		return fmt.Errorf("load PostgreSQL checks: %w", err)
	}
	defer rows.Close()
	type probe struct {
		table  string
		live   map[string]*ir.Check
		target map[string]string
	}
	var probes []*probe
	for rows.Next() {
		var ns, name, columns string
		c := new(ir.Check)
		if err := rows.Scan(&ns, &name, &c.Name, &c.Expression, &c.Unsupported, &columns); err != nil {
			return err
		}
		m := catalog.model(ns, name)
		if m == nil {
			continue
		}
		c.DependentColumns = parsePostgresTextArray(columns)
		m.Checks = append(m.Checks, c)
		target := catalog.target(ns, name)
		if target == nil || c.Unsupported != "" {
			continue
		}
		for _, want := range target.Checks {
			if want.Name != c.Name || want.Expression == c.Expression {
				continue
			}
			table := quotePostgresIdent(ns) + "." + quotePostgresIdent(name)
			if len(probes) == 0 || probes[len(probes)-1].table != table {
				probes = append(probes, &probe{table: table, live: map[string]*ir.Check{}, target: map[string]string{}})
			}
			p := probes[len(probes)-1]
			p.live[c.Name] = c
			p.target[c.Name] = want.Expression
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(probes) == 0 {
		return nil
	}

	// Compare PostgreSQL's own deparse of both expressions on equal column
	// types. Probe only differences and batch all candidates for a table.
	tx, ok := db.(*sql.Tx)
	if !ok {
		return fmt.Errorf("CHECK comparison requires a transaction")
	}
	for _, p := range probes {
		if err := probeChecks(ctx, tx, p.table, p.live, p.target); err != nil {
			return err
		}
	}
	return nil
}

func probeChecks(ctx context.Context, tx sqlRunner, table string, live map[string]*ir.Check, target map[string]string) (err error) {
	if _, err = tx.ExecContext(ctx, "SAVEPOINT gco_check_probe"); err != nil {
		return err
	}
	defer func() {
		if _, e := tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT gco_check_probe"); e != nil && err == nil {
			err = e
		}
		if _, e := tx.ExecContext(ctx, "RELEASE SAVEPOINT gco_check_probe"); e != nil && err == nil {
			err = e
		}
	}()
	probe := newProbeTableName()
	ref := "pg_temp." + quotePostgresIdent(probe)
	// Fast path: create the temporary table with all candidate CHECKs in one
	// round trip. Fall back to per-constraint savepoints only if a candidate
	// fails (for example, referencing a column not added yet).
	var b strings.Builder
	b.WriteString("CREATE TEMP TABLE ")
	b.WriteString(quotePostgresIdent(probe))
	b.WriteString(" (LIKE ")
	b.WriteString(table)
	for name, expr := range target {
		fmt.Fprintf(&b, ", CONSTRAINT %s CHECK (%s)", quotePostgresIdent(name), expr)
	}
	b.WriteByte(')')
	if _, batchErr := tx.ExecContext(ctx, b.String()); batchErr != nil {
		if probeAccessError(batchErr) {
			return fmt.Errorf("create temporary probe table for %s: %w", table, batchErr)
		}
		// No siblings need probing. Leave the changed CHECK for review and
		// let the deferred rollback restore the transaction.
		if len(target) == 1 {
			var state interface{ SQLState() string }
			if errors.As(batchErr, &state) {
				code := state.SQLState()
				if code != "42P01" && (strings.HasPrefix(code, "42") || strings.HasPrefix(code, "22")) {
					return ctx.Err()
				}
			}
			return fmt.Errorf("probe CHECK on %s: %w", table, batchErr)
		}
		if _, err := tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT gco_check_probe"); err != nil {
			return err
		}
		probe, err = createProbeTable(ctx, tx, table)
		if err != nil {
			return err
		}
		ref = "pg_temp." + quotePostgresIdent(probe)
		for name, expr := range target {
			if _, err := tx.ExecContext(ctx, "SAVEPOINT gco_check_one"); err != nil {
				return err
			}
			// A changed check may need a new column. Keep that change for review
			// without losing the deparsed definitions of its siblings.
			stmt := fmt.Sprintf("ALTER TABLE %s ADD CONSTRAINT %s CHECK (%s)", ref, quotePostgresIdent(name), expr)
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				if probeAccessError(err) {
					return fmt.Errorf("probe CHECK %s on %s: %w", name, table, err)
				}
				if _, err := tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT gco_check_one"); err != nil {
					return err
				}
			}
			if _, err := tx.ExecContext(ctx, "RELEASE SAVEPOINT gco_check_one"); err != nil {
				return err
			}
		}
	}
	rows, err := tx.QueryContext(ctx, `SELECT conname,pg_catalog.pg_get_expr(conbin,conrelid)
 FROM pg_catalog.pg_constraint WHERE conrelid=pg_catalog.to_regclass($1) AND contype='c'`, ref)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var name, expr string
		if err := rows.Scan(&name, &expr); err != nil {
			return err
		}
		if c := live[name]; c != nil && expr == c.Expression {
			c.Expression = target[name]
		}
	}
	return rows.Err()
}

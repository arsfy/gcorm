package dbpush

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/arsfy/gcorm/pkg/schema/ir"
)

// pg_get_expr omits the schema for visible functions. Only accept this
// spelling change when all visible overloads resolve in the same namespace.
// Compare the rest verbatim, including quotes and whitespace in literals.
func (c *postgresCatalog) sameFunctionDefault(actual, desired string) bool {
	name, _, ok := strings.Cut(actual, "(")
	if !ok {
		return false
	}
	ns := c.visibleFunctions[name]
	if ns == "" {
		return false
	}
	if desired == ns+"."+actual {
		return true
	}
	// An explicitly quoted lower-case identifier has the same meaning.
	// Never unquote a name PostgreSQL itself chose to quote.
	head, args, ok := strings.Cut(desired, "(")
	if !ok || args != actual[len(name)+1:] {
		return false
	}
	for _, prefix := range []string{ns, quotedDefaultIdent(ns)} {
		if fn, ok := strings.CutPrefix(head, prefix+"."); ok && (fn == name || fn == quotedDefaultIdent(name)) {
			return true
		}
	}
	return head == quotedDefaultIdent(name)
}

func quotedDefaultIdent(s string) string {
	if strings.HasPrefix(s, `"`) {
		return s
	}
	return quotePostgresIdent(s)
}

// defaultProbe compares defaults using PostgreSQL's deparser so casts and
// schema qualification do not cause repeated ALTER DEFAULT statements.
type defaultProbe struct {
	table           string
	field, target   *ir.Field
	actual, desired string
}

// A not-yet-created function or column type can invalidate a whole batch.
// Bisect only failed batches so unaffected siblings still compare correctly.
func compareDefaultProbes(ctx context.Context, db sqlRunner, probes []defaultProbe) error {
	tx, ok := db.(*sql.Tx)
	if !ok {
		return fmt.Errorf("function default comparison requires a transaction")
	}
	matched, err := probeTableDefaults(ctx, tx, probes)
	if err != nil || matched || len(probes) == 1 {
		return err
	}
	mid := len(probes) / 2
	if err := compareDefaultProbes(ctx, db, probes[:mid]); err != nil {
		return err
	}
	return compareDefaultProbes(ctx, db, probes[mid:])
}

func probeTableDefaults(ctx context.Context, tx *sql.Tx, probes []defaultProbe) (parsed bool, err error) {
	if _, err = tx.ExecContext(ctx, "SAVEPOINT gco_default_probe"); err != nil {
		return false, err
	}
	defer func() {
		if _, e := tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT gco_default_probe"); e != nil && err == nil {
			err = e
		}
		if _, e := tx.ExecContext(ctx, "RELEASE SAVEPOINT gco_default_probe"); e != nil && err == nil {
			err = e
		}
	}()
	table := probes[0].table
	name, err := createProbeTable(ctx, tx, table)
	if err != nil {
		return false, err
	}
	ref := "pg_temp." + quotePostgresIdent(name)
	var b strings.Builder
	b.WriteString("ALTER TABLE " + ref)
	byColumn := make(map[string]defaultProbe, len(probes))
	for i, p := range probes {
		if i != 0 {
			b.WriteString(",")
		}
		byColumn[p.field.DBName] = p
		b.WriteString(" ALTER COLUMN " + quotePostgresIdent(p.field.DBName) + " SET DEFAULT (" + p.desired + ")")
	}
	// Prepare exactly one statement, even for a raw dbgenerated expression.
	stmt, err := tx.PrepareContext(ctx, b.String())
	if err == nil {
		defer stmt.Close()
		_, err = stmt.ExecContext(ctx)
	}
	if err != nil {
		if probeAccessError(err) || ctx.Err() != nil {
			return false, fmt.Errorf("probe defaults on %s: %w", table, err)
		}
		return false, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT a.attname, pg_catalog.pg_get_expr(d.adbin,d.adrelid)
 FROM pg_catalog.pg_attrdef d JOIN pg_catalog.pg_attribute a ON a.attrelid=d.adrelid AND a.attnum=d.adnum
 WHERE d.adrelid=pg_catalog.to_regclass($1)`, ref)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var col, expr string
		if err := rows.Scan(&col, &expr); err != nil {
			return false, err
		}
		if p, ok := byColumn[col]; ok && p.actual == expr {
			adoptDbGeneratedDefault(p.field, p.target)
		}
	}
	return true, rows.Err()
}

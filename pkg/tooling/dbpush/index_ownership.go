package dbpush

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/arsfy/gcorm/pkg/schema/ir"
)

const indexRegistry = "__gco_unmanaged_indexes"

// Remember the last successful handoff so removing a model cannot silently
// drop its protected indexes. Scope updates to tables in this push only.
func loadIndexRegistry(ctx context.Context, db sqlRunner, c *postgresCatalog) error {
	rows, err := db.QueryContext(ctx, "SELECT ns,tbl,idx FROM "+quotePostgresIdent(c.defaultSchema)+"."+indexRegistry+" ORDER BY ns,tbl,idx")
	if err != nil {
		return fmt.Errorf("load external index ownership: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var ns, tbl, idx string
		if err := rows.Scan(&ns, &tbl, &idx); err != nil {
			return err
		}
		if m := c.model(ns, tbl); m != nil {
			m.UnmanagedIndexes = append(m.UnmanagedIndexes, idx)
		}
	}
	return rows.Err()
}

func saveIndexRegistry(ctx context.Context, tx *sql.Tx, old, target *ir.Schema, schema string) error {
	table := quotePostgresIdent(schema) + "." + indexRegistry
	if _, err := tx.ExecContext(ctx, "CREATE TABLE IF NOT EXISTS "+table+" (ns TEXT NOT NULL,tbl TEXT NOT NULL,idx TEXT NOT NULL,PRIMARY KEY(ns,tbl,idx))"); err != nil {
		return err
	}
	for _, s := range []*ir.Schema{old, target} {
		for _, m := range s.Models {
			if len(m.UnmanagedIndexes) == 0 {
				continue
			}
			ns := m.Schema
			if ns == "" {
				ns = schema
			}
			if _, err := tx.ExecContext(ctx, "DELETE FROM "+table+" WHERE ns=$1 AND tbl=$2", ns, m.TableName()); err != nil {
				return err
			}
			if s == target {
				if _, err := tx.ExecContext(ctx, "INSERT INTO "+table+" SELECT $1,$2,unnest($3::text[])", ns, m.TableName(), postgresTextArray(m.UnmanagedIndexes)); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

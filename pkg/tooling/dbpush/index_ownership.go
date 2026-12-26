package dbpush

import (
	"context"
	"database/sql"
	"fmt"
	"slices"

	"github.com/arsfy/gcorm/internal/sqlname"
	"github.com/arsfy/gcorm/pkg/tooling/migrate"
)

const indexRegistry = sqlname.IndexRegistry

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

func resolvedIndexOwnership(cs *migrate.Changeset, namespace string) []migrate.IndexOwnershipChange {
	actions := slices.Clone(cs.IndexOwnership)
	for i := range actions {
		if actions[i].Schema == "" {
			actions[i].Schema = namespace
		}
	}
	return actions
}

func saveIndexRegistry(ctx context.Context, tx *sql.Tx, changes []migrate.IndexOwnershipChange, schema string) error {
	table := quotePostgresIdent(schema) + "." + indexRegistry
	if _, err := tx.ExecContext(ctx, "CREATE TABLE IF NOT EXISTS "+table+" (ns TEXT NOT NULL,tbl TEXT NOT NULL,idx TEXT NOT NULL,PRIMARY KEY(ns,tbl,idx))"); err != nil {
		return err
	}
	for _, change := range changes {
		stmt := "DELETE FROM " + table + " WHERE ns=$1 AND tbl=$2 AND idx=$3"
		if change.Protected {
			stmt = "INSERT INTO " + table + " (ns,tbl,idx) VALUES ($1,$2,$3) ON CONFLICT DO NOTHING"
		}
		if _, err := tx.ExecContext(ctx, stmt, change.Schema, change.Table, change.Index); err != nil {
			return fmt.Errorf("index ownership %s: %w", change, err)
		}
	}
	return nil
}

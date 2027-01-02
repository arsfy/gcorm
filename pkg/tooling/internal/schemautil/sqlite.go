package schemautil

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

type sqliteRunner interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// ValidSQLiteViews snapshots usable views before a schema change. An already
// broken view must not prevent an unrelated migration from running.
func ValidSQLiteViews(ctx context.Context, tx sqliteRunner) ([]string, error) {
	rows, err := tx.QueryContext(ctx, "SELECT name FROM main.sqlite_schema WHERE type = 'view' ORDER BY name")
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	var valid []string
	for _, name := range names {
		if err := prepareSQLiteView(ctx, tx, name); err == nil {
			valid = append(valid, name)
		} else if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	return valid, nil
}

func prepareSQLiteView(ctx context.Context, tx sqliteRunner, name string) error {
	quoted := `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
	rows, err := tx.QueryContext(ctx, "SELECT * FROM main."+quoted+" LIMIT 0")
	if err != nil {
		return err
	}
	return rows.Close()
}

// CheckSQLiteViews rejects new invalidations before committing the change.
func CheckSQLiteViews(ctx context.Context, tx sqliteRunner, views []string) error {
	for _, view := range views {
		if err := prepareSQLiteView(ctx, tx, view); err != nil {
			return fmt.Errorf("SQLite schema change would break view %q: %w", view, err)
		}
	}
	return nil
}

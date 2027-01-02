package migrate

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/arsfy/gcorm/pkg/schema/ir"
	"github.com/arsfy/gcorm/pkg/tooling/internal/schemautil"
)

// A standalone SQLite script cannot execute DDL stored in sqlite_schema.
// Fail before dropping the table unless the runner can replay those indexes.
const sqliteIndexGuardCheck = `INSERT OR ROLLBACK INTO temp."__gco_external_indexes" SELECT NULL FROM temp."__gco_external_indexes" LIMIT 1`

func sqliteIndexGuard(table string, models ...*ir.Model) string {
	var managed []string
	for _, m := range models {
		if m == nil {
			continue
		}
		// Include both snapshots: a removed index must stay removed, and
		// an index created by the new schema must not be replayed twice.
		for _, idx := range m.Indexes {
			managed = append(managed, quoteSQLString(effectiveIndexName("sqlite", m, idx)))
		}
		for _, u := range m.UniqueConstraints {
			if u.Name != "" {
				managed = append(managed, quoteSQLString(u.Name))
			}
		}
	}
	filter := ""
	if len(managed) != 0 {
		filter = " AND name COLLATE NOCASE NOT IN (" + strings.Join(managed, ", ") + ")"
	}
	return `CREATE TEMP TABLE "__gco_external_indexes" (ddl TEXT NOT NULL);
INSERT INTO temp."__gco_external_indexes" SELECT sql FROM main.sqlite_schema
WHERE type = 'index' AND sql IS NOT NULL AND tbl_name = ` + quoteSQLString(table) + " COLLATE NOCASE" + filter + ";\n" +
		sqliteIndexGuardCheck + `;
DROP TABLE temp."__gco_external_indexes";
`
}

// The caller has recognized the generated rebuild envelope and owns COMMIT.
// Snapshot under BEGIN IMMEDIATE and verify dependencies before writing history.
func execSQLiteRebuild(ctx context.Context, conn *sql.Conn, stmts []string) error {
	if err := execMigrationStatements(ctx, conn, stmts[:3]); err != nil {
		return err
	}
	views, err := schemautil.ValidSQLiteViews(ctx, conn)
	if err != nil {
		return err
	}
	// Older scripts have no ownership list. Refuse an ambiguous loss rather
	// than silently dropping an index or resurrecting an intentional drop.
	var legacy []string
	if !slices.Contains(stmts, sqliteIndexGuardCheck) {
		legacy, err = legacyRebuildIndexes(ctx, conn, stmts)
		if err != nil {
			return err
		}
	}
	var indexes []string
	start := 3
	for i := start; i < len(stmts); i++ {
		if stmts[i] != sqliteIndexGuardCheck {
			continue
		}
		if err := execMigrationStatements(ctx, conn, stmts[start:i]); err != nil {
			return err
		}
		ddl, err := sqliteExternalIndexes(ctx, conn)
		if err != nil {
			return err
		}
		indexes = append(indexes, ddl...)
		start = i + 1
	}
	if err := execMigrationStatements(ctx, conn, stmts[start:]); err != nil {
		return err
	}
	if err := execMigrationStatements(ctx, conn, indexes); err != nil {
		return fmt.Errorf("restore external SQLite index: %w", err)
	}
	for _, name := range legacy {
		var exists bool
		if err := conn.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM main.sqlite_schema WHERE type='index' AND name=? COLLATE NOCASE)", name).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return fmt.Errorf("legacy SQLite rebuild would drop index %q; regenerate the pending migration or explicitly drop the index before rebuilding", name)
		}
	}
	return schemautil.CheckSQLiteViews(ctx, conn, views)
}

var sqliteIndexPrefix = regexp.MustCompile(`(?i)^\s*CREATE\s+(UNIQUE\s+)?INDEX\s+`)

func sqliteExternalIndexes(ctx context.Context, conn *sql.Conn) ([]string, error) {
	rows, err := conn.QueryContext(ctx, `SELECT ddl FROM temp."__gco_external_indexes"`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ddl []string
	for rows.Next() {
		var stmt string
		if err := rows.Scan(&stmt); err != nil {
			return nil, err
		}
		if !sqliteIndexPrefix.MatchString(stmt) ||
			len(splitSQLStatements(stmt, "sqlite")) != 1 {
			return nil, fmt.Errorf("cannot safely replay SQLite index %q", truncateSQL(stmt))
		}
		ddl = append(ddl, stmt)
	}
	return ddl, rows.Err()
}

func legacyRebuildIndexes(ctx context.Context, conn *sql.Conn, stmts []string) ([]string, error) {
	rows, err := conn.QueryContext(ctx, "SELECT tbl_name,name FROM main.sqlite_schema WHERE type='index' AND sql IS NOT NULL")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	renames := make(map[string]bool)
	for _, stmt := range stmts {
		if strings.HasPrefix(stmt, `ALTER TABLE "__gco_new_`) {
			renames[stmt] = true
		}
	}
	g := DDLGenerator{Dialect: "sqlite"}
	var names []string
	for rows.Next() {
		var table, name string
		if err := rows.Scan(&table, &name); err != nil {
			return nil, err
		}
		if renames["ALTER TABLE "+g.quoteID("__gco_new_"+table)+" RENAME TO "+g.quoteID(table)] {
			names = append(names, name)
		}
	}
	return names, rows.Err()
}

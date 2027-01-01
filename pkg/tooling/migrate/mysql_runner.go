package migrate

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

func applyMySQLScript(ctx context.Context, conn *sql.Conn, script string) error {
	s := sqlSplitter{script: script, mysql: true}
	// Only a backslash can change the boundary of a quoted token. Read
	// the actual session mode, including any changes made by the script.
	checkMode := strings.Contains(script, "\\")
	refresh := true
	for {
		if checkMode && refresh {
			var mode string
			if err := conn.QueryRowContext(ctx, "SELECT @@SESSION.sql_mode").Scan(&mode); err != nil {
				return fmt.Errorf("read MySQL sql_mode: %w", err)
			}
			s.noBackslash = strings.Contains(mode, "NO_BACKSLASH_ESCAPES")
			s.ansiQuotes = strings.Contains(mode, "ANSI_QUOTES")
		}
		stmt := s.next()
		if stmt == "" {
			break
		}
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("exec %q: %w", truncateSQL(stmt), err)
		}
		if checkMode {
			end := 0
			for end < len(stmt) && sqlWordByte(stmt[end]) {
				end++
			}
			switch strings.ToUpper(stmt[:end]) {
			case "SET", "CALL", "EXECUTE":
				refresh = true
			default:
				refresh = strings.HasPrefix(stmt, "/*!")
			}
		}
	}
	// Without SESSION, SET TRANSACTION applies to the next transaction
	// and fails if a previous one is still open. Do not implicitly commit
	// a script that omitted COMMIT when enabling history writes.
	if _, err := conn.ExecContext(ctx, "SET TRANSACTION READ WRITE"); err != nil {
		return fmt.Errorf("verify MySQL migration ended its transaction: %w", err)
	}
	if _, err := conn.ExecContext(ctx, "SET SESSION autocommit = 1"); err != nil {
		return fmt.Errorf("enable MySQL migration history writes: %w", err)
	}
	return nil
}

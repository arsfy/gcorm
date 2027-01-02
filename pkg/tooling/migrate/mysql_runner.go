package migrate

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

func applyMySQLScript(ctx context.Context, conn *sql.Conn, script string, autocommit bool) error {
	s := sqlSplitter{script: script, mysql: true}
	// Track both ANSI_QUOTES and NO_BACKSLASH_ESCAPES, including mode
	// changes made by the script. Plain DML still avoids the mode query.
	checkMode := strings.ContainsAny(script, "\\\"")
	refresh := true
	var last string
	plainDML := autocommit
	var restoreMode bool
	for {
		if checkMode && refresh {
			var mode string
			if err := conn.QueryRowContext(ctx, "SELECT @@SESSION.sql_mode").Scan(&mode); err != nil {
				return fmt.Errorf("read MySQL sql_mode: %w", err)
			}
			s.noBackslash = strings.Contains(mode, "NO_BACKSLASH_ESCAPES")
			s.ansiQuotes = strings.Contains(mode, "ANSI_QUOTES")
		}
		stmt, ok := s.next()
		if !ok {
			break
		}
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("exec %q: %w", truncateSQL(stmt), err)
		}
		last = stmt
		end := 0
		for end < len(stmt) && sqlWordByte(stmt[end]) {
			end++
		}
		// Only SET, procedures, prepared statements and executable
		// comments can change session settings between statements.
		keyword := strings.ToUpper(stmt[:end])
		refresh = keyword == "SET" || keyword == "CALL" || keyword == "EXECUTE" ||
			strings.Contains(stmt, "/*!") || strings.Contains(stmt, ";")
		restoreMode = restoreMode || refresh
		switch keyword {
		case "INSERT", "UPDATE", "DELETE", "REPLACE":
		default:
			plainDML = false
		}
	}

	// A sequence of plain, individually autocommitted writes cannot
	// leave a transaction open. Avoid a server round trip on this path.
	if plainDML && !restoreMode {
		return nil
	}

	// A final COMMIT/ROLLBACK may automatically start an empty transaction
	// (AND CHAIN or completion_type=CHAIN). Only end that empty transaction.
	// For all other scripts, SET TRANSACTION without SESSION rejects an open
	// transaction before any change to autocommit can implicitly commit it.
	probe := "SET TRANSACTION READ WRITE"
	if mysqlEndsTransaction(last) {
		probe = "ROLLBACK AND NO CHAIN NO RELEASE"
	}
	if _, err := conn.ExecContext(ctx, probe); err != nil {
		return fmt.Errorf("verify MySQL migration ended its transaction: %w", err)
	}
	if restoreMode {
		mode := "SET SESSION autocommit = 1"
		if !autocommit {
			mode = "SET SESSION autocommit = 0"
		}
		if _, err := conn.ExecContext(ctx, mode); err != nil {
			return fmt.Errorf("restore MySQL autocommit: %w", err)
		}
	}
	return nil
}

func mysqlEndsTransaction(stmt string) bool {
	// A single COMMIT accepted by the server always ends the transaction.
	// ROLLBACK TO [SAVEPOINT] does not, so only accept full rollbacks.
	if sqlKeywordAt(stmt, 0, "COMMIT") {
		return !strings.Contains(stmt, ";")
	}
	if !sqlKeywordAt(stmt, 0, "ROLLBACK") {
		return false
	}
	words := strings.Fields(strings.ToUpper(stmt[len("ROLLBACK"):]))
	if len(words) > 0 && words[0] == "WORK" {
		words = words[1:]
	}
	switch strings.Join(words, " ") {
	case "", "AND CHAIN", "AND NO CHAIN", "NO RELEASE", "AND CHAIN NO RELEASE", "AND NO CHAIN NO RELEASE":
		return true
	}
	return false
}

package migrate

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/arsfy/gcorm/internal/pgsql"
	"github.com/arsfy/gcorm/pkg/tooling/internal/schemautil"
)

// Pin one PostgreSQL session across both enum and final transaction phases.
// The same lock serializes Push, concurrent Deploy calls and history reads.
func lockDeployment(ctx context.Context, db *sql.DB, namespace string) (*sql.Conn, func(), error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, nil, err
	}
	discard := func() { _ = conn.Raw(func(any) error { return driver.ErrBadConn }) }
	var previous string
	if err := conn.QueryRowContext(ctx, `SELECT pg_catalog.current_setting('search_path') FROM pg_catalog.pg_advisory_lock(2824262875)`).Scan(&previous); err != nil {
		discard()
		conn.Close()
		return nil, nil, fmt.Errorf("lock deployment: %w", err)
	}
	release := func() {
		defer conn.Close()
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if namespace != "" {
			if _, err := conn.ExecContext(cleanup, `SELECT pg_catalog.set_config('search_path',$1,false)`, previous); err != nil {
				discard()
				return
			}
		}
		var ok bool
		if err := conn.QueryRowContext(cleanup, "SELECT pg_catalog.pg_advisory_unlock(2824262875)").Scan(&ok); err != nil || !ok {
			discard()
		}
	}
	if namespace != "" {
		if err := schemautil.EnsurePostgresNamespace(ctx, conn, namespace); err != nil {
			release()
			return nil, nil, err
		}
		path := schemautil.PostgresSearchPath(namespace)
		if _, err := conn.ExecContext(ctx, `SELECT pg_catalog.set_config('search_path',$1,false)`, path); err != nil {
			release()
			return nil, nil, fmt.Errorf("set migration search_path: %w", err)
		}
	}
	return conn, release, nil
}

// postgresScript recognizes the generated phase boundary only as a top-level
// comment, never in a quoted function body or seed.
func postgresScript(src string) ([]string, int, error) {
	var statements []string
	start, commit := -1, 0
	first, second, _ := strings.Cut(requiresCommitStartComment, "\n")
	sawFirst, prelude := false, false
	finish := func(end int) {
		if start < 0 {
			return
		}
		statements = append(statements, strings.TrimSpace(src[start:end]))
		start = -1
	}
	err := pgsql.Scan(src, func(t pgsql.Token) error {
		if t.Comment {
			if start < 0 && len(statements) == 0 {
				if sawFirst && t.Text == second {
					prelude = true
				}
				sawFirst = t.Text == first
			}
			if prelude && start < 0 && t.Text == requiresCommitEndComment {
				commit = len(statements)
				prelude = false
			}
			return nil
		}
		if t.Text == ";" {
			finish(t.Start)
		} else if start < 0 {
			start = t.Start
		}
		return nil
	})
	if err != nil {
		return nil, 0, err
	}
	finish(len(src))
	return statements, commit, nil
}

// PostgreSQL requires concurrent index operations and VACUUM to run
// outside a transaction. An added enum value also needs a commit before use.
func postgresStandalone(s string) bool {
	if sqlKeywordAt(s, 0, "VACUUM") {
		return true
	}
	if !sqlKeywordAt(s, 0, "CREATE") && !sqlKeywordAt(s, 0, "DROP") &&
		!sqlKeywordAt(s, 0, "REINDEX") && !sqlKeywordAt(s, 0, "ALTER") && !sqlKeywordAt(s, 0, "DISCARD") {
		return false
	}
	var words [9]string
	n, depth := 0, 0
	// postgresScript already validated the lexical boundaries.
	_ = pgsql.Scan(s, func(t pgsql.Token) error {
		if t.Comment || n == len(words) {
			return nil
		}
		if t.Text == "(" {
			depth++
		} else if t.Text == ")" {
			depth--
		} else if depth == 0 {
			words[n] = strings.ToUpper(t.Text)
			n++
		}
		return nil
	})
	switch words[0] {
	case "DISCARD":
		return words[1] == "ALL"
	case "CREATE", "DROP":
		if words[1] == "DATABASE" || words[1] == "TABLESPACE" {
			return true
		}
		i := 1
		if words[i] == "UNIQUE" {
			i++
		}
		return words[i] == "INDEX" && words[i+1] == "CONCURRENTLY"
	case "REINDEX":
		return words[2] == "CONCURRENTLY" || words[1] == "DATABASE" || words[1] == "SYSTEM" || words[1] == "SCHEMA"
	case "ALTER":
		if words[1] == "SYSTEM" {
			return true
		}
		i := 3
		if words[i] == "." {
			i += 2
		}
		return words[1] == "TYPE" && words[i] == "ADD" && words[i+1] == "VALUE"
	}
	return false
}

func applyPostgresScript(ctx context.Context, conn *sql.Conn, script string, mark func(migrationRunner, string) error) error {
	statements, commit, err := postgresScript(script)
	if err != nil {
		return err
	}
	// DISCARD ALL executes pg_advisory_unlock_all() and resets search_path.
	// Reject it before committing even the first phase of a locked deploy.
	if mark != nil {
		for _, stmt := range statements {
			if sqlKeywordAt(stmt, 0, "DISCARD") && postgresStandalone(stmt) {
				return fmt.Errorf("DISCARD ALL would release the PostgreSQL migration lock")
			}
		}
	}
	exec := func(db migrationRunner, stmts []string) error {
		for i, s := range stmts {
			// Do not send an already-canceled operation to pgx. It can
			// invalidate a session we still need for ROLLBACK.
			if err := ctx.Err(); err != nil {
				return err
			}
			if _, err := db.ExecContext(ctx, s); err != nil {
				return fmt.Errorf("PostgreSQL statement %d: %w", i+1, err)
			}
		}
		return nil
	}
	// Leave hand-written transaction boundaries intact. Generated DO and
	// function bodies are single statements and never enter this branch.
	if scriptManagesOwnTx(statements) {
		// A script can commit before a cancellation destroys the locked session.
		if mark != nil {
			if err := mark(conn, "failed"); err != nil {
				return fmt.Errorf("mark PostgreSQL migration incomplete: %w", err)
			}
		}
		if err := exec(conn, statements); err != nil {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			if _, rollbackErr := conn.ExecContext(cleanup, "ROLLBACK"); rollbackErr != nil {
				_ = conn.Raw(func(any) error { return driver.ErrBadConn })
				return errors.Join(err, fmt.Errorf("rollback PostgreSQL script: %w", rollbackErr))
			}
			return err
		}
		if mark != nil {
			return mark(conn, "applied")
		}
		return nil
	}
	phase := func(stmts []string, status string) error {
		tx, err := conn.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if err := exec(tx, stmts); err != nil {
			return err
		}
		if mark != nil {
			if err := mark(tx, status); err != nil {
				return err
			}
		}
		return tx.Commit()
	}
	if commit > 0 {
		// Commit the retry barrier with the enum changes. A canceled pgx
		// connection may no longer be available for a later history write.
		if err := phase(statements[:commit], "failed"); err != nil {
			return err
		}
	}
	// Keep adjacent transactional statements atomic. Before any separate
	// commit, persist a retry barrier while still holding the session lock.
	start := commit
	for i := commit; i < len(statements); i++ {
		if !postgresStandalone(statements[i]) {
			continue
		}
		if start < i {
			if err := phase(statements[start:i], "failed"); err != nil {
				return err
			}
		} else if i == 0 && mark != nil {
			if err := mark(conn, "failed"); err != nil {
				return err
			}
		}
		if err := exec(conn, statements[i:i+1]); err != nil {
			return err
		}
		start = i + 1
	}
	if start > 0 && start == len(statements) {
		if mark != nil {
			return mark(conn, "applied")
		}
		return nil
	}
	err = phase(statements[start:], "applied")
	if err != nil && commit > 0 {
		return fmt.Errorf("%w; enum changes were already committed", err)
	}
	return err
}

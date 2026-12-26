package migrate

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"strings"
	"time"

	"github.com/arsfy/gcorm/internal/pgsql"
)

type migrationRunner interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// Pin one PostgreSQL session across both enum and final transaction phases.
// The same lock serializes Push, concurrent Deploy calls and history reads.
func lockDeployment(ctx context.Context, db *sql.DB) (*sql.Conn, func(), error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, nil, err
	}
	discard := func() { _ = conn.Raw(func(any) error { return driver.ErrBadConn }) }
	if _, err := conn.ExecContext(ctx, "SELECT pg_catalog.pg_advisory_lock(2824262875)"); err != nil {
		discard()
		conn.Close()
		return nil, nil, fmt.Errorf("lock deployment: %w", err)
	}
	release := func() {
		defer conn.Close()
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		var ok bool
		if err := conn.QueryRowContext(cleanup, "SELECT pg_catalog.pg_advisory_unlock(2824262875)").Scan(&ok); err != nil || !ok {
			discard()
		}
	}
	return conn, release, nil
}

// postgresScript recognizes the generated phase boundary only as a top-level
// comment, never in a quoted function body or seed.
func postgresScript(src string) ([]string, int, error) {
	var statements []string
	start, commit := -1, 0
	prelude := strings.HasPrefix(strings.TrimSpace(src), requiresCommitStartComment)
	finish := func(end int) {
		if start < 0 {
			return
		}
		statements = append(statements, strings.TrimSpace(src[start:end]))
		start = -1
	}
	err := pgsql.Scan(src, func(t pgsql.Token) error {
		if t.Comment {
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

func applyPostgresScript(ctx context.Context, conn *sql.Conn, script string, mark func(migrationRunner) error) error {
	statements, commit, err := postgresScript(script)
	if err != nil {
		return err
	}
	exec := func(db migrationRunner, stmts []string) error {
		for i, s := range stmts {
			if _, err := db.ExecContext(ctx, s); err != nil {
				return fmt.Errorf("PostgreSQL statement %d: %w", i+1, err)
			}
		}
		return nil
	}
	// Leave hand-written transaction boundaries intact. Generated DO and
	// function bodies are single statements and never enter this branch.
	if scriptManagesOwnTx("", statements) {
		if err := exec(conn, statements); err != nil {
			_, _ = conn.ExecContext(ctx, "ROLLBACK")
			return err
		}
		if mark != nil {
			return mark(conn)
		}
		return nil
	}
	phase := func(stmts []string, record bool) error {
		tx, err := conn.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if err := exec(tx, stmts); err != nil {
			return err
		}
		if record && mark != nil {
			if err := mark(tx); err != nil {
				return err
			}
		}
		return tx.Commit()
	}
	if commit > 0 {
		if err := phase(statements[:commit], false); err != nil {
			return err
		}
	}
	err = phase(statements[commit:], true)
	if err != nil && commit > 0 {
		return fmt.Errorf("%w; enum changes were already committed", err)
	}
	return err
}

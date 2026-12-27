package migrate

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"strings"
	"time"

	"github.com/arsfy/gcorm/internal/pgsql"
	"github.com/arsfy/gcorm/pkg/tooling/internal/schemautil"
)

type migrationRunner interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

type migrationSession struct {
	migrationRunner
	pg    *sql.Conn
	close func()
}

// Keep history operations on the same connection and in the same default
// namespace as the migration DDL, even if the source tree is no longer present.
func openMigrationSession(ctx context.Context, db *sql.DB, dialect string, locals []localMigration) (*migrationSession, error) {
	for _, m := range locals {
		if provider := schemaProvider(m.Manifest.SchemaSnapshot); provider != "" && provider != dialect {
			return nil, fmt.Errorf("migration %s targets %s, connection uses %s", m.ID, provider, dialect)
		}
	}
	s := &migrationSession{migrationRunner: db, close: func() {}}
	if dialect == "postgresql" {
		var ns string
		for i, m := range locals {
			name := schemautil.PostgresNamespace(m.Manifest.SchemaSnapshot)
			// An implicit namespace uses the connection's search_path and
			// cannot safely be replaced with a later explicit namespace.
			if i > 0 && ns != name {
				return nil, fmt.Errorf("migration %s changes the default PostgreSQL schema from %q to %q; move migration history explicitly", m.ID, ns, name)
			}
			ns = name
		}
		conn, release, err := lockDeployment(ctx, db, ns)
		if err != nil {
			return nil, err
		}
		s.migrationRunner, s.pg, s.close = conn, conn, release
	}
	if _, err := s.ExecContext(ctx, CreateMigrationsTable(dialect)); err != nil {
		s.close()
		return nil, fmt.Errorf("ensure __gco_migrations table: %w", err)
	}
	return s, nil
}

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
	if scriptManagesOwnTx(statements) {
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

package schemautil

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/arsfy/gcorm/pkg/schema/ir"
)

// PostgresNamespace is the default schema set by the project, if any.
func PostgresNamespace(schema *ir.Schema) string {
	if schema == nil || schema.Datasource == nil {
		return ""
	}
	ds := schema.Datasource
	if name := strings.TrimSpace(ds.Schema); name != "" {
		return name
	}
	if len(ds.Schemas) == 1 {
		return strings.TrimSpace(ds.Schemas[0])
	}
	return ""
}

// PostgresSearchPath treats the namespace as one identifier, including
// when its name contains a comma, a quote or mixed case.
func PostgresSearchPath(name string) string {
	path := `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
	if name != "public" {
		path += ", public"
	}
	return path
}

type namespaceRunner interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// EnsurePostgresNamespace runs under the project lock. PostgreSQL skips
// absent or inaccessible search_path entries, which could otherwise route
// unqualified statements to a different namespace.
func EnsurePostgresNamespace(ctx context.Context, db namespaceRunner, name string) error {
	if name == "" || len(name) > 63 || strings.IndexByte(name, 0) >= 0 {
		return fmt.Errorf("invalid postgresql schema %q", name)
	}
	var allowed bool
	err := db.QueryRowContext(ctx, `SELECT pg_catalog.has_schema_privilege(oid,'USAGE') FROM pg_catalog.pg_namespace WHERE nspname=$1`, name).Scan(&allowed)
	switch {
	case err == sql.ErrNoRows:
		if _, err := db.ExecContext(ctx, `CREATE SCHEMA IF NOT EXISTS "`+strings.ReplaceAll(name, `"`, `""`)+`"`); err != nil {
			return fmt.Errorf("create postgresql schema %q: %w", name, err)
		}
	case err != nil:
		return fmt.Errorf("check postgresql schema %q: %w", name, err)
	case !allowed:
		return fmt.Errorf("postgresql schema %q requires USAGE", name)
	}
	return nil
}

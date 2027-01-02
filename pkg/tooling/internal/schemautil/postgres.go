package schemautil

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/arsfy/gcorm/internal/sqlname"
	"github.com/arsfy/gcorm/pkg/schema/ir"
)

// PostgresURL maps the schema convenience option to pgx's search_path.
// A connection's explicit search_path takes precedence over the alias.
func PostgresURL(raw string) (*url.URL, error) {
	parsed, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("parse postgresql connection URL: invalid syntax")
	}
	if parsed.Scheme == "" {
		return parsed, nil
	}
	query, err := url.ParseQuery(parsed.RawQuery)
	if err != nil {
		return nil, fmt.Errorf("parse postgresql connection URL: invalid query options")
	}
	if schema := strings.TrimSpace(query.Get("schema")); schema != "" && strings.TrimSpace(query.Get("search_path")) == "" {
		query.Set("search_path", schema)
	}
	query.Del("schema")
	parsed.RawQuery = query.Encode()
	return parsed, nil
}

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

// ValidateImplicitPostgresNames checks provider-neutral schemas only when
// the command has selected its PostgreSQL default.
func ValidateImplicitPostgresNames(schema *ir.Schema) error {
	if schema == nil || schema.Datasource != nil && schema.Datasource.Provider != "" {
		return nil
	}
	// PostgreSQL clips identifiers at a UTF-8 boundary. Keep separate name
	// spaces for relations, types, overloaded routines and table-local objects.
	type key struct{ scope, namespace, owner, name string }
	seen := make(map[key]string)
	var errs []error
	check := func(kind, scope, ns, owner, name string) {
		if name == "" {
			return
		}
		if len(name) > sqlname.MaxIdentifierBytes {
			errs = append(errs, fmt.Errorf("%s name %q exceeds the PostgreSQL limit of %d bytes", kind, name, sqlname.MaxIdentifierBytes))
		}
		k := key{scope, ns, owner, sqlname.ClipUTF8(name, sqlname.MaxIdentifierBytes)}
		if prev, ok := seen[k]; ok {
			errs = append(errs, fmt.Errorf("PostgreSQL %s %q and %q collide as %q", kind, prev, name, k.name))
		}
		seen[k] = name
	}
	schemas := make(map[string]bool)
	namespace := func(name string) string {
		name = cmp.Or(name, PostgresNamespace(schema))
		if !schemas[name] {
			check("schema", "schema", "", "", name)
			schemas[name] = true
		}
		return name
	}
	ns := namespace("")
	if ds := schema.Datasource; ds != nil {
		namespace(ds.Schema)
		for _, n := range ds.Schemas {
			namespace(n)
		}
	}
	for _, e := range schema.Enums {
		name := cmp.Or(e.DBName, e.Name)
		check("enum", "type", ns, "", name)
		for _, v := range e.Values {
			check("enum label", "label", ns, name, cmp.Or(v.DBName, v.Name))
		}
	}
	for _, f := range schema.Functions {
		ns, name := namespace(f.Schema), cmp.Or(f.DBName, f.Name)
		check("function", "function", ns, f.InputTypes(), name)
		for _, param := range f.Parameters {
			check("parameter", "parameter", ns, name+"("+f.InputTypes()+")", param.Name)
		}
	}
	for _, m := range schema.Models {
		ns, table := namespace(m.Schema), m.TableName()
		check("table", "relation", ns, "", table)
		check("table row type", "type", ns, "", table)
		columns := make(map[string]string)
		for _, f := range m.ScalarFields() {
			col := cmp.Or(f.DBName, sqlname.SnakeCase(f.Name))
			check("column", "column", ns, table, col)
			columns[f.Name] = col
			if f.Identity != "" || f.Default != nil && f.Default.IsFunction && f.Default.FuncName == "autoincrement" {
				check("sequence", "relation", ns, "", postgresSequenceName(table, col))
			}
		}
		physical := func(fields []string) []string {
			out := make([]string, len(fields))
			for i, name := range fields {
				out[i] = cmp.Or(columns[name], name)
			}
			return out
		}
		for _, t := range m.Triggers {
			check("trigger", "trigger", ns, table, t.Name)
		}
		for _, idx := range m.Indexes {
			name := cmp.Or(idx.Name, sqlname.Index("postgresql", table, physical(idx.Fields), idx.IsUnique))
			check("index", "relation", ns, "", name)
		}
		for _, name := range m.UnmanagedIndexes {
			check("external index", "relation", ns, "", name)
		}
		key := func(kind, name string) {
			check(kind, "constraint", ns, table, name)
			check(kind+" index", "relation", ns, "", name)
		}
		if m.PrimaryKey != nil || m.PrimaryKeyName != "" {
			key("primary key", cmp.Or(m.PrimaryKeyName, sqlname.PrimaryKey(table)))
		}
		for _, u := range m.UniqueConstraints {
			key("unique constraint", cmp.Or(u.Name, sqlname.Index("postgresql", table, physical(u.Fields), true)))
		}
		for _, c := range m.Checks {
			check("check constraint", "constraint", ns, table, c.Name)
		}
		for _, r := range m.Relations {
			name := r.ConstraintName
			if name == "" && len(r.Fields) > 0 {
				name = sqlname.LimitIdentifier("fk_" + table + "_" + strings.Join(physical(r.Fields), "_"))
			}
			check("foreign key", "constraint", ns, table, name)
		}
	}
	return errors.Join(errs...)
}

// PostgreSQL balances the longer identifier first, reserving "_<column>_seq".
func postgresSequenceName(table, column string) string {
	a, b := len(table), len(column)
	for a+b > sqlname.MaxIdentifierBytes-len("__seq") {
		if a > b {
			a--
		} else {
			b--
		}
	}
	return sqlname.ClipUTF8(table, a) + "_" + sqlname.ClipUTF8(column, b) + "_seq"
}

// A blocking advisory lock holds a snapshot while waiting. If the lock
// owner builds an index concurrently, it can wait on that very snapshot.
// Use short try-lock statements and wait outside the transaction instead.
type PostgresLockWait struct {
	delay    time.Duration
	deadline time.Time
}

// Try expects the first result column to be the boolean lock result.
func (w *PostgresLockWait) Try(ctx context.Context, db namespaceRunner, query string, extra ...any) (bool, error) {
	var acquired bool
	err := db.QueryRowContext(ctx, query).Scan(append([]any{&acquired}, extra...)...)
	if err != nil || acquired || w.delay != 0 {
		return acquired, err
	}
	// pg_settings reports both limits in ms, including for SET ... = '1s'.
	var ms int64
	err = db.QueryRowContext(ctx, `SELECT COALESCE(min(NULLIF(setting::bigint,0)),0)
FROM pg_catalog.pg_settings WHERE name IN ('lock_timeout','statement_timeout')`).Scan(&ms)
	if ms > 0 {
		w.deadline = time.Now().Add(time.Duration(ms) * time.Millisecond)
	}
	w.delay = 10 * time.Millisecond
	return false, err
}

func (w *PostgresLockWait) Wait(ctx context.Context) error {
	delay := w.delay
	if !w.deadline.IsZero() {
		delay = min(delay, time.Until(w.deadline))
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(delay):
		if !w.deadline.IsZero() && !time.Now().Before(w.deadline) {
			return errors.New("PostgreSQL advisory lock timeout")
		}
		w.delay = min(w.delay*2, 100*time.Millisecond)
		return nil
	}
}

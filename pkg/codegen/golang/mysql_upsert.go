package golang

import (
	"slices"
	"strconv"
	"strings"

	"github.com/arsfy/gcorm/pkg/schema/ir"
)

// mysqlKeyLiterals lists the global keys accepted by a generated MySQL
// upsert. Use physical column names, matching ConflictColumns at runtime.
func mysqlKeyLiterals(m *ir.Model) string {
	var b strings.Builder
	b.WriteString("[][]string{")
	add := func(fields []string) {
		if len(fields) == 0 {
			return
		}
		cols := make([]string, 0, len(fields))
		for _, name := range fields {
			i := slices.IndexFunc(m.Fields, func(f *ir.Field) bool { return f.Name == name })
			if i < 0 {
				return
			}
			cols = append(cols, quoteMySQLIdent(columnName(m.Fields[i])))
		}
		slices.Sort(cols)
		if b.Len() > len("[][]string{") {
			b.WriteString(", ")
		}
		b.WriteByte('{')
		for i, col := range cols {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(strconv.Quote(col))
		}
		b.WriteByte('}')
	}
	if m.PrimaryKey != nil {
		add(m.PrimaryKey.Fields)
	}
	for _, f := range m.Fields {
		if f.IsUnique || (m.PrimaryKey == nil && f.IsID) {
			add([]string{f.Name})
		}
	}
	for _, key := range m.UniqueConstraints {
		add(key.Fields)
	}
	for _, idx := range m.Indexes {
		if globalUniqueIndex(idx) {
			add(idx.Fields)
		}
	}
	b.WriteByte('}')
	return b.String()
}

// Keep the locking protocol identical in the emitter and template paths.
const mysqlUpsertHelpers = `
// MySQL's ON DUPLICATE KEY UPDATE can select a different unique key. Lock
// the requested row and read the result in the same transaction instead.
func (c *Client) mysqlUpsert(ctx context.Context, table, columns, insert, update, predicate string, createArgs, updateArgs, keyArgs []any, dest ...any) error {
	var conflict error
	run := func(tx *Client) error {
		lookup := "SELECT " + columns + " FROM " + table + " WHERE " + predicate + " LIMIT 1 FOR UPDATE"
		read := func() error {
			return tx.executor.QueryRowContext(ctx, lookup, keyArgs...).Scan(dest...)
		}
		switch err := read(); {
		case errors.Is(err, sql.ErrNoRows):
			if conflict != nil {
				return c.dbError(conflict)
			}
			if _, err := tx.executor.ExecContext(ctx, insert, createArgs...); err != nil {
				// Concurrent first inserts may race for the same key.
				// Recheck only after rolling back our own transaction. Never
				// replay a caller's transaction or retry an ambiguous commit.
				if c.tx == nil && mysqlInsertConflict(err) {
					conflict = err
					return err
				}
				return c.dbError(err)
			}
		case err != nil:
			return c.dbError(err)
		case update == "":
			return nil
		default:
			q := "UPDATE " + table + " SET " + update + " WHERE " + predicate + " LIMIT 1"
			if _, err := tx.executor.ExecContext(ctx, q, append(updateArgs, keyArgs...)...); err != nil {
				return c.dbError(err)
			}
		}
		return c.dbError(read())
	}
	// Avoid taking gap locks for missing keys. Inside an existing Tx,
	// TxWithOptions uses a savepoint and preserves the caller's isolation.
	opts := &sql.TxOptions{Isolation: sql.LevelReadCommitted}
	err := c.TxWithOptions(ctx, opts, run)
	if conflict != nil && ctx.Err() == nil {
		return c.TxWithOptions(ctx, opts, run)
	}
	if conflict != nil {
		return c.dbError(conflict)
	}
	return err
}

// Read the driver's error number without requiring a MySQL dependency.
func mysqlInsertConflict(err error) bool {
	v := reflect.Indirect(reflect.ValueOf(err))
	if v.Kind() != reflect.Struct || v.Type().Name() != "MySQLError" {
		return false
	}
	n := v.FieldByName("Number")
	return n.CanUint() && (n.Uint() == 1062 || n.Uint() == 1213)
}

func mysqlCheckTarget(cols, target []string, values, args []any, keys [][]string) error {
	for i, col := range target {
		j := slices.Index(cols, col)
		if j < 0 {
			return fmt.Errorf("missing conflict column %s in create", col)
		}
		x, y := reflect.Indirect(reflect.ValueOf(values[j])), reflect.Indirect(reflect.ValueOf(args[i]))
		if !x.IsValid() || !y.IsValid() || !reflect.DeepEqual(x.Interface(), y.Interface()) {
			return fmt.Errorf("create must match the conflict key %s", col)
		}
	}
	slices.Sort(target)
	for _, key := range keys {
		if slices.Equal(target, key) {
			return nil
		}
	}
	return fmt.Errorf("expected a global unique key")
}
`

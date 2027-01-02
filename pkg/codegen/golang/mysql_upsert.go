package golang

import (
	"slices"
	"strconv"
	"strings"

	"github.com/arsfy/gcorm/pkg/schema/ir"
)

// upsertKeyLiterals lists the global keys accepted by a generated
// upsert. Use physical column names, before quoting at runtime.
func upsertKeyLiterals(m *ir.Model) string {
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
			cols = append(cols, columnName(m.Fields[i]))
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
const mysqlUpsertHelpers = mysqlAutoKeyHelper + mysqlUpsertStart + mysqlCheckZero + mysqlUpsertEnd

// checkUpsertTarget has already verified the predicate and non-null values.
// Public clauses can also carry strings or bytes that MySQL coerces to zero.
const mysqlAutoKeyHelper = `
func zeroAutoKey[W predicateType](where W, column string) (bool, error) {
	w := predicateData(where)
	if w.Field == "__AND__" {
		for _, sub := range w.Value.([]W) {
			if zero, err := zeroAutoKey(sub, column); err != nil || zero {
				return zero, err
			}
		}
	}
	if w.Field != column {
		return false, nil
	}
	v := reflect.Indirect(reflect.ValueOf(w.Value))
	switch v.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return v.Int() == 0, nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return v.Uint() == 0, nil
	}
	return false, fmt.Errorf("auto-increment conflict key %s requires an integer", column)
}
`

// MySQL's ON DUPLICATE KEY UPDATE can select a different unique key. Lock
// the requested row and read the result in the same transaction instead.
// A no-op UPDATE can leave the caller's snapshot stale.
// Keep the concrete transaction so variadic arguments stay on the stack.
const mysqlUpsertStart = `
var mysqlReadCommitted = &sql.TxOptions{Isolation: sql.LevelReadCommitted}

func (c *Client) mysqlUpsert(ctx context.Context, table, columns, insert, update, predicate string, createArgs, updateArgs, keyArgs []any, guard string, guardArgs []any, zeroAuto bool, affected *int64, dest ...any) (bool, error) {
	var skipped, retry bool
	var conflict error
	where := " WHERE " + predicate + " LIMIT 1"
	fromWhere := " FROM " + table + where
	var lockQ, updateQ string
	readQ := "SELECT " + columns + fromWhere
	var guardExecArgs, updateExecArgs []any

	if guard != "" {
		lockQ = "SELECT (" + guard + ") IS TRUE" + fromWhere + " FOR UPDATE"
		guardExecArgs = make([]any, len(guardArgs)+len(keyArgs))
		copy(guardExecArgs, guardArgs)
		copy(guardExecArgs[len(guardArgs):], keyArgs)
	} else if update != "" || affected != nil {
		lockQ = "SELECT 1" + fromWhere + " FOR UPDATE"
	}
	if update == "" || c.tx != nil {
		readQ += " FOR UPDATE"
	}
	if update != "" {
		updateQ = "UPDATE " + table + " SET " + update + where
		updateExecArgs = make([]any, len(updateArgs)+len(keyArgs))
		copy(updateExecArgs, updateArgs)
		copy(updateExecArgs[len(updateArgs):], keyArgs)
	}

	run := func(state *clientTx) error {
		exec := state.sqlTx
		observe := func(s string) string {
			if o, ok := c.executor.(*observedSQL); ok {
				o.fn(ctx, s)
			}
			return s
		}
		var result sql.Result
		var err error
		if guard != "" {
			var allowed bool
			err = exec.QueryRowContext(ctx, observe(lockQ), guardExecArgs...).Scan(&allowed)
			if err == nil && !allowed {
				skipped = true
				return nil
			}
		} else if update != "" || affected != nil {
			var one int
			err = exec.QueryRowContext(ctx, observe(lockQ), keyArgs...).Scan(&one)
		} else {
			err = exec.QueryRowContext(ctx, observe(readQ), keyArgs...).Scan(dest...)
		}
		switch {
		case errors.Is(err, sql.ErrNoRows):
			if conflict != nil {
				return c.dbError(conflict)
			}
`
const mysqlCheckZero = `			if zeroAuto {
				var literal bool
				if err := exec.QueryRowContext(ctx, observe("SELECT FIND_IN_SET('NO_AUTO_VALUE_ON_ZERO', @@SESSION.sql_mode) > 0")).Scan(&literal); err != nil {
					return c.dbError(err)
				}
				if !literal {
					return fmt.Errorf("auto-increment conflict key 0 requires NO_AUTO_VALUE_ON_ZERO for insert")
				}
			}
`
const mysqlUpsertEnd = `			if result, err = exec.ExecContext(ctx, observe(insert), createArgs...); err != nil {
				if c.tx == nil && !retry {
					switch mysqlErrorNumber(err) {
					case 1062:
						conflict = err
						fallthrough
					case 1213:
						retry = true
						return err
					}
				}
				return c.dbError(err)
			}
		case err != nil:
			return c.dbError(err)
		case update == "":
			return nil
		default:
			if result, err = exec.ExecContext(ctx, observe(updateQ), updateExecArgs...); err != nil {
				return c.dbError(err)
			}
		}
		if affected != nil {
			*affected, err = result.RowsAffected()
			return c.dbError(err)
		}
		return c.dbError(exec.QueryRowContext(ctx, observe(readQ), keyArgs...).Scan(dest...))
	}
	err := c.runTx(ctx, mysqlReadCommitted, run)
	if retry {
		if ctx.Err() != nil {
			return false, c.dbError(err)
		}
		err = c.runTx(ctx, mysqlReadCommitted, run)
	}
	return !skipped && err == nil, err
}
` + mysqlErrorNumberHelper

const mysqlErrorNumberHelper = `
func mysqlErrorNumber(err error) uint64 {
	for ; err != nil; err = errors.Unwrap(err) {
		if group, ok := err.(interface{ Unwrap() []error }); ok {
			for _, e := range group.Unwrap() {
				if n := mysqlErrorNumber(e); n != 0 {
					return n
				}
			}
		}
		v := reflect.Indirect(reflect.ValueOf(err))
		if v.Kind() == reflect.Struct && v.Type().Name() == "MySQLError" && v.Type().PkgPath() == "github.com/go-sql-driver/mysql" {
			return v.FieldByName("Number").Uint()
		}
	}
	return 0
}
`

package golang

// Emit shared types and helpers once in the query package, without adding a
// file for every schema or an extra dependency on the generator at runtime.
// Build the lexicographic predicate from the last key toward the first.
// Each equality gates the remaining suffix, keeping the predicate linear.
const sharedQueryTypes = `
func cursorAfter[W ~struct {
	Field, Operator string
	Value           any
}, O ~struct{ Field, Direction string }](order []O, values []any) (W, error) {
	var tail W
	if len(order) == 0 || len(order) != len(values) {
		return tail, fmt.Errorf("CursorAfter requires one value per order column")
	}
	for i := len(order) - 1; i >= 0; i-- {
		key := struct{ Field, Direction string }(order[i])
		v := reflect.Indirect(reflect.ValueOf(values[i]))
		null := !v.IsValid() || v.Kind() == reflect.Slice && v.IsNil()
		if v.Kind() == reflect.Struct && v.Type().PkgPath() == "database/sql" {
			valid := v.FieldByName("Valid")
			null = valid.Kind() == reflect.Bool && !valid.Bool()
		}
		if key.Field == "" || null {
			return W{}, fmt.Errorf("CursorAfter requires a field and non-null value at index %d", i)
		}
		op := ">"
		switch strings.ToUpper(key.Direction) {
		case "ASC":
		case "DESC":
			op = "<"
		default:
			return W{}, fmt.Errorf("invalid cursor direction %q", key.Direction)
		}
		cmp := W{key.Field, op, values[i]}
		if i < len(order)-1 {
			eq := W{key.Field, "=", values[i]}
			next := W{"__AND__", "", []W{eq, tail}}
			cmp = W{"__OR__", "", []W{cmp, next}}
		}
		tail = cmp
	}
	return tail, nil
}

func inValues[T any](values []T) []any {
	out := make([]any, len(values))
	for i, v := range values {
		out[i] = v
	}
	return out
}
`

// MySQL and SQLite clients build their []any snapshot directly with inValues.
// PostgreSQL clients keep large BigInt predicates typed for array binding.
const int64InThreshold = "128"

const int64QueryTypes = `
func inInt64(ids []int64) any {
	if len(ids) < ` + int64InThreshold + ` {
		return inValues(ids)
	}
	return append([]int64(nil), ids...)
}
`

const excludedType = `
// ExcludedColumn marks a SetExcluded assignment, never an arbitrary SQL fragment.
type ExcludedColumn string
`

const lockTypes = `
// LockPolicy controls what ForUpdate does when a matching row is locked.
type LockPolicy uint8

const (
	NoWait LockPolicy = iota + 1
	SkipLocked
)
`

// Shared by the direct emitter and the template fallback.
const rowLockType = `
type rowLock uint8
`

const lockExtensions = `
const (
	lockWait rowLock = iota + 1
	lockNoWait
	lockSkip
	lockInvalid
)

func (l rowLock) forUpdate(policy []query.LockPolicy) rowLock {
	if l == 0 {
		switch {
		case len(policy) == 0:
			return lockWait
		case len(policy) == 1 && policy[0] == query.NoWait:
			return lockNoWait
		case len(policy) == 1 && policy[0] == query.SkipLocked:
			return lockSkip
		}
	}
	return lockInvalid
}

func (c *Client) lockClause(lock rowLock, includes int) (string, error) {
	switch {
	case c.dialect != "postgresql" && c.dialect != "mysql":
		return "", fmt.Errorf("ForUpdate unsupported on %s", c.dialect)
	case c.tx == nil || c.tx.opts.ReadOnly:
		return "", fmt.Errorf("ForUpdate requires a writable transaction")
	case includes != 0:
		return "", fmt.Errorf("ForUpdate cannot be combined with Include")
	}
	switch lock {
	case lockWait:
		return " FOR UPDATE", nil
	case lockNoWait:
		return " FOR UPDATE NOWAIT", nil
	case lockSkip:
		return " FOR UPDATE SKIP LOCKED", nil
	}
	return "", fmt.Errorf("invalid or repeated ForUpdate policy")
}
`

const rawScanMethod = `
// RawScan lets scan consume the result directly on this client's executor.
// Rows are closed when scan returns. Do not retain them after the callback.
func (c *Client) RawScan(ctx context.Context, statement string, scan func(*sql.Rows) error, args ...any) (err error) {
	if scan == nil {
		return fmt.Errorf("RawScan requires a scan callback")
	}
	rows, err := c.executor.QueryContext(ctx, statement, args...)
	if err != nil {
		return c.dbError(err)
	}
	defer func() {
		if closeErr := rows.Close(); err == nil && closeErr != nil {
			err = c.dbError(closeErr)
		}
	}()
	if err := scan(rows); err != nil {
		return err
	}
	return c.dbError(rows.Err())
}
`

// All predicate layouts match. constantWhere returns 1 for true, -1
// for false and 0 for row-dependent predicates.
// Keep a single clause inline. Longer chains own a fresh slice so a builder
// can be reused after deriving another update from it.
const predicateExtensions = `
type updateList[T any] struct {
	one    [1]T
	many   []T
	single bool
}

func (l *updateList[T]) values() []T {
	if l.single {
		return l.one[:]
	}
	return l.many
}

func (l *updateList[T]) add(v []T) {
	if len(v) == 0 {
		return
	}
	prev := l.values()
	if len(prev) == 0 && len(v) == 1 {
		l.one[0], l.single = v[0], true
		return
	}
	l.many = make([]T, len(prev)+len(v))
	copy(l.many, prev)
	copy(l.many[len(prev):], v)
	l.single = false
}

type predicateData struct {
	Field    string
	Operator string
	Value    any
}

type predicateType interface {
	~struct {
		Field    string
		Operator string
		Value    any
	}
}

func constantWhere[W predicateType](clauses []W, or bool) int {
	result := 1
	if or {
		result = -1
	}
	for _, clause := range clauses {
		w := predicateData(clause)
		val := 0
		switch v := w.Value.(type) {
		case []W:
			val = constantWhere(v, w.Field == "__OR__")
		case W:
			val = -constantWhere([]W{v}, false)
		case []any, []int64:
			if reflect.ValueOf(v).Len() == 0 {
				if w.Operator == "IN" {
					val = -1
				} else if w.Operator == "NOT IN" {
					val = 1
				}
			}
		}
		if or && val == 1 || !or && val == -1 {
			return val
		}
		if val == 0 {
			result = 0
		}
	}
	return result
}

func execMany[W predicateType](ctx context.Context, c *Client, op string, b *strings.Builder, wheres []W, idx int, args []any, quote func(*Client, string) (string, error), encode func(*Client, string, any) any) (int64, error) {
	if len(wheres) == 1 && predicateData(wheres[0]) == (predicateData{Operator: "ALL"}) {
		return c.execRowsAffected(ctx, op, b.String(), args)
	}
	if len(wheres) == 1 && predicateData(wheres[0]) == (predicateData{}) || constantWhere(wheres, false) == 1 {
		return 0, fmt.Errorf("%s: missing WHERE clause, use AllowAll() to write all rows", op)
	}
	if err := appendWheres(b, c, " WHERE ", wheres, &idx, &args, quote, encode); err != nil {
		return 0, fmt.Errorf("%s: %w", op, err)
	}
	return c.execRowsAffected(ctx, op, b.String(), args)
}

func appendWheres[W predicateType](b *strings.Builder, c *Client, prefix string, wheres []W, idx *int, args *[]any, quote func(*Client, string) (string, error), encode func(*Client, string, any) any) error {
	for _, w := range wheres {
		b.WriteString(prefix)
		prefix = " AND "
		if err := appendPredicate(b, c, w, idx, args, quote, encode, false); err != nil {
			return err
		}
	}
	return nil
}

func appendPredicate[W predicateType](b *strings.Builder, c *Client, clause W, argIdx *int, args *[]any, quote func(*Client, string) (string, error), encode func(*Client, string, any) any, guard bool) error {
	w := predicateData(clause)
	switch w.Field {
	case "__AND__", "__OR__":
		subs, ok := w.Value.([]W)
		if !ok || (guard && len(subs) == 0) {
			return fmt.Errorf("invalid %s predicate", w.Field)
		}
		if len(subs) == 0 {
			if w.Field == "__OR__" {
				b.WriteString("1 = 0")
			} else {
				b.WriteString("1 = 1")
			}
			return nil
		}
		sep := " AND "
		if w.Field == "__OR__" {
			sep = " OR "
		}
		b.WriteByte('(')
		for i, sub := range subs {
			if i != 0 {
				b.WriteString(sep)
			}
			if err := appendPredicate(b, c, sub, argIdx, args, quote, encode, guard); err != nil {
				return err
			}
		}
		b.WriteByte(')')
		return nil
	case "__NOT__":
		sub, ok := w.Value.(W)
		if !ok {
			return fmt.Errorf("invalid NOT predicate")
		}
		b.WriteString("NOT (")
		if err := appendPredicate(b, c, sub, argIdx, args, quote, encode, guard); err != nil {
			return err
		}
		b.WriteByte(')')
		return nil
	}
	field, err := quote(c, w.Field)
	if err != nil {
		return err
	}
	if w.Operator == "< EXCLUDED" || w.Operator == "> EXCLUDED" {
		if !guard || c.dialect == "mysql" {
			return fmt.Errorf("excluded comparison requires PostgreSQL or SQLite UpsertOneIf")
		}
		b.WriteString("gco_target.")
		b.WriteString(field)
		b.WriteByte(' ')
		b.WriteString(w.Operator)
		b.WriteByte('.')
		b.WriteString(field)
		return nil
	}
	if guard && c.dialect != "mysql" {
		field = "gco_target." + field
	}
`

// A query can be executed with a different dialect from the one it was
// generated for. Accept typed snapshots for every client, but only inspect
// boxed lists in clients whose generated BigInt methods use that layout.
const int64InPredicate = `	if ids, ok := w.Value.([]int64); ok && (w.Operator == "IN" || w.Operator == "NOT IN") {
		if len(ids) >= ` + int64InThreshold + ` || (len(ids) > 0 && c.dialect != "postgresql") {
			c.appendInt64In(b, field, w.Operator, ids, nil, argIdx, args)
			return nil
		}
		// Use the ordinary empty-list rules and short PostgreSQL placeholders.
		w.Value = boxInt64In(ids)
	}
`

const boxedInt64InPredicate = `	if values, ok := w.Value.([]any); ok && len(values) >= ` + int64InThreshold + ` && (w.Operator == "IN" || w.Operator == "NOT IN") && allInt64(values) {
		c.appendInt64In(b, field, w.Operator, nil, values, argIdx, args)
		return nil
	}
`

const boxedInt64InHelpers = `
func allInt64(values []any) bool {
	for _, v := range values {
		if _, ok := v.(int64); !ok {
			return false
		}
	}
	return true
}
`

const initInt64Bindings = `	if c.dialect == "mysql" || c.dialect == "sqlite" {
		c.inArgs = new(atomic.Pointer[int64Bindings])
	}
`

// Keep two immutable bindings per client so alternating IN lists can be reused.
// Compare every ID because callers can modify Value between executions.
// On first use, box directly into the statement's arguments. A weak reference
// lets us recognize reuse without keeping a one-off input slice alive.
// Identity only controls admission, never which values are bound.
const int64BindingHelpers = `
type int64Bindings [2]struct {
	values  []any
	pending weak.Pointer[int64]
}

func matchesInt64s(values []any, ids []int64) bool {
	if len(values) != len(ids) {
		return false
	}
	for i, id := range ids {
		if values[i].(int64) != id {
			return false
		}
	}
	return true
}

func (c *Client) cachedInt64In(ids []int64) []any {
	if c.inArgs == nil || len(ids) > c.maxBindParams() {
		return nil
	}
	saved := c.inArgs.Load()
	keep := 0
	repeated := false
	if saved != nil {
		for i, entry := range saved {
			if matchesInt64s(entry.values, ids) {
				return entry.values
			}
			if entry.pending.Value() == &ids[0] {
				repeated = true
				keep = 1 - i
			}
		}
	}
	next := new(int64Bindings)
	if saved != nil {
		next[1] = saved[keep]
	}
	if repeated {
		next[0].values = boxInt64In(ids)
	} else {
		next[0].pending = weak.Make(&ids[0])
	}
	c.inArgs.Store(next)
	return next[0].values
}
`

const int64InHelpers = `
func boxInt64In(ids []int64) []any {
	values := make([]any, len(ids))
	for i, id := range ids {
		values[i] = id
	}
	return values
}

func (c *Client) appendInt64In(b *strings.Builder, field, op string, ids []int64, values []any, argIdx *int, args *[]any) {
	if c.dialect == "postgresql" {
		b.WriteString(field)
		if op == "IN" {
			b.WriteString(" = ANY(")
		} else {
			b.WriteString(" <> ALL(")
		}
		*argIdx++
		c.appendPlaceholder(b, *argIdx)
		b.WriteString("::bigint[])")
		array := formatIntArray(ids, values, '{', '}')
		*args = append(*args, array)
		return
	}

	n := max(len(ids), len(values))
	b.Grow(len(field) + len(op) + 3*n + 2)
	b.WriteString(field)
	b.WriteByte(' ')
	b.WriteString(op)
	b.WriteString(" (?")
	for i := 1; i < n; i++ {
		b.WriteString(", ?")
	}
	b.WriteByte(')')
	*argIdx += n
`

const lookupInt64In = `	if values == nil {
		values = c.cachedInt64In(ids)
	}
`

const int64InArgs = `	if len(*args) == 0 && values != nil {
		*args = values[:n:n]
		return
	}
	if cap(*args)-len(*args) < n {
		// Leave space for trailing predicates without growing the whole list again.
		grown := make([]any, len(*args), len(*args)+n+4)
		copy(grown, *args)
		*args = grown
	}
	if values != nil {
		*args = append(*args, values...)
	} else {
		for _, id := range ids {
			*args = append(*args, id)
		}
	}
}
`

const predicateEnd = `	return c.appendLeafCondition(b, field, w.Field, w.Operator, w.Value, encode, argIdx, args)
}
`

// MySQL handles the write in mysqlUpsert under a locking read.
const upsertExtensions = `
func (c *Client) execUpsert(ctx context.Context, op, statement string, args []any, affected *int64) error {
	if c.dialect != "postgresql" && c.dialect != "sqlite" {
		return fmt.Errorf("%s unsupported on %s", op, c.dialect)
	}
	var err error
	*affected, err = c.execRowsAffected(ctx, op, statement, args)
	return err
}

func appendExcluded(b *strings.Builder, c *Client, col query.ExcludedColumn, allowed bool, quote func(*Client, string) (string, error)) error {
	if !allowed || (c.dialect != "postgresql" && c.dialect != "sqlite") {
		return fmt.Errorf("SetExcluded requires a PostgreSQL or SQLite upsert update")
	}
	field, err := quote(c, string(col))
	if err != nil {
		return err
	}
	b.WriteString(field)
	b.WriteString(" = EXCLUDED.")
	b.WriteString(field)
	return nil
}

func appendConflictCols[W predicateType](qb *strings.Builder, c *Client, clause W, quote func(*Client, string) (string, error), cols *[]string, n *int) error {
	w := predicateData(clause)
	if w.Field == "__AND__" {
		subs, ok := w.Value.([]W)
		if !ok || len(subs) == 0 {
			return fmt.Errorf("UpsertOne: AND where clause needs equality clauses")
		}
		for _, sub := range subs {
			if err := appendConflictCols(qb, c, sub, quote, cols, n); err != nil {
				return err
			}
		}
		return nil
	}
	if w.Operator != "=" || strings.HasPrefix(w.Field, "__") {
		return fmt.Errorf("UpsertOne: expected equality on a unique key")
	}
	field, err := quote(c, w.Field)
	if err != nil {
		return err
	}
	if cols != nil {
		*cols = append(*cols, field)
	}
	if qb != nil {
		if *n > 0 {
			qb.WriteString(", ")
		}
		*n++
		qb.WriteString(field)
	}
	return nil
}

type setData struct {
	Field string
	Value any
}

type setType interface {
	~struct {
		Field string
		Value any
	}
}

func assignmentField(s setData) string {
	if col, ok := s.Value.(query.ExcludedColumn); ok && s.Field == "" {
		return string(col)
	}
	return s.Field
}

func sameKeyValue(a, b any) bool {
	if a == nil || b == nil {
		return false
	}
	// Optional keys pair Equals(*T) with Set(T).
	switch a.(type) {
	case string, int, int16, int32, int64, uint64, bool, time.Time:
		if a == b {
			return true
		}
	}
	x, y := reflect.Indirect(reflect.ValueOf(a)), reflect.Indirect(reflect.ValueOf(b))
	// A typed nil slice (for example []byte(nil)) can bind SQL NULL.
	return x.IsValid() && y.IsValid() && !(x.Kind() == reflect.Slice && x.IsNil()) && reflect.DeepEqual(x.Interface(), y.Interface())
}

func checkUpsertColumn[S setType](field string, val any, create, update []S, conditional bool) error {
	found := false
	for _, value := range create {
		s := setData(value)
		if s.Field != field {
			continue
		}
		if found || !sameKeyValue(s.Value, val) {
			return fmt.Errorf("create must match the conflict key %s", field)
		}
		found = true
	}
	if !found {
		return fmt.Errorf("missing conflict column %s in create", field)
	}
	for _, value := range update {
		s := setData(value)
		// Legacy MySQL UpsertOne accepts the same key on both sides.
		if assignmentField(s) == field && (conditional || !sameKeyValue(val, s.Value)) {
			return fmt.Errorf("cannot update conflict column %s", field)
		}
	}
	return nil
}

// Check the actual key values as well as the fields. An unrelated unique
// constraint must never redirect an update. Use raw, mapped column names.
func checkUpsertTarget[W predicateType, S setType](where W, create, update []S, conditional bool, keys [][]string) error {
	if w := predicateData(where); w.Field != "__AND__" {
		if err := checkUpsertColumn(w.Field, w.Value, create, update, conditional); err != nil {
			return err
		}
		for _, key := range keys {
			if len(key) == 1 && key[0] == w.Field {
				return nil
			}
		}
		return fmt.Errorf("expected a global unique key")
	}
	var target []string
	var visit func(W) error
	visit = func(clause W) error {
		w := predicateData(clause)
		if w.Field == "__AND__" {
			subs, ok := w.Value.([]W)
			if !ok || len(subs) == 0 {
				return fmt.Errorf("invalid conflict key")
			}
			for _, sub := range subs {
				if err := visit(sub); err != nil {
					return err
				}
			}
			return nil
		}
		target = append(target, w.Field)
		return checkUpsertColumn(w.Field, w.Value, create, update, conditional)
	}
	if err := visit(where); err != nil {
		return err
	}
	slices.Sort(target)
	for _, key := range keys {
		if slices.Equal(target, key) {
			return nil
		}
	}
	return fmt.Errorf("expected a global unique key")
}

func checkUpsertIf(dialect string, updateLen int) error {
	if updateLen == 0 {
		return fmt.Errorf("UpsertOneIf requires update fields")
	}
	if dialect != "postgresql" && dialect != "sqlite" && dialect != "mysql" {
		return fmt.Errorf("UpsertOneIf unsupported on %s", dialect)
	}
	return nil
}

func upsertGuard[W predicateType](c *Client, condition W, updateLen int, quote func(*Client, string) (string, error), encode func(*Client, string, any) any) (string, []any, error) {
	if err := checkUpsertIf(c.dialect, updateLen); err != nil {
		return "", nil, err
	}
	var b strings.Builder
	var args []any
	var idx int
	if err := appendPredicate(&b, c, condition, &idx, &args, quote, encode, true); err != nil {
		return "", nil, fmt.Errorf("UpsertOneIf: %w", err)
	}
	return b.String(), args, nil
}
`

const queryExtensions = rowLockType + lockExtensions + rawScanMethod + `{{.Predicates}}` + upsertExtensions

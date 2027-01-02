package golang

import (
	"strconv"
	"strings"
)

const observerHelpers = `
// WithSQLObserver calls fn before each SQL statement, without bound values.
// The callback may run concurrently. Use ctx to attribute statements to requests.
func WithSQLObserver(fn func(context.Context, string)) Option {
	return func(c *Client) {
		if fn != nil {
			c.executor = &observedSQL{c.db, fn}
		}
	}
}

type observedSQL struct {
	querier
	fn func(context.Context, string)
}

func (c *Client) observe(q querier) querier {
	if o, ok := c.executor.(*observedSQL); ok {
		return &observedSQL{q, o.fn}
	}
	return q
}

func (o *observedSQL) QueryContext(ctx context.Context, s string, v ...any) (*sql.Rows, error) {
	o.fn(ctx, s)
	return o.querier.QueryContext(ctx, s, v...)
}

func (o *observedSQL) QueryRowContext(ctx context.Context, s string, v ...any) *sql.Row {
	o.fn(ctx, s)
	return o.querier.QueryRowContext(ctx, s, v...)
}

func (o *observedSQL) ExecContext(ctx context.Context, s string, v ...any) (sql.Result, error) {
	o.fn(ctx, s)
	return o.querier.ExecContext(ctx, s, v...)
}
`

// Keep SQL aliases separate from mapped scalar columns, including on
// databases with case-insensitive identifier resolution.
func relationRuntime(metas []*modelMeta) string {
	prefix := "__gco_"
	for _, m := range metas {
		for _, f := range m.scalarFields {
			for strings.HasPrefix(strings.ToLower(f.colName), prefix) {
				prefix += "_"
			}
		}
	}
	if prefix == "__gco_" {
		return relationHelpers
	}
	return strings.ReplaceAll(relationHelpers, "__gco_", prefix)
}

func includeType(name string, enabled bool) string {
	if enabled {
		return "[]relationRequest"
	}
	return "[]query." + name + "IncludeClause"
}

func includeOptions(enabled bool) string {
	if enabled {
		return "addRelations(nil, cfg.Includes)"
	}
	return "cfg.Includes"
}

// Keep the public IncludeClause (including positional struct literals) unchanged.
// For indexed PostgreSQL text keys, ANY enables a single index scan over the
// batch. OFFSET 0 keeps it separate from the ordinal join. The empty typed
// array also supports clients that send quoted literals via the simple protocol.
// MySQL and MariaDB share SELECT ... UNION ALL syntax for tuple keys.
// After error 1267 keep only ordinals in the UNION and compare parameters
// directly against columns so each column's collation governs equality.
// SQLite VALUES avoids compound-SELECT depth limits for tuples. LIMIT 0 anchors
// parameter types to the actual foreign key column (including UUID).
// Integer keys use IN. For other keys the database matches tuples to ordinal
// positions, preserving collation and type semantics without Go normalization.
const relationHelpers = `
type relationRequest struct {
	name    string
	plan    any
	columns []string
}

func addRelations[I ~struct{ Relation string }](dst []relationRequest, src []I) []relationRequest {
	dst = slices.Grow(slices.Clip(dst), len(src))
	for _, v := range src {
		dst = append(dst, relationRequest{name: struct{ Relation string }(v).Relation})
	}
	return dst
}

func eachRelation(includes []relationRequest, fetch func(relationRequest) error) error {
next:
	for i, r := range includes {
		for _, v := range includes[:i] {
			if v.name == r.name {
				if !slices.Equal(v.columns, r.columns) || !reflect.DeepEqual(v.plan, r.plan) {
					return fmt.Errorf("conflicting requests for relation %q", r.name)
				}
				continue next
			}
		}
		if err := fetch(r); err != nil {
			return err
		}
	}
	return nil
}

func appendStringKey(dst []any, k string) []any { return append(dst, k) }

type relationQuery[T any] struct {
	c                          *Client
	table, cols, filter, order string
	args                       []any
	take, skip                 int
	limited, indexed           bool
	item                       T
	dest                       []any
	next                       func(context.Context, []T) error
}

func (q *relationQuery[T]) project(all, requested, required []string) error {
	if len(requested) == 0 {
		return nil
	}
	for _, s := range requested {
		if !slices.Contains(all, s) {
			return fmt.Errorf("unknown relation column %q", s)
		}
	}
	var cols []string
	dest := q.dest[:0]
	for i, s := range all {
		if slices.Contains(requested, s) || slices.Contains(required, s) {
			cols = append(cols, q.c.quoteIdentifier(s))
			dest = append(dest, q.dest[i])
		}
	}
	q.cols = strings.Join(cols, ", ")
	q.dest = dest
	return nil
}

func relationSQL[T any, K comparable](q *relationQuery[T], fields []string, keys []K, parts func([]any, K) []any, count bool, packed []byte, mysqlDirect bool) (string, []any) {
	c := q.c
	capacity := len(keys) * len(fields)
	pg, ok := any(keys).([]string)
	array := ok && c.dialect == "postgresql"
	if packed != nil || array {
		capacity = 1
	}
	args := make([]any, len(q.args), len(q.args)+capacity)
	copy(args, q.args)
	var from strings.Builder
	width := 6
	if parts != nil {
		width = 14/len(fields) + 5
	}
	if array {
		from.Grow(288 + len(q.filter) + 2*len(q.table))
	} else {
		from.Grow(96 + capacity*width)
	}
	from.WriteString(" FROM ")
	group := c.quoteIdentifier(fields[0])
	if parts == nil {
		from.WriteString(q.table)
		if q.filter != "" {
			from.WriteString(" WHERE (" + q.filter + ") AND ")
		} else {
			from.WriteString(" WHERE ")
		}
		from.WriteString(group + " IN (")
		if packed != nil {
			args = append(args, string(packed))
			from.WriteString("SELECT value FROM json_each(?)")
		} else {
			for i, k := range keys {
				if i > 0 {
					from.WriteString(", ")
				}
				args = append(args, driverArg(k))
				c.appendPlaceholder(&from, len(args))
			}
		}
		from.WriteByte(')')
	} else {
		if array && q.indexed {
			from.WriteString("(SELECT * FROM " + q.table + " WHERE ")
			if q.filter != "" {
				from.WriteString("(" + q.filter + ") AND ")
			}
			from.WriteString(group + " = ANY(")
			c.appendPlaceholder(&from, len(args)+1)
			from.WriteString(") OFFSET 0)")
		} else if q.filter != "" {
			from.WriteString("(SELECT * FROM " + q.table + " WHERE " + q.filter + ")")
		} else {
			from.WriteString(q.table)
		}
		group = "g.__gco_ord"
		if array {
			args = append(args, formatDelimArray(pg, '{', '}', 18, writePGQuotedString))
			from.WriteString(" r JOIN (SELECT n-1 AS __gco_ord, k AS __gco_k0 FROM unnest(COALESCE(")
			c.appendPlaceholder(&from, len(args))
			from.WriteString(", ARRAY(SELECT " + c.quoteIdentifier(fields[0]) + " FROM " + q.table + " LIMIT 0))) WITH ORDINALITY AS u(k,n)) g ON ")
		} else if c.dialect == "mysql" {
			from.WriteString(" r JOIN (SELECT 0 AS __gco_ord")
			params := ""
			if !mysqlDirect {
				for j := range fields {
					from.WriteString(", ? AS __gco_k" + strconv.Itoa(j))
				}
				params = strings.Repeat(", ?", len(fields))
			}
			for i, k := range keys {
				if i > 0 {
					from.WriteString(" UNION ALL SELECT " + strconv.Itoa(i) + params)
				}
				args = parts(args, k)
			}
			from.WriteString(") g ON ")
		} else if packed != nil {
			args = append(args, string(packed))
			from.WriteString(" r JOIN (SELECT key AS __gco_ord, value AS __gco_k0 FROM json_each(?)) g ON ")
		} else {
			var names strings.Builder
			names.WriteString("(__gco_ord")
			for j := range fields {
				names.WriteString(", __gco_k" + strconv.Itoa(j))
			}
			names.WriteByte(')')
			from.WriteString(" r JOIN (")
			if c.dialect == "sqlite" {
				from.WriteString("WITH input" + names.String() + " AS (")
			}
			from.WriteString("VALUES ")
			if c.dialect == "postgresql" {
				from.WriteString("(-1")
				for _, f := range fields {
					from.WriteString(", (SELECT " + c.quoteIdentifier(f) + " FROM " + q.table + " LIMIT 0)")
				}
				from.WriteString("), ")
			}
			for i, k := range keys {
				if i > 0 {
					from.WriteString(", ")
				}
				from.WriteByte('(')
				from.WriteString(strconv.Itoa(i))
				start := len(args)
				args = parts(args, k)
				for j := start; j < len(args); j++ {
					from.WriteString(", ")
					c.appendPlaceholder(&from, j+1)
				}
				from.WriteByte(')')
			}
			if c.dialect == "sqlite" {
				from.WriteString(") SELECT * FROM input) g ON ")
			} else {
				from.WriteString(") AS g" + names.String() + " ON ")
			}
		}
		if mysqlDirect {
			var match string
			for _, f := range fields {
				match += " AND r." + c.quoteIdentifier(f) + " = ?"
			}
			for i := range keys {
				if i > 0 {
					from.WriteString(" OR ")
				}
				from.WriteString("(g.__gco_ord = " + strconv.Itoa(i) + match + ")")
			}
		} else {
			for j, f := range fields {
				if j > 0 {
					from.WriteString(" AND ")
				}
				from.WriteString("r." + c.quoteIdentifier(f) + " = g.__gco_k" + strconv.Itoa(j))
			}
		}
	}
	if count {
		return "SELECT " + group + ", COUNT(*)" + from.String() + " GROUP BY " + group, args
	}
	cols := q.cols
	if parts != nil {
		cols += ", " + group
	}
	if !q.limited && q.skip == 0 {
		return "SELECT " + cols + from.String() + q.order, args
	}
	rank := "ROW_NUMBER() OVER (PARTITION BY " + group + q.order + ") AS __gco_rank"
	outer := q.cols
	if parts != nil {
		outer += ", __gco_ord"
	}
	sqlText := "SELECT " + outer + " FROM (SELECT " + cols + ", " + rank + from.String() + ") ranked WHERE __gco_rank > " + strconv.Itoa(q.skip)
	if q.limited {
		sqlText += " AND __gco_rank <= " + strconv.FormatUint(uint64(q.skip)+uint64(q.take), 10)
	}
	return sqlText + " ORDER BY __gco_rank", args
}

func sqliteKeys[K comparable](batch []K) []byte {
	keys, ok := any(batch).([]string)
	if !ok || len(keys) < 32 {
		return nil
	}
	for _, s := range keys {
		if !utf8.ValidString(s) || strings.IndexByte(s, 0) >= 0 {
			return nil
		}
	}
	data, _ := json.Marshal(keys)
	return data
}

func loadRelation[P, T any, K comparable](ctx context.Context, parents []P, q *relationQuery[T], fields []string,
	key func(*P) (K, bool), parts func([]any, K) []any, remote func(*T) K, attach func(*P, *T), counts []int64) error {
	index := make(map[K]int, len(parents))
	keys := make([]K, 0, len(parents))
	for i := range parents {
		if k, ok := key(&parents[i]); ok {
			if k != k {
				return fmt.Errorf("invalid NaN relation key")
			}
			if _, seen := index[k]; !seen {
				index[k] = len(keys)
				keys = append(keys, k)
			}
		}
	}
	if len(keys) == 0 || q.limited && q.take == 0 {
		return nil
	}
	size := (q.c.maxBindParams() - len(q.args)) / len(fields)
	mysqlJoin := parts != nil && q.c.dialect == "mysql"
	if mysqlJoin {
		size = min(size, 256)
	} else if parts != nil {
		size = min(size, 4096)
	}
	if size < 1 {
		return fmt.Errorf("relation filters exceed parameter budget")
	}
	var rowsOut []T
	var owners []int
	var totals []int64
	var heads, links []int
	if counts != nil {
		totals = make([]int64, len(keys))
	} else if len(keys) != len(parents) {
		heads = make([]int, len(keys))
		links = make([]int, len(parents))
		for i := range parents {
			if k, ok := key(&parents[i]); ok {
				j := index[k]
				links[i] = heads[j]
				heads[j] = i + 1
			}
		}
	}
	var n int64
	var ordinal int
	var k K
	dest := q.dest
	if parts != nil {
		dest = append(dest, &ordinal)
	}
	mysqlDirect := false
	pack := q.c.dialect == "sqlite"
	for start := 0; start < len(keys); {
		batch := keys[start:min(start+size, len(keys))]
		var packed []byte
		if pack {
			if parts != nil {
				packed = sqliteKeys(batch)
			} else if len(batch) >= 128 {
				packed, _ = json.Marshal(batch)
			}
		}
		s, args := relationSQL(q, fields, batch, parts, counts != nil, packed, mysqlDirect)
		rows, err := q.c.executor.QueryContext(ctx, s, args...)
		if err != nil {
			switch {
			case packed != nil && strings.Contains(err.Error(), "no such table: json_each"):
				pack = false
			case mysqlJoin && !mysqlDirect && mysqlErrorNumber(err) == 1267:
				mysqlDirect = true
			default:
				return q.c.dbError(err)
			}
			continue
		}
		for rows.Next() {
			if counts != nil {
				if parts != nil {
					err = rows.Scan(&ordinal, &n)
				} else {
					err = rows.Scan(&k, &n)
				}
			} else {
				var zero T
				q.item = zero
				err = rows.Scan(dest...)
				if err == nil && parts == nil {
					k = remote(&q.item)
				}
			}
			if err != nil {
				rows.Close()
				return q.c.dbError(err)
			}
			if ordinal < 0 || ordinal >= len(batch) {
				rows.Close()
				return fmt.Errorf("invalid relation ordinal %d", ordinal)
			}
			owner := start + ordinal
			if parts == nil {
				var ok bool
				owner, ok = index[k]
				if !ok {
					rows.Close()
					return fmt.Errorf("unexpected relation key")
				}
			}
			if counts != nil {
				totals[owner] = n
			} else {
				if rowsOut == nil {
					hint := min(1024, len(parents))
					rowsOut = make([]T, 0, hint)
					owners = make([]int, 0, hint)
				}
				if heads != nil {
					owner = heads[owner] - 1
				}
				for {
					rowsOut = append(rowsOut, q.item)
					owners = append(owners, owner)
					if links == nil || links[owner] == 0 {
						break
					}
					owner = links[owner] - 1
					var zero T
					q.item = zero
					if err := rows.Scan(dest...); err != nil {
						rows.Close()
						return q.c.dbError(err)
					}
				}
			}
		}
		if err := finishRows(&rows); err != nil {
			return q.c.dbError(err)
		}
		start += len(batch)
	}
	if counts != nil {
		for i := range parents {
			if k, ok := key(&parents[i]); ok {
				counts[i] = totals[index[k]]
			}
		}
		return nil
	}
	if q.next != nil && len(rowsOut) > 0 {
		if err := q.next(ctx, rowsOut); err != nil {
			return err
		}
	}
	for i, j := range owners {
		attach(&parents[j], &rowsOut[i])
	}
	return nil
}
`

// emitRelationSource shares the typed scanner and predicate compiler for
// every relation targeting this model.
func emitRelationSource(w *codeWriter, mm *modelMeta, inc []includeSpec) {
	n := mm.model.Name
	w.line("\nfunc (b " + n + "QueryBuilder) relation(a " + n + "Actions, fields, columns []string) (*relationQuery[model." + n + "], error) {")
	w.line("	if b.lock != 0 {")
	w.line("		return nil, fmt.Errorf(\"invalid relation lock\")")
	w.line("	}")
	w.line("	c := a.client")
	w.line("	q := &relationQuery[model." + n + "]{c: c, table: quoted" + n + "Table(c), cols: quoted" + n + "Columns(c), take: b.take, limited: b.hasTake, skip: b.skip}")
	w.line("	var filter, order strings.Builder")
	w.line("	idx := 0")
	w.line("	if err := append" + n + "Where(&filter, c, \"\", b.wheres, &idx, &q.args); err != nil {")
	w.line("		return nil, err")
	w.line("	}")
	w.line("	if err := appendOrderBy(&order, c, b.orderBys, quote" + n + "Field, b.take, b.skip); err != nil {")
	w.line("		return nil, err")
	w.line("	}")
	w.line("	q.filter, q.order = filter.String(), order.String()")
	w.line("	item := &q.item")
	w.line("	q.dest = []any{" + mm.scanDestsClient + "}")
	w.line("	if len(b.includes) > 0 {")
	if len(inc) > 0 {
		w.line("		q.next = func(ctx context.Context, rows []model." + n + ") error {")
		w.line("			return a.loadIncludes(ctx, rows, b.includes)")
		w.line("		}")
		// Inverse relations often need the same local primary key.
		keys := make([]string, len(inc))
		same := true
		for i, spec := range inc {
			var extra []string
			for _, f := range spec.Local {
				extra = append(extra, strconv.Quote(columnName(f)))
			}
			keys[i] = strings.Join(extra, ", ")
			same = same && keys[i] == keys[0]
		}
		if same {
			w.line("		fields = append(fields, " + keys[0] + ")")
		} else {
			w.line("		for _, inc := range b.includes {")
			w.line("			switch inc.name {")
			for i, spec := range inc {
				w.line("			case " + strconv.Quote(spec.RelationName) + ":")
				w.line("				fields = append(fields, " + keys[i] + ")")
			}
			w.line("			}")
			w.line("		}")
		}
	} else {
		w.line("		return nil, fmt.Errorf(\"unsupported include on " + n + "\")")
	}
	w.line("	}")
	w.line("	return q, q.project([]string{" + mm.scalarColNamesCSV + "}, columns, fields)")
	w.line("}")
}

func emitIncludes(w *codeWriter, mm *modelMeta, incs []includeSpec) {
	n := mm.model.Name
	w.line("\nfunc (a " + n + "Actions) loadIncludes(ctx context.Context, results []model." + n + ", includes []relationRequest) error {")
	w.line("	return eachRelation(includes, func(inc relationRequest) error {")
	w.line("		switch inc.name {")
	for _, v := range incs {
		w.line("		case " + strconv.Quote(v.RelationName) + ":")
		w.line("			child, _ := inc.plan.(" + v.RemoteModel + "QueryBuilder)")
		w.line("			return a.fetch" + v.GoField + "(ctx, results, child, inc.columns, nil)")
	}
	w.line("		default:")
	w.line("			return fmt.Errorf(\"unsupported include relation %q on " + n + "\", inc.name)")
	w.line("		}")
	w.line("	})")
	w.line("}")
	for _, v := range incs {
		emitRelation(w, n, v)
	}
}

func emitRelation(w *codeWriter, n string, v includeSpec) {
	t, f := v.RemoteModel, v.GoField
	w.line("\n// With" + f + " loads related rows with per-parent limits.")
	w.line("func (b " + n + "QueryBuilder) With" + f + "(child " + t + "QueryBuilder, columns ...string) " + n + "QueryBuilder {")
	w.line("	child.action = " + t + "Actions{}")
	w.line("	b.includes = append(slices.Clip(b.includes), relationRequest{" + strconv.Quote(v.RelationName) + ", child, slices.Clone(columns)})")
	w.line("	return b")
	w.line("}")
	w.line("\n// Count" + f + " counts matches in input order, including zeros.")
	w.line("func (a " + n + "Actions) Count" + f + "(ctx context.Context, rows []model." + n + ", where ...query." + t + "WhereClause) ([]int64, error) {")
	w.line("	counts := make([]int64, len(rows))")
	w.line("	return counts, a.fetch" + f + "(ctx, rows, a.client." + t + ".Query().Where(where...), nil, counts)")
	w.line("}")
	w.line("\nfunc (a " + n + "Actions) fetch" + f + "(ctx context.Context, rows []model." + n + ", child " + t + "QueryBuilder, columns []string, counts []int64) error {")
	var fields, expr, nilChecks []string
	for i, r := range v.Remote {
		fields = append(fields, strconv.Quote(columnName(r)))
		l := v.Local[i]
		x := "p." + toUpperFirst(l.Name)
		if l.IsOptional {
			nilChecks = append(nilChecks, x+" == nil")
			x = "*" + x
		}
		expr = append(expr, x)
	}
	w.line("	fields := []string{" + strings.Join(fields, ", ") + "}")
	w.line("	q, err := child.relation(a.client." + t + ", fields, columns)")
	w.line("	if err != nil {")
	w.line("		return err")
	w.line("	}")
	direct := len(fields) == 1 && (v.KeyGoType == "int" || v.KeyGoType == "int16" || v.KeyGoType == "int32" || v.KeyGoType == "int64")
	typ := "[" + strconv.Itoa(len(fields)) + "]any"
	text := len(fields) == 1 && v.KeyGoType == "string"
	if direct || text {
		typ = v.KeyGoType
	}
	if text && v.RemoteIndexed {
		w.line("	q.indexed = true")
	}
	key := expr[0]
	if !direct && !text {
		key = typ + "{" + strings.Join(expr, ", ") + "}"
	}
	w.str("	key := func(p *model." + n + ") (" + typ + ", bool)")
	if len(nilChecks) == 0 {
		w.shortBlock("return "+key+", true", "\t", "")
	} else {
		w.line(" {")
		w.line("		if " + strings.Join(nilChecks, " || ") + " {")
		w.line("			var zero " + typ)
		w.line("			return zero, false")
		w.line("		}")
		w.line("		return " + key + ", true")
		w.line("	}")
	}
	w.line("	return loadRelation(ctx, rows, q, fields, key,")
	if direct {
		rhs := "r." + v.RemoteGoField
		if v.RemoteOptional {
			rhs = "*" + rhs
		}
		w.line("		nil, func(r *model." + t + ") " + typ + " {")
		w.line("			return " + rhs)
		w.line("		},")
	} else if text {
		w.line("		appendStringKey, nil,")
	} else {
		w.line("		func(dst []any, k " + typ + ") []any { return append(dst, k[:]...) }, nil,")
	}
	rhs := "r"
	if v.IsList {
		rhs = "append(p." + f + ", r)"
	}
	w.str("		func(p *model." + n + ", r *model." + t + ")")
	w.shortBlock("p."+f+" = "+rhs, "\t\t", ", counts)")
	w.line("}")
}

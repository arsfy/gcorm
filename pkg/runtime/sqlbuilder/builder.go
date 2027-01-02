package sqlbuilder

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// pgPlaceholders caches "$1".."$64" to avoid allocations in Placeholder().
var pgPlaceholders = [65]string{
	"", "$1", "$2", "$3", "$4", "$5", "$6", "$7", "$8",
	"$9", "$10", "$11", "$12", "$13", "$14", "$15", "$16",
	"$17", "$18", "$19", "$20", "$21", "$22", "$23", "$24",
	"$25", "$26", "$27", "$28", "$29", "$30", "$31", "$32",
	"$33", "$34", "$35", "$36", "$37", "$38", "$39", "$40",
	"$41", "$42", "$43", "$44", "$45", "$46", "$47", "$48",
	"$49", "$50", "$51", "$52", "$53", "$54", "$55", "$56",
	"$57", "$58", "$59", "$60", "$61", "$62", "$63", "$64",
}

// Builder constructs parameterized SQL queries.
type Builder struct {
	inlineBuf  [192]byte
	inlineLen  int
	heapBuf    []byte // non-nil only once query exceeds len(inlineBuf)
	inlineArgs [8]any
	argLen     int
	heapArgs   []any // non-nil only once args exceed len(inlineArgs)
	paramCount int
	dialect    string // "postgresql", "mysql", "sqlite"
	limit      int
	offset     int
	hasLimit   bool
	hasOffset  bool
	returning  string
	insertCol  string
	inSet      bool
	inGroup    bool
	hasWhere   bool
	err        error
}

// Err reports the first build error, including placeholder mismatches
// such as Where("a = ? AND b = ?", 1). Placeholder numbering always
// stays aligned with the collected args, so later clauses are numbered
// correctly even after a mismatch; callers must still check Err before
// executing the statement.
func (b *Builder) Err() error {
	return b.err
}

func (b *Builder) recordPlaceholderMismatch(condition string, placeholders, nArgs int) {
	// A negative count means the condition uses numbered or named parameters
	// (?1, :name, @name, $name) whose arguments cannot be counted reliably.
	if b.err != nil || placeholders < 0 || placeholders == nArgs {
		return
	}
	b.err = fmt.Errorf("%w: %q has %d placeholder(s) but %d argument(s)", ErrPlaceholderMismatch, condition, placeholders, nArgs)
}

// ErrPlaceholderMismatch is wrapped by Builder.Err when a condition's "?"
// placeholders do not match the number of supplied arguments.
var ErrPlaceholderMismatch = errors.New("sqlbuilder: placeholder/argument count mismatch")

// New creates a Builder for the given dialect.
func New(dialect string) *Builder {
	return &Builder{dialect: dialect}
}

func (b *Builder) bufLen() int {
	if b.heapBuf != nil {
		return len(b.heapBuf)
	}
	return b.inlineLen
}

func (b *Builder) bufBytes() []byte {
	if b.heapBuf != nil {
		return b.heapBuf
	}
	return b.inlineBuf[:b.inlineLen]
}

func (b *Builder) writeString(s string) {
	if b.heapBuf != nil {
		b.heapBuf = append(b.heapBuf, s...)
		return
	}
	if b.inlineLen+len(s) <= len(b.inlineBuf) {
		b.inlineLen += copy(b.inlineBuf[b.inlineLen:], s)
		return
	}
	b.spillBuf(len(s))
	b.heapBuf = append(b.heapBuf, s...)
}

func (b *Builder) writeBytes(p []byte) {
	if b.heapBuf != nil {
		b.heapBuf = append(b.heapBuf, p...)
		return
	}
	if b.inlineLen+len(p) <= len(b.inlineBuf) {
		b.inlineLen += copy(b.inlineBuf[b.inlineLen:], p)
		return
	}
	b.spillBuf(len(p))
	b.heapBuf = append(b.heapBuf, p...)
}

func (b *Builder) writeByte(c byte) {
	if b.heapBuf != nil {
		b.heapBuf = append(b.heapBuf, c)
		return
	}
	if b.inlineLen < len(b.inlineBuf) {
		b.inlineBuf[b.inlineLen] = c
		b.inlineLen++
		return
	}
	b.spillBuf(1)
	b.heapBuf = append(b.heapBuf, c)
}

func (b *Builder) spillBuf(extra int) {
	capHint := len(b.inlineBuf)*2 + extra
	hb := make([]byte, b.inlineLen, capHint)
	copy(hb, b.inlineBuf[:b.inlineLen])
	b.heapBuf = hb
}

func (b *Builder) writeSep() {
	if b.bufLen() > 0 {
		b.writeByte(' ')
	}
}

func (b *Builder) writePlaceholder(n int) {
	if b.dialect == "postgresql" {
		if n > 0 && n < len(pgPlaceholders) {
			b.writeString(pgPlaceholders[n])
			return
		}
		var tmp [24]byte
		tmp[0] = '$'
		num := strconv.AppendInt(tmp[:1], int64(n), 10)
		b.writeBytes(num)
		return
	}
	b.writeByte('?')
}

func (b *Builder) appendArg(v any) {
	if b.heapArgs != nil {
		b.heapArgs = append(b.heapArgs, v)
		return
	}
	if b.argLen < len(b.inlineArgs) {
		b.inlineArgs[b.argLen] = v
		b.argLen++
		return
	}
	ha := make([]any, b.argLen, b.argLen*2+1)
	copy(ha, b.inlineArgs[:b.argLen])
	b.heapArgs = append(ha, v)
}

func (b *Builder) appendArgs(vals []any) {
	if len(vals) == 0 {
		return
	}
	if b.heapArgs != nil {
		b.heapArgs = append(b.heapArgs, vals...)
		return
	}
	if b.argLen+len(vals) <= len(b.inlineArgs) {
		b.argLen += copy(b.inlineArgs[b.argLen:], vals)
		return
	}
	ha := make([]any, b.argLen, b.argLen+len(vals)+4)
	copy(ha, b.inlineArgs[:b.argLen])
	b.heapArgs = append(ha, vals...)
}

func (b *Builder) argsSlice() []any {
	if b.heapArgs != nil {
		return b.heapArgs
	}
	return b.inlineArgs[:b.argLen]
}

// Placeholder returns the next placeholder token and advances the counter.
func (b *Builder) Placeholder() string {
	b.paramCount++
	if b.dialect == "postgresql" {
		if b.paramCount > 0 && b.paramCount < len(pgPlaceholders) {
			return pgPlaceholders[b.paramCount]
		}
		return "$" + strconv.Itoa(b.paramCount)
	}
	return "?"
}

// Select starts a SELECT statement.
func (b *Builder) Select(columns ...string) *Builder {
	b.inSet = false
	b.writeSep()
	b.writeString("SELECT ")
	for i, c := range columns {
		if i > 0 {
			b.writeString(", ")
		}
		b.writeString(c)
	}
	return b
}

// From adds a FROM clause.
func (b *Builder) From(table string) *Builder {
	b.inSet = false
	b.writeSep()
	b.writeString("FROM ")
	b.writeString(table)
	return b
}

// Where starts a WHERE clause or adds another condition with AND. "?" is rewritten
// to dialect-specific placeholders.
func (b *Builder) Where(condition string, args ...any) *Builder {
	return b.appendCondition("WHERE ", condition, args)
}

// And adds an AND clause.
func (b *Builder) And(condition string, args ...any) *Builder {
	return b.appendCondition("AND ", condition, args)
}

// Or adds an OR clause.
func (b *Builder) Or(condition string, args ...any) *Builder {
	return b.appendCondition("OR ", condition, args)
}

func (b *Builder) writeConditionPrefix(prefix string) {
	b.inSet = false
	if b.inGroup && b.bufLen() == 0 {
		return
	}
	if prefix == "WHERE " {
		if b.inGroup || b.hasWhere {
			prefix = "AND "
		}
		b.hasWhere = true
	}
	b.writeSep()
	b.writeString(prefix)
}

func (b *Builder) appendCondition(prefix, condition string, args []any) *Builder {
	b.writeConditionPrefix(prefix)
	b.rewriteCondition(condition, len(args))
	b.appendArgs(args)
	return b
}

// WhereGroup adds a parenthesized WHERE (...) condition built via sub-builder.
// The first condition has no prefix, and subsequent Where calls act as And.
func (b *Builder) WhereGroup(fn func(*Builder)) *Builder {
	return b.appendGroup("WHERE ", fn)
}

// AndGroup adds a parenthesized AND (...) condition built via sub-builder.
func (b *Builder) AndGroup(fn func(*Builder)) *Builder {
	return b.appendGroup("AND ", fn)
}

// OrGroup adds a parenthesized OR (...) condition built via sub-builder.
func (b *Builder) OrGroup(fn func(*Builder)) *Builder {
	return b.appendGroup("OR ", fn)
}

func (b *Builder) appendGroup(prefix string, fn func(*Builder)) *Builder {
	sub := Builder{dialect: b.dialect, paramCount: b.paramCount, inGroup: true}
	fn(&sub)
	if sub.err != nil && b.err == nil {
		b.err = sub.err
	}
	b.paramCount = sub.paramCount
	b.appendArgs(sub.argsSlice())
	inner := sub.bufBytes()
	if len(inner) == 0 {
		return b
	}
	b.writeConditionPrefix(prefix)
	b.writeByte('(')
	b.writeBytes(inner)
	b.writeByte(')')
	return b
}

// WhereIn adds a WHERE col IN (?, ...) clause, safely emitting 1 = 0 for empty vals.
func (b *Builder) WhereIn(column string, vals ...any) *Builder {
	return b.appendIn("WHERE ", column, false, vals)
}

// AndIn adds an AND col IN (?, ...) clause, safely emitting 1 = 0 for empty vals.
func (b *Builder) AndIn(column string, vals ...any) *Builder {
	return b.appendIn("AND ", column, false, vals)
}

// WhereNotIn adds a WHERE col NOT IN (?, ...) clause, safely emitting 1 = 1 for empty vals.
func (b *Builder) WhereNotIn(column string, vals ...any) *Builder {
	return b.appendIn("WHERE ", column, true, vals)
}

// AndNotIn adds an AND col NOT IN (?, ...) clause, safely emitting 1 = 1 for empty vals.
func (b *Builder) AndNotIn(column string, vals ...any) *Builder {
	return b.appendIn("AND ", column, true, vals)
}

func (b *Builder) appendIn(prefix, column string, negated bool, vals []any) *Builder {
	b.writeConditionPrefix(prefix)
	if len(vals) == 0 {
		if negated {
			b.writeString("1 = 1")
		} else {
			b.writeString("1 = 0")
		}
		return b
	}
	b.writeString(column)
	if negated {
		b.writeString(" NOT IN (")
	} else {
		b.writeString(" IN (")
	}
	for i := range vals {
		if i > 0 {
			b.writeString(", ")
		}
		b.paramCount++
		b.writePlaceholder(b.paramCount)
	}
	b.writeByte(')')
	b.appendArgs(vals)
	return b
}

// OrderBy adds an ORDER BY clause.
func (b *Builder) OrderBy(clause string) *Builder {
	b.inSet = false
	b.writeSep()
	b.writeString("ORDER BY ")
	b.writeString(clause)
	return b
}

// Limit adds a LIMIT clause.
func (b *Builder) Limit(n int) *Builder {
	b.limit = n
	b.hasLimit = true
	return b
}

// Offset adds an OFFSET clause.
func (b *Builder) Offset(n int) *Builder {
	b.offset = n
	b.hasOffset = true
	return b
}

// Insert starts an INSERT INTO statement.
func (b *Builder) Insert(table string) *Builder {
	b.insertCol = ""
	b.inSet = false
	b.writeSep()
	b.writeString("INSERT INTO ")
	b.writeString(table)
	return b
}

// Columns adds a parenthesized column list.
func (b *Builder) Columns(cols ...string) *Builder {
	if b.dialect == "mysql" && len(cols) != 0 {
		b.insertCol = strings.TrimSpace(cols[0])
		if len(cols) == 1 && b.insertCol == "" {
			return b
		}
	}
	b.inSet = false
	b.writeSep()
	b.writeByte('(')
	for i, c := range cols {
		if i > 0 {
			b.writeString(", ")
		}
		b.writeString(c)
	}
	b.writeByte(')')
	return b
}

// Values adds a VALUES clause with placeholders for each value.
func (b *Builder) Values(vals ...any) *Builder {
	b.inSet = false
	b.writeSep()
	b.writeString("VALUES (")
	for i := range vals {
		if i > 0 {
			b.writeString(", ")
		}
		b.paramCount++
		b.writePlaceholder(b.paramCount)
	}
	b.writeByte(')')
	b.appendArgs(vals)
	return b
}

// Update starts an UPDATE statement.
func (b *Builder) Update(table string) *Builder {
	b.inSet = false
	b.writeSep()
	b.writeString("UPDATE ")
	b.writeString(table)
	return b
}

// Set adds a SET assignment.
func (b *Builder) Set(column string, value any) *Builder {
	b.paramCount++
	if b.inSet {
		b.writeString(", ")
	} else {
		b.writeSep()
		b.writeString("SET ")
		b.inSet = true
	}
	b.writeString(column)
	b.writeString(" = ")
	b.writePlaceholder(b.paramCount)
	b.appendArg(value)
	return b
}

// Delete starts a DELETE FROM statement.
func (b *Builder) Delete(table string) *Builder {
	b.inSet = false
	b.writeSep()
	b.writeString("DELETE FROM ")
	b.writeString(table)
	return b
}

// Split only on dots outside backticks. A quoted column may itself contain
// dots or doubled backticks.
func mysqlAssignmentColumn(col string) string {
	var parts []string
	start := 0
	quoted := false
	for i := 0; i <= len(col); i++ {
		if i < len(col) {
			if col[i] == '`' {
				quoted = !quoted
			}
			if quoted || col[i] != '.' {
				continue
			}
		} else if quoted {
			return ""
		}
		part := strings.TrimSpace(col[start:i])
		if len(part) >= 2 && part[0] == '`' && part[len(part)-1] == '`' {
			part = strings.ReplaceAll(part[1:len(part)-1], "``", "`")
		}
		if part == "" {
			return ""
		}
		parts = append(parts, part)
		start = i + 1
	}
	return QuoteIdent("mysql", parts...)
}

// OnConflictDoNothing skips conflicting inserts. MySQL handles any unique
// key via a self-assignment, which can fire UPDATE triggers. Supply at least
// one writable insert column. A conflict target may be a generated column,
// so only use it as a fallback if no insert columns were specified.
func (b *Builder) OnConflictDoNothing(columns ...string) *Builder {
	b.inSet = false
	if b.dialect == "mysql" {
		col := strings.TrimSpace(b.insertCol)
		if col == "" && len(columns) != 0 {
			col = strings.TrimSpace(columns[0])
		}
		col = mysqlAssignmentColumn(col)
		if col == "" {
			if b.err == nil {
				b.err = errors.New("MySQL OnConflictDoNothing requires a valid insert or conflict column")
			}
			return b
		}
		b.writeSep()
		b.writeString("ON DUPLICATE KEY UPDATE ")
		b.writeString(col)
		b.writeString(" = ")
		b.writeString(col)
		return b
	}
	b.writeSep()
	b.writeString("ON CONFLICT")
	if len(columns) > 0 {
		b.writeString(" (")
		for i, c := range columns {
			if i > 0 {
				b.writeString(", ")
			}
			b.writeString(c)
		}
		b.writeByte(')')
	}
	b.writeString(" DO NOTHING")
	return b
}

// OnConflictDoUpdate adds an ON CONFLICT (cols) DO UPDATE SET assignments clause.
func (b *Builder) OnConflictDoUpdate(conflictCols []string, assignments string, args ...any) *Builder {
	b.inSet = false
	b.writeSep()
	b.writeString("ON CONFLICT (")
	for i, c := range conflictCols {
		if i > 0 {
			b.writeString(", ")
		}
		b.writeString(c)
	}
	b.writeString(") DO UPDATE SET ")
	b.rewriteCondition(assignments, len(args))
	b.appendArgs(args)
	return b
}

// OnDuplicateKeyUpdate adds a MySQL ON DUPLICATE KEY UPDATE clause.
func (b *Builder) OnDuplicateKeyUpdate(assignments string, args ...any) *Builder {
	b.inSet = false
	b.writeSep()
	b.writeString("ON DUPLICATE KEY UPDATE ")
	b.rewriteCondition(assignments, len(args))
	b.appendArgs(args)
	return b
}

// Returning adds a RETURNING clause. In Build(), RETURNING is always emitted
// after LIMIT/OFFSET so combined clauses remain valid SQL.
func (b *Builder) Returning(columns ...string) *Builder {
	b.inSet = false
	b.returning = "RETURNING " + strings.Join(columns, ", ")
	return b
}

// Join adds a JOIN clause. joinType is e.g. "INNER", "LEFT", "RIGHT".
func (b *Builder) Join(joinType, table, condition string) *Builder {
	b.inSet = false
	b.writeSep()
	b.writeString(joinType)
	b.writeString(" JOIN ")
	b.writeString(table)
	b.writeString(" ON ")
	b.writeString(condition)
	return b
}

// GroupBy adds a GROUP BY clause.
func (b *Builder) GroupBy(columns ...string) *Builder {
	b.inSet = false
	b.writeSep()
	b.writeString("GROUP BY ")
	for i, c := range columns {
		if i > 0 {
			b.writeString(", ")
		}
		b.writeString(c)
	}
	return b
}

// Having adds a HAVING clause.
func (b *Builder) Having(condition string, args ...any) *Builder {
	b.inSet = false
	b.writeSep()
	b.writeString("HAVING ")
	b.rewriteCondition(condition, len(args))
	b.appendArgs(args)
	return b
}

// Build returns the assembled SQL string and a defensive copy of collected arguments.
func (b *Builder) Build() (string, []any) {
	srcArgs := b.argsSlice()
	var args []any
	if len(srcArgs) > 0 {
		args = make([]any, len(srcArgs))
		copy(args, srcArgs)
	}
	raw := b.bufBytes()
	if !b.hasLimit && !b.hasOffset && b.returning == "" {
		return string(raw), args
	}

	var out []byte
	var stackBuf [256]byte
	extra := 0
	if b.hasLimit || b.hasOffset {
		extra += 48
	}
	if b.returning != "" {
		extra += len(b.returning) + 1
	}
	need := len(raw) + extra
	if need <= len(stackBuf) {
		out = stackBuf[:0]
	} else {
		out = make([]byte, 0, need)
	}
	out = append(out, raw...)

	if b.hasLimit {
		if len(out) > 0 {
			out = append(out, ' ')
		}
		out = append(out, "LIMIT "...)
		out = strconv.AppendInt(out, int64(b.limit), 10)
	} else if b.hasOffset {
		switch b.dialect {
		case "mysql":
			if len(out) > 0 {
				out = append(out, ' ')
			}
			out = append(out, "LIMIT 18446744073709551615"...)
		case "sqlite":
			if len(out) > 0 {
				out = append(out, ' ')
			}
			out = append(out, "LIMIT -1"...)
		}
	}
	if b.hasOffset {
		if len(out) > 0 {
			out = append(out, ' ')
		}
		out = append(out, "OFFSET "...)
		out = strconv.AppendInt(out, int64(b.offset), 10)
	}
	if b.returning != "" {
		if len(out) > 0 {
			out = append(out, ' ')
		}
		out = append(out, b.returning...)
	}

	return string(out), args
}

// pgSpecial marks bytes that require special handling during PostgreSQL
// placeholder rewriting.
var pgSpecial = [256]bool{
	'\'': true,
	'"':  true,
	'-':  true,
	'/':  true,
	'$':  true,
	'?':  true,
}

func isSimplePlaceholderBefore(s string, i int) bool {
	if i > 0 && isQuestionOperatorPrefixByte(s[i-1]) {
		return false
	}
	j := i - 1
	// Only skip horizontal whitespace; crossing a newline could land inside a
	// preceding "-- ..." line comment (e.g. "data -- foo =\n? 'k'").
	for j >= 0 && (s[j] == ' ' || s[j] == '\t') {
		j--
	}
	if j < 0 {
		return true
	}
	switch s[j] {
	case '=', ',', '(', '<', '>', '+', '*':
		return true
	}
	return false
}

// rewriteCondition appends condition s to b with parameter "?" tokens rewritten
// to dialect-specific placeholders.
// PostgreSQL overloads "?" as an operator character, so its path first skips
// quoted/commented text and only preserves a question mark as an operator when
// the surrounding significant tokens form an infix expression. A mismatch
// between detected placeholders and nArgs is recorded for Err; the parameter
// counter always advances by nArgs so numbering stays aligned with args.
func (b *Builder) rewriteCondition(s string, nArgs int) {
	if b.dialect != "postgresql" {
		// For mysql/sqlite "?" is already correct; just bump the counter.
		b.recordPlaceholderMismatch(s, countQuestionPlaceholders(s, b.dialect), nArgs)
		b.paramCount += nArgs
		b.writeString(s)
		return
	}
	// Even without arguments the condition is scanned: a "?" that is not a
	// PostgreSQL operator is a placeholder with no argument (a mismatch); the
	// text itself is returned unchanged in that case.
	base := b.paramCount
	found := 0
	copyStart := 0
	for i := 0; i < len(s); {
		c := s[i]
		if !pgSpecial[c] {
			if isIdentByte(c) {
				i += identifierLen(s[i:])
			} else {
				i++
			}
			continue
		}
		switch c {
		case '\'':
			i += quotedTokenLen(s[i:], '\'', isPostgresEscapeString(s, i))
		case '"':
			i += quotedTokenLen(s[i:], '"', false)
		case '-':
			if i+1 < len(s) && s[i+1] == '-' {
				i += lineCommentLen(s[i:])
			} else {
				i++
			}
		case '/':
			if i+1 < len(s) && s[i+1] == '*' {
				i += blockCommentLen(s[i:])
			} else {
				i++
			}
		case '$':
			if tag := dollarQuoteTag(s[i:]); tag != "" {
				i += dollarQuotedTokenLen(s[i:], tag)
			} else {
				i++
			}
		case '?':
			if !isSimplePlaceholderBefore(s, i) && isPostgresQuestionOperator(s, i) {
				i++
				continue
			}
			found++
			if found <= nArgs {
				if i > copyStart {
					b.writeString(s[copyStart:i])
				}
				b.writePlaceholder(base + found)
				copyStart = i + 1
			}
			i++
		}
	}
	if copyStart < len(s) {
		b.writeString(s[copyStart:])
	}
	b.recordPlaceholderMismatch(s, found, nArgs)
	b.paramCount = base + nArgs
}

var nonPGSpecial = [256]bool{
	'\'': true,
	'"':  true,
	'`':  true,
	'[':  true,
	'-':  true,
	'#':  true,
	'/':  true,
	'?':  true,
	':':  true,
	'@':  true,
	'$':  true,
}

// countQuestionPlaceholders counts "?" outside string literals, quoted
// identifiers and comments for MySQL/SQLite.
func countQuestionPlaceholders(s, dialect string) int {
	count := 0
	mysql := dialect == "mysql"
	for i := 0; i < len(s); {
		c := s[i]
		if !nonPGSpecial[c] {
			i++
			continue
		}
		switch c {
		case '\'', '"':
			i += quotedTokenLen(s[i:], c, mysql)
		case '`':
			i += quotedTokenLen(s[i:], '`', false)
		case '[':
			if !mysql {
				if end := strings.IndexByte(s[i:], ']'); end >= 0 {
					i += end + 1
				} else {
					i = len(s)
				}
			} else {
				i++
			}
		case '-':
			if i+1 < len(s) && s[i+1] == '-' {
				i += lineCommentLen(s[i:])
			} else {
				i++
			}
		case '#':
			if mysql {
				i += lineCommentLen(s[i:])
			} else {
				i++
			}
		case '/':
			if i+1 < len(s) && s[i+1] == '*' {
				if end := strings.Index(s[i+2:], "*/"); end >= 0 {
					i += end + 4
				} else {
					i = len(s)
				}
			} else {
				i++
			}
		case '?':
			if i+1 < len(s) && s[i+1] >= '0' && s[i+1] <= '9' {
				return -1 // numbered parameter (?NNN) may be reused
			}
			count++
			i++
		case ':', '@', '$':
			if !mysql && i+1 < len(s) && isNamedParamStart(s[i+1]) {
				return -1 // SQLite named parameter
			}
			i++
		}
	}
	return count
}

// isNamedParamStart reports whether ch can start a SQLite named parameter
// name (after ':', '@' or '$').
func isNamedParamStart(ch byte) bool {
	return ch == '_' || ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z'
}

// identifierLen returns the length of the identifier or keyword at the start
// of s, including "$" characters after the first byte.
func identifierLen(s string) int {
	n := 1
	for n < len(s) && (isIdentByte(s[n]) || s[n] == '$') {
		n++
	}
	return n
}

func quotedTokenLen(s string, quote byte, backslashEscapes bool) int {
	for i := 1; i < len(s); i++ {
		if backslashEscapes && s[i] == '\\' && i+1 < len(s) {
			i++
			continue
		}
		if s[i] != quote {
			continue
		}
		if i+1 < len(s) && s[i+1] == quote {
			i++
			continue
		}
		return i + 1
	}
	return len(s)
}

func isPostgresEscapeString(s string, quotePos int) bool {
	if quotePos == 0 || s[quotePos-1] != 'E' && s[quotePos-1] != 'e' {
		return false
	}
	return quotePos == 1 || !isIdentByte(s[quotePos-2])
}

func lineCommentLen(s string) int {
	if idx := strings.IndexByte(s, '\n'); idx >= 0 {
		return idx + 1
	}
	return len(s)
}

func blockCommentLen(s string) int {
	depth := 0
	for i := 0; i < len(s)-1; i++ {
		switch s[i : i+2] {
		case "/*":
			depth++
			i++
		case "*/":
			depth--
			i++
			if depth == 0 {
				return i + 1
			}
		}
	}
	return len(s)
}

// dollarQuoteTag returns the opening $tag$ (or $$) at the start of s. A tag
// follows identifier rules without "$" and cannot start with a digit, so
// positional parameters such as $1 never open a dollar quote.
func dollarQuoteTag(s string) string {
	if len(s) < 2 || s[0] != '$' {
		return ""
	}
	if s[1] >= '0' && s[1] <= '9' {
		return ""
	}
	for i := 1; i < len(s); i++ {
		if s[i] == '$' {
			return s[:i+1]
		}
		if !isIdentByte(s[i]) {
			return ""
		}
	}
	return ""
}

func dollarQuotedTokenLen(s, tag string) int {
	if idx := strings.Index(s[len(tag):], tag); idx >= 0 {
		return len(tag) + idx + len(tag)
	}
	return len(s)
}

func isPostgresQuestionOperator(s string, i int) bool {
	// Include safe operator prefixes such as @? and #?, plus every valid
	// PostgreSQL operator suffix such as ?#, ?-, and ?-|. Delimiters and
	// comments are handled by the token lookaround below.
	start := i
	for start > 0 && isQuestionOperatorPrefixByte(s[start-1]) {
		start--
	}
	end := i + 1
	for end < len(s) && isPostgresOperatorByte(s[end]) {
		if strings.HasPrefix(s[end:], "--") || strings.HasPrefix(s[end:], "/*") {
			break
		}
		end++
	}

	prev, ok := previousSignificantToken(s, start)
	if !ok || !tokenCanEndValue(s, prev, 0) {
		return false
	}
	next, ok := nextSignificantToken(s, end)
	return ok && tokenCanStartValue(s, next)
}

type sqlTokenKind uint8

const (
	tokenOther sqlTokenKind = iota
	tokenWord
	tokenValue
	tokenOperator
	tokenLeftParen
	tokenRightParen
	tokenLeftBracket
	tokenRightBracket
)

type sqlToken struct {
	kind       sqlTokenKind
	start, end int
}

func previousSignificantToken(s string, before int) (sqlToken, bool) {
	var last sqlToken
	found := false
	for pos := 0; pos < before; {
		tok, ok := nextSignificantToken(s[:before], pos)
		if !ok {
			break
		}
		last = tok
		found = true
		pos = tok.end
	}
	return last, found
}

func nextSignificantToken(s string, from int) (sqlToken, bool) {
	for from < len(s) {
		switch {
		case isSpaceByte(s[from]):
			from++
		case strings.HasPrefix(s[from:], "--"):
			from += lineCommentLen(s[from:])
		case strings.HasPrefix(s[from:], "/*"):
			from += blockCommentLen(s[from:])
		default:
			goto token
		}
	}
	return sqlToken{}, false

token:
	start := from
	switch s[from] {
	case '\'':
		from += quotedTokenLen(s[from:], '\'', isPostgresEscapeString(s, from))
		return sqlToken{kind: tokenValue, start: start, end: from}, true
	case '"':
		from += quotedTokenLen(s[from:], '"', false)
		return sqlToken{kind: tokenValue, start: start, end: from}, true
	case '$':
		if tag := dollarQuoteTag(s[from:]); tag != "" {
			from += dollarQuotedTokenLen(s[from:], tag)
			return sqlToken{kind: tokenValue, start: start, end: from}, true
		}
		if from+1 < len(s) && s[from+1] >= '0' && s[from+1] <= '9' {
			// Positional parameter such as $1.
			for from++; from < len(s) && s[from] >= '0' && s[from] <= '9'; from++ {
			}
			return sqlToken{kind: tokenValue, start: start, end: from}, true
		}
	case '(':
		return sqlToken{kind: tokenLeftParen, start: start, end: from + 1}, true
	case ')':
		return sqlToken{kind: tokenRightParen, start: start, end: from + 1}, true
	case '[':
		return sqlToken{kind: tokenLeftBracket, start: start, end: from + 1}, true
	case ']':
		return sqlToken{kind: tokenRightBracket, start: start, end: from + 1}, true
	}

	if isIdentByte(s[from]) {
		from += identifierLen(s[from:])
		return sqlToken{kind: tokenWord, start: start, end: from}, true
	}
	if isPostgresOperatorByte(s[from]) {
		for from++; from < len(s) && isPostgresOperatorByte(s[from]); from++ {
			if strings.HasPrefix(s[from:], "--") || strings.HasPrefix(s[from:], "/*") {
				break
			}
		}
		return sqlToken{kind: tokenOperator, start: start, end: from}, true
	}
	return sqlToken{kind: tokenOther, start: start, end: from + 1}, true
}

// isOperandPrefixKeyword reports reserved (or column-name) keywords that are
// always followed by an operand. Non-reserved keywords that are valid column
// names (ROWS, RANGE, FIRST, NEXT, ZONE, PARTITION...) are not listed here;
// see isContextualOperandPrefixKeyword.
func isOperandPrefixKeyword(word string) bool {
	switch word {
	case "ALL", "AND", "AS", "BETWEEN", "BY", "CASE", "DEFAULT", "DISTINCT", "ELSE", "EXISTS", "FETCH", "FROM", "GROUP", "HAVING", "ILIKE", "IN", "IS", "LIKE", "LIMIT", "NOT", "OFFSET", "ON", "OR", "ORDER", "RETURNING", "SELECT", "SET", "SOME", "THEN", "USING", "VALUES", "WHEN", "WHERE":
		return true
	default:
		return false
	}
}

// isContextualOperandPrefixKeyword reports whether a non-reserved keyword at
// tok acts as a keyword that precedes an operand, judged by the token before
// it: FETCH FIRST|NEXT ?, AT TIME ZONE ?, and window frames such as
// "ORDER BY x ROWS ? PRECEDING" or "OVER (RANGE ? PRECEDING)". Otherwise the
// word is an ordinary column name, e.g. `rows ? 'k'`.
func isContextualOperandPrefixKeyword(s string, tok sqlToken, word string, depth int) bool {
	switch word {
	case "FIRST", "NEXT", "ZONE", "ROWS", "RANGE", "GROUPS":
	default:
		return false
	}
	prev, ok := previousSignificantToken(s, tok.start)
	if !ok {
		return false
	}
	prevWord := ""
	if prev.kind == tokenWord {
		prevWord = strings.ToUpper(s[prev.start:prev.end])
	}
	switch word {
	case "FIRST", "NEXT":
		return prevWord == "FETCH"
	case "ZONE":
		return prevWord == "TIME"
	default: // ROWS, RANGE, GROUPS
		if prev.kind == tokenLeftParen {
			before, ok := previousSignificantToken(s, prev.start)
			return ok && before.kind == tokenWord && strings.EqualFold(s[before.start:before.end], "OVER")
		}
		// A frame clause directly follows a value (ORDER BY expression or
		// window name); a column name never does.
		return depth < 4 && tokenCanEndValue(s, prev, depth+1)
	}
}

func tokenCanEndValue(s string, tok sqlToken, depth int) bool {
	switch tok.kind {
	case tokenValue, tokenRightParen, tokenRightBracket:
		return true
	case tokenWord:
		word := strings.ToUpper(s[tok.start:tok.end])
		return !isOperandPrefixKeyword(word) && !isContextualOperandPrefixKeyword(s, tok, word, depth)
	default:
		return false
	}
}

func isQuantifierKeyword(word string) bool {
	switch word {
	case "ALL", "ANY", "SOME":
		return true
	default:
		return false
	}
}

func tokenCanStartValue(s string, tok sqlToken) bool {
	switch tok.kind {
	case tokenValue, tokenLeftParen, tokenLeftBracket:
		return true
	case tokenWord:
		word := strings.ToUpper(s[tok.start:tok.end])
		if isQuantifierKeyword(word) {
			// ALL/SOME/ANY directly after an operator form a quantified
			// comparison such as `data ? ALL (ARRAY['a','b'])`, which is
			// only valid when the quantifier is followed by a parenthesized
			// subquery or array expression.
			after, ok := nextSignificantToken(s, tok.end)
			return ok && after.kind == tokenLeftParen
		}
		return !isOperandPrefixKeyword(word)
	case tokenOperator:
		return s[tok.start:tok.end] == "?"
	default:
		return false
	}
}

func isQuestionOperatorPrefixByte(ch byte) bool {
	switch ch {
	case '~', '!', '@', '#', '%', '^', '&', '|':
		return true
	default:
		return false
	}
}

func isPostgresOperatorByte(ch byte) bool {
	switch ch {
	case '+', '-', '*', '/', '<', '>', '=', '~', '!', '@', '#', '%', '^', '&', '|', '`', '?':
		return true
	default:
		return false
	}
}

func isIdentByte(ch byte) bool {
	return ch == '_' || ch >= '0' && ch <= '9' || ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= 0x80
}

func isSpaceByte(ch byte) bool {
	switch ch {
	case ' ', '\t', '\n', '\r', '\f':
		return true
	default:
		return false
	}
}

// QuoteIdent quotes identifier parts for the given dialect.
// PostgreSQL/SQLite: "schema"."table"
// MySQL: `schema`.`table`
func QuoteIdent(dialect string, parts ...string) string {
	if len(parts) == 0 {
		return ""
	}
	var q byte = '"'
	if dialect == "mysql" {
		q = '`'
	}
	var sb strings.Builder
	total := len(parts) * 3
	for _, p := range parts {
		total += len(p)
	}
	sb.Grow(total)
	for i, p := range parts {
		if i > 0 {
			sb.WriteByte('.')
		}
		sb.WriteByte(q)
		for j := 0; j < len(p); j++ {
			c := p[j]
			if c == 0 {
				continue
			}
			if c == q {
				sb.WriteByte(q)
			}
			sb.WriteByte(c)
		}
		sb.WriteByte(q)
	}
	return sb.String()
}

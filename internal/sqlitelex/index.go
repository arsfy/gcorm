// Package sqlitelex recognizes the lexical boundaries of SQLite index SQL.
package sqlitelex

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// IndexPredicate finds WHERE after the indexed columns. Quoted names,
// comments, and expressions can themselves contain parentheses or WHERE.
func IndexPredicate(ddl string) string {
	depth := 0
	keysEnd := false
	for i := 0; i < len(ddl); {
		switch {
		case strings.HasPrefix(ddl[i:], "--"):
			end := strings.IndexByte(ddl[i:], '\n')
			if end < 0 {
				return ""
			}
			i += end + 1
		case strings.HasPrefix(ddl[i:], "/*"):
			end := strings.Index(ddl[i+2:], "*/")
			if end < 0 {
				return ""
			}
			i += end + 4
		case keysEnd:
			r, size := utf8.DecodeRuneInString(ddl[i:])
			if unicode.IsSpace(r) {
				i += size
				continue
			}
			if len(ddl[i:]) <= len("WHERE") || !strings.EqualFold(ddl[i:i+len("WHERE")], "WHERE") {
				return ""
			}
			tail := ddl[i+len("WHERE"):]
			r, _ = utf8.DecodeRuneInString(tail)
			if r == '_' || r == '$' || unicode.IsLetter(r) || unicode.IsDigit(r) || r >= utf8.RuneSelf && !unicode.IsSpace(r) {
				return ""
			}
			return strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(tail), ";"))
		case ddl[i] == '\'' || ddl[i] == '"' || ddl[i] == '`' || ddl[i] == '[':
			end, ok := quotedEnd(ddl, i)
			if !ok {
				return ""
			}
			i = end
		case ddl[i] == '(':
			depth++
			i++
		case ddl[i] == ')':
			depth--
			keysEnd = depth == 0
			i++
		default:
			i++
		}
	}
	return ""
}

func quotedEnd(sql string, start int) (int, bool) {
	quote := sql[start]
	if quote == '[' {
		quote = ']'
	}
	for i := start + 1; i < len(sql); i++ {
		if sql[i] != quote {
			continue
		}
		if quote != ']' && i+1 < len(sql) && sql[i+1] == quote {
			i++
			continue
		}
		return i + 1, true
	}
	return len(sql), false
}

// CheckPredicate validates expression boundaries without interpreting any
// identifiers or operators. SQLite does not recognize PostgreSQL dollar
// quotes or backslash escapes in single-quoted strings.
func CheckPredicate(src string) error {
	if strings.IndexByte(src, 0) >= 0 {
		return fmt.Errorf("SQLite predicate contains NUL")
	}
	depth := 0
	for i := 0; i < len(src); i++ {
		switch src[i] {
		case '\'', '"', '`', '[':
			end, ok := quotedEnd(src, i)
			if !ok {
				return fmt.Errorf("unclosed SQLite quote at byte %d", i)
			}
			i = end - 1
		case '(':
			depth++
		case ')':
			depth--
			if depth < 0 {
				return fmt.Errorf("unmatched closing parenthesis")
			}
		case ';':
			return fmt.Errorf("SQLite predicate contains a statement delimiter")
		case '-', '/':
			if strings.HasPrefix(src[i:], "--") || strings.HasPrefix(src[i:], "/*") {
				return fmt.Errorf("SQLite predicate must not contain comments")
			}
		}
	}
	if depth != 0 {
		return fmt.Errorf("unclosed parenthesis")
	}
	return nil
}

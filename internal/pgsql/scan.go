// Package pgsql handles lexical boundaries in trusted PostgreSQL source.
// It does not validate SQL semantics or sandbox the SQL it processes.
package pgsql

import (
	"fmt"
	"strings"
)

// Token spans a word, quoted literal or identifier, comment, or punctuation.
type Token struct {
	Text       string
	Start, End int
	Comment    bool
	Continued  bool // single-quoted continuation after a newline
	escape     bool // E'...' or one of its continuations
}

func wordStart(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_' || c >= 128
}
func wordPart(c byte) bool { return wordStart(c) || c >= '0' && c <= '9' }

// Scan assumes standard_conforming_strings=on, with explicit E'...' escapes.
func Scan(src string, visit func(Token) error) error {
	if strings.IndexByte(src, 0) >= 0 {
		return fmt.Errorf("SQL contains NUL")
	}
	quoteEnd, wasEscape := -1, false
	for i := 0; i < len(src); {
		start := i
		c := src[i]
		i++
		comment, continued, escape := false, false, false
		switch {
		case strings.ContainsRune(" \t\r\n\f", rune(c)):
			continue
		case strings.HasPrefix(src[start:], "--"):
			comment = true
			for i < len(src) && src[i] != '\n' && src[i] != '\r' {
				i++
			}
		case strings.HasPrefix(src[start:], "/*"):
			comment = true
			i++
			depth := 1
			for i < len(src) && depth > 0 {
				switch {
				case strings.HasPrefix(src[i:], "/*"):
					depth++
					i += 2
				case strings.HasPrefix(src[i:], "*/"):
					depth--
					i += 2
				default:
					i++
				}
			}
			if depth != 0 {
				return fmt.Errorf("unclosed SQL comment at byte %d", start)
			}
		case c == '\'' || c == '"' || (c == 'E' || c == 'e') && i < len(src) && src[i] == '\'':
			// PostgreSQL carries E-string semantics into plain quoted
			// continuations separated by a newline, including -- comments.
			continued = c == '\'' && quoteEnd >= 0 && strings.ContainsAny(src[quoteEnd:start], "\r\n")
			escape = c == 'E' || c == 'e' || continued && wasEscape
			if c == 'E' || c == 'e' {
				c = '\''
				i++
			}
			for {
				if i >= len(src) {
					return fmt.Errorf("unclosed SQL quote at byte %d", start)
				}
				if escape && src[i] == '\\' {
					i += 2
					continue
				}
				i++
				if src[i-1] == c {
					if i < len(src) && src[i] == c {
						i++
						continue
					}
					break
				}
			}
		case c == '$' && i < len(src) && (src[i] == '$' || wordStart(src[i])):
			j := i
			for j < len(src) && wordPart(src[j]) {
				j++
			}
			if j < len(src) && src[j] == '$' {
				tag := src[start : j+1]
				end := strings.Index(src[j+1:], tag)
				if end < 0 {
					return fmt.Errorf("unclosed SQL dollar quote at byte %d", start)
				}
				i = j + 1 + end + len(tag)
			}
		case wordStart(c):
			for i < len(src) && (wordPart(src[i]) || src[i] == '$') {
				i++
			}
		}
		if c == '\'' {
			quoteEnd, wasEscape = i, escape
		} else if !comment || c != '-' {
			quoteEnd = -1
		}
		if err := visit(Token{Text: src[start:i], Start: start, End: i, Comment: comment, Continued: continued, escape: escape}); err != nil {
			return err
		}
	}
	return nil
}

// CheckExpression ensures a SQL fragment stays within its enclosing DDL.
// Comments are excluded so trailing comments cannot hide a closing delimiter.
func CheckExpression(src string) error {
	depth := 0
	err := Scan(src, func(t Token) error {
		if t.Comment || t.Text == ";" {
			return fmt.Errorf("SQL expression must not contain comments or statement delimiters")
		}
		switch t.Text {
		case "(":
			depth++
		case ")":
			depth--
			if depth < 0 {
				return fmt.Errorf("unmatched closing parenthesis")
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if depth != 0 {
		return fmt.Errorf("unclosed parenthesis")
	}
	return nil
}

// CalledName returns the first matching call, ignoring comments and SQL
// literals. Matching by unqualified name conservatively covers overloads.
func CalledName(expr string, names map[string]bool) string {
	if expr == "" || len(names) == 0 {
		return ""
	}
	var prev, found string
	_ = Scan(expr, func(t Token) error {
		if t.Comment || found != "" {
			return nil
		}
		if t.Text == "(" && names[prev] {
			found = prev
		}
		prev = strings.ToLower(t.Text)
		if t.Text[0] == '"' {
			prev = strings.ReplaceAll(t.Text[1:len(t.Text)-1], `""`, `"`)
		}
		return nil
	})
	return found
}

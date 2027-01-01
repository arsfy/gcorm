package migrate

import "strings"

type sqlSplitter struct {
	script, delimiter              string
	mysql, noBackslash, ansiQuotes bool
}

func splitSQLStatements(script, dialect string) []string {
	s := sqlSplitter{script: script, mysql: dialect == "mysql"}
	var stmts []string
	for stmt, ok := s.next(); ok; stmt, ok = s.next() {
		stmts = append(stmts, stmt)
	}
	return stmts
}

// Read only one statement at a time. A MySQL SET can change the quoting
// rules for the very next statement, even inside a DELIMITER block.
func (s *sqlSplitter) next() (string, bool) {
	script, mysql := s.script, s.mysql
	if s.delimiter == "" {
		s.delimiter = ";"
	}
	start := -1
	const (
		initial = iota
		create
		trigger
		body
		afterSemi
		ordinary
	)
	state := initial
	for i := 0; i < len(script); {
		c := script[i]
		if c <= ' ' {
			i++
			continue
		}
		// Skip comments while scanning, but keep those inside statements
		// (including the generated trigger ownership marker).
		if mysql && c == '#' || strings.HasPrefix(script[i:], "--") && (!mysql || i+2 == len(script) || script[i+2] <= ' ') {
			end := strings.IndexByte(script[i:], '\n')
			if end < 0 {
				break
			}
			i += end + 1
			continue
		}
		if strings.HasPrefix(script[i:], "/*") {
			// Versioned MySQL comments are executable, including when the
			// whole statement is inside the comment. Let the server decide.
			if mysql && start < 0 && strings.HasPrefix(script[i:], "/*!") {
				start, state = i, ordinary
			}
			end := strings.Index(script[i+2:], "*/")
			if end < 0 {
				break
			}
			i += end + 4
			continue
		}
		if strings.HasPrefix(script[i:], s.delimiter) {
			if state == body || state == afterSemi {
				state = afterSemi
			} else if start >= 0 {
				// TrimSpace also recognizes non-ASCII spaces tokenized as words.
				if stmt := strings.TrimSpace(script[start:i]); stmt != "" {
					s.script = script[i+len(s.delimiter):]
					return stmt, true
				}
				start, state = -1, initial
			}
			i += len(s.delimiter)
			continue
		}

		// Read one token. Quoted strings and identifiers never count as
		// keywords, including when they contain a delimiter.
		token := i
		switch {
		case c == '\'' || c == '"' || c == '`' || !mysql && c == '[':
			escaped := mysql && !s.noBackslash && (c == '\'' || c == '"' && !s.ansiQuotes)
			i = sqlQuoteEnd(script, i, escaped)
		case sqlWordByte(c):
			for i < len(script) && sqlWordByte(script[i]) {
				i++
			}
		default:
			i++
		}
		word := script[token:i]
		if start < 0 {
			// MySQL's DELIMITER is a client directive. The generator uses
			// it for compound triggers, with a body-specific delimiter.
			if mysql && strings.EqualFold(word, "DELIMITER") {
				line, _, _ := strings.Cut(script[i:], "\n")
				if d := strings.TrimSpace(line); d != "" {
					s.delimiter = d
					i += len(line)
					continue
				}
			}
			start = token
		}
		switch state {
		case initial:
			state = ordinary
			if s.delimiter == ";" && strings.EqualFold(word, "CREATE") {
				state = create
			}
		case create:
			switch {
			case strings.EqualFold(word, "TRIGGER"):
				state = trigger
			case !strings.EqualFold(word, "TEMP") && !strings.EqualFold(word, "TEMPORARY"):
				state = ordinary
			}
		case trigger:
			if strings.EqualFold(word, "BEGIN") {
				state = body
			}
		case afterSemi:
			// SQLite closes a trigger with "; END", so CASE ... END
			// inside a statement cannot end the trigger.
			state = body
			if strings.EqualFold(word, "END") {
				state = ordinary
			}
		}
	}
	s.script = ""
	if start < 0 {
		return "", false
	}
	stmt := strings.TrimSpace(script[start:])
	return stmt, stmt != ""
}

func sqlWordByte(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c >= 0x80
}

func sqlQuoteEnd(script string, i int, escaped bool) int {
	quote := script[i]
	if quote == '[' {
		quote = ']'
	}
	for i++; i < len(script); i++ {
		if escaped && script[i] == '\\' && i+1 < len(script) {
			i++
			continue
		}
		if script[i] == quote {
			if quote != ']' && i+1 < len(script) && script[i+1] == quote {
				i++
				continue
			}
			return i + 1
		}
	}
	return len(script)
}

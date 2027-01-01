package migrate

import "strings"

// PostgreSQL uses postgresScript. SQLite and MySQL have different quoting
// rules, especially for a backslash immediately before a closing quote.
func splitSQLStatements(script, dialect string) []string {
	mysql := dialect == "mysql"
	delimiter := ";"
	var stmts []string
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
	finish := func(end int) {
		if start >= 0 {
			stmts = append(stmts, strings.TrimSpace(script[start:end]))
		}
		start, state = -1, initial
	}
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
			end := strings.Index(script[i+2:], "*/")
			if end < 0 {
				break
			}
			i += end + 4
			continue
		}
		if strings.HasPrefix(script[i:], delimiter) {
			if state == body || state == afterSemi {
				state = afterSemi
			} else {
				finish(i)
			}
			i += len(delimiter)
			continue
		}

		// Read one token. Quoted strings and identifiers never count as
		// keywords, including when they contain a delimiter.
		token := i
		switch {
		case c == '\'' || c == '"' || c == '`' || !mysql && c == '[':
			i = sqlQuoteEnd(script, i, mysql)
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
					delimiter = d
					i += len(line)
					continue
				}
			}
			start = token
		}
		switch state {
		case initial:
			state = ordinary
			if delimiter == ";" && strings.EqualFold(word, "CREATE") {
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
	finish(len(script))
	return stmts
}

func sqlWordByte(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c >= 0x80
}

func sqlQuoteEnd(script string, i int, mysql bool) int {
	quote := script[i]
	if quote == '[' {
		quote = ']'
	}
	for i++; i < len(script); i++ {
		if mysql && quote != '`' && script[i] == '\\' && i+1 < len(script) {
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

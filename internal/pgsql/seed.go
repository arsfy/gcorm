package pgsql

import (
	"fmt"
	"strings"
)

// SeedStatements accepts trusted DML scripts. SQL functions can themselves
// have arbitrary effects, so the caller must still trust every referenced file.
// Each statement executes separately inside the caller's transaction.
func SeedStatements(src string) ([]string, error) {
	var out []string
	start, depth := -1, 0
	var command string
	var header []string
	finish := func(end int) error {
		if start < 0 {
			return nil
		}
		if command == "WITH" {
			command = seedCommandAfterWith(header)
		}
		switch command {
		case "INSERT", "UPDATE", "DELETE", "MERGE":
		default:
			return fmt.Errorf("seed statement %d must be INSERT, UPDATE, DELETE or MERGE; transaction control is forbidden", len(out)+1)
		}
		out = append(out, strings.TrimSpace(src[start:end]))
		command = ""
		header = header[:0]
		start = -1
		return nil
	}
	err := Scan(src, func(t Token) error {
		if t.Comment {
			return nil
		}
		if t.Text == ";" {
			if depth != 0 {
				return fmt.Errorf("unexpected semicolon in seed at byte %d", t.Start)
			}
			return finish(t.Start)
		}
		if start < 0 {
			start = t.Start
			command = strings.ToUpper(t.Text)
		} else if command == "WITH" && depth == 0 {
			// A balanced parenthesized group contributes only its opening token.
			header = append(header, t.Text)
		}
		switch t.Text {
		case "(":
			depth++
		case ")":
			depth--
			if depth < 0 {
				return fmt.Errorf("unmatched parenthesis in seed")
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if depth != 0 {
		return nil, fmt.Errorf("unclosed parenthesis in seed")
	}
	if err := finish(len(src)); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("seed contains no DML")
	}
	return out, nil
}

// seedCommandAfterWith skips complete CTEs before reading the main verb.
// DML keywords are also legal names in CTE, SEARCH and CYCLE clauses.
func seedCommandAfterWith(tokens []string) string {
	take := func(word string) bool {
		if len(tokens) == 0 || !strings.EqualFold(tokens[0], word) {
			return false
		}
		tokens = tokens[1:]
		return true
	}
	name := func() bool {
		if len(tokens) == 0 || !(wordStart(tokens[0][0]) || tokens[0][0] == '"') {
			return false
		}
		tokens = tokens[1:]
		return true
	}
	columnsAndMark := func() bool {
		for {
			if !name() {
				return false
			}
			if !take(",") {
				return take("SET") && name()
			}
		}
	}
	take("RECURSIVE")
	for {
		if !name() {
			return ""
		}
		take("(") // optional column aliases
		if !take("AS") {
			return ""
		}
		if take("NOT") {
			if !take("MATERIALIZED") {
				return ""
			}
		} else {
			take("MATERIALIZED")
		}
		if !take("(") {
			return ""
		}
		if take("SEARCH") {
			if !(take("BREADTH") || take("DEPTH")) || !take("FIRST") || !take("BY") || !columnsAndMark() {
				return ""
			}
		}
		if take("CYCLE") {
			if !columnsAndMark() {
				return ""
			}
			if take("TO") {
				// Skip the mark and DEFAULT constants up to the reserved USING.
				for len(tokens) > 0 && !strings.EqualFold(tokens[0], "USING") {
					tokens = tokens[1:]
				}
			}
			if !take("USING") || !name() {
				return ""
			}
		}
		if !take(",") {
			if len(tokens) == 0 {
				return ""
			}
			return strings.ToUpper(tokens[0])
		}
	}
}

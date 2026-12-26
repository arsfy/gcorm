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
	with := false
	finish := func(end int) error {
		if start < 0 {
			return nil
		}
		switch command {
		case "INSERT", "UPDATE", "DELETE", "MERGE":
		default:
			return fmt.Errorf("seed statement %d must be INSERT, UPDATE, DELETE or MERGE; transaction control is forbidden", len(out)+1)
		}
		out = append(out, strings.TrimSpace(src[start:end]))
		command = ""
		with = false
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
			with = command == "WITH"
		} else if with && depth == 0 {
			switch word := strings.ToUpper(t.Text); word {
			case "SELECT", "INSERT", "UPDATE", "DELETE", "MERGE", "TABLE", "VALUES":
				command = word
				with = false
			}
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

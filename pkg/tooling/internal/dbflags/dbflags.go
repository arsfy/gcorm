// Package dbflags parses options for database commands without echoing
// unrecognized tokens, which may contain connection strings.
package dbflags

import (
	"fmt"
	"strings"
)

// Flags lists the options accepted by one command. Options require a value
// unless they are switches. Only repeated options may receive multiple values.
type Flags struct {
	Values   map[string]*string
	Switches map[string]*bool
	Repeated map[string]*[]string
}

// Parse rejects missing values and unknown flags before any database access.
// In particular, a preview flag must never be consumed as another flag's value.
func (f Flags) Parse(args []string) error {
	seen := make(map[*string]bool)
	for i := 0; i < len(args); i++ {
		flag, value, attached := strings.Cut(args[i], "=")
		if sw := f.Switches[flag]; sw != nil {
			if attached {
				return fmt.Errorf("%s does not accept a value", flag)
			}
			*sw = true
			continue
		}
		dst, list := f.Values[flag], f.Repeated[flag]
		if dst == nil && list == nil {
			return fmt.Errorf("unknown argument at position %d", i+1)
		}
		if !attached && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
			i++
			value = args[i]
		}
		if strings.TrimSpace(value) == "" {
			return fmt.Errorf("%s requires a non-empty value", flag)
		}
		if list != nil {
			*list = append(*list, value)
			continue
		}
		if seen[dst] {
			return fmt.Errorf("duplicate option %s", flag)
		}
		seen[dst] = true
		*dst = value
	}
	return nil
}

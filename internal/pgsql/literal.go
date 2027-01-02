package pgsql

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf16"
)

// StringValue decodes one scanned string fragment or identifier. Consumers
// that need the value of a continued string must join the fragments.
func (t Token) StringValue() (string, error) {
	s := t.Text
	switch {
	case t.escape:
		if !t.Continued {
			s = s[1:] // E prefix
		}
		return unescapeString(s[1 : len(s)-1])
	case strings.HasPrefix(s, "'"):
		return strings.ReplaceAll(s[1:len(s)-1], "''", "'"), nil
	case strings.HasPrefix(s, `"`):
		return strings.ReplaceAll(s[1:len(s)-1], `""`, `"`), nil
	case len(s) > 1 && s[0] == '$':
		n := strings.IndexByte(s[1:], '$') + 2
		return s[n : len(s)-n], nil
	}
	return s, nil
}

// PostgreSQL accepts variable-width octal and hex bytes and drops the
// backslash on unknown escapes. Go string unquoting has different rules.
func unescapeString(s string) (string, error) {
	if !strings.ContainsAny(s, `\'`) {
		return s, nil
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c != '\\' {
			b.WriteByte(c)
			if c == '\'' {
				i++ // doubled quote
			}
			continue
		}
		i++
		c = s[i] // Scan already checked the closing delimiter.
		switch c {
		case 'b', 'f', 'n', 'r', 't', 'v':
			b.WriteByte("\b\f\n\r\t\v"[strings.IndexByte("bfnrtv", c)])
		case '0', '1', '2', '3', '4', '5', '6', '7', 'x':
			base, width, digits := 8, 3, "01234567"
			if c == 'x' {
				base, width, digits = 16, 2, "0123456789abcdefABCDEF"
				i++
			}
			end := i
			for end < len(s) && end < i+width && strings.IndexByte(digits, s[end]) >= 0 {
				end++
			}
			if end == i {
				b.WriteByte('x') // no hex digit follows
			} else {
				n, _ := strconv.ParseUint(s[i:end], base, 16)
				b.WriteByte(byte(n))
			}
			i = end - 1
		case 'u', 'U':
			size := 4
			if c == 'U' {
				size = 8
			}
			if len(s)-i <= size {
				return "", fmt.Errorf("short PostgreSQL Unicode escape")
			}
			n, err := strconv.ParseUint(s[i+1:i+1+size], 16, 32)
			if err != nil {
				return "", fmt.Errorf("invalid PostgreSQL Unicode escape")
			}
			i += size
			r := rune(n)
			if r >= 0xd800 && r <= 0xdbff && i+6 < len(s) && strings.HasPrefix(s[i+1:], `\u`) {
				lo, err := strconv.ParseUint(s[i+3:i+7], 16, 16)
				if err == nil && lo >= 0xdc00 && lo <= 0xdfff {
					r = utf16.DecodeRune(r, rune(lo))
					i += 6
				}
			}
			b.WriteRune(r)
		default:
			b.WriteByte(c)
		}
	}
	return b.String(), nil
}

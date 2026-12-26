// Package sqlname shares identifier generation between schema validation and DDL.
package sqlname

import (
	"crypto/sha1"
	"encoding/hex"
	"strings"
	"unicode"
	"unicode/utf8"
)

// MaxIdentifierBytes is PostgreSQL's identifier limit (NAMEDATALEN - 1).
// MySQL allows 64 characters, so names within this limit fit every dialect.
const MaxIdentifierBytes = 63

// LimitIdentifier shortens a generated object name that exceeds
// MaxIdentifierBytes. Longer names keep a prefix, cut at a UTF-8 boundary,
// followed by "_" and the first 8 hex digits of the SHA-1 of the full name, so
// distinct long names stay distinct. Names within the limit are unchanged.
func LimitIdentifier(name string) string {
	if len(name) <= MaxIdentifierBytes {
		return name
	}
	sum := sha1.Sum([]byte(name))
	suffix := "_" + hex.EncodeToString(sum[:])[:8]
	return ClipUTF8(name, MaxIdentifierBytes-len(suffix)) + suffix
}

// ClipUTF8 returns the longest prefix of s within limit bytes that does not
// split a multi-byte UTF-8 sequence.
func ClipUTF8(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	for limit > 0 && !utf8.RuneStart(s[limit]) {
		limit--
	}
	return s[:limit]
}

// SnakeCase returns the physical name of an unmapped scalar field.
func SnakeCase(s string) string {
	// Already-lowercase ASCII column names need no transformation.
	i := 0
	for i < len(s) && s[i] < utf8.RuneSelf && (s[i] < 'A' || s[i] > 'Z') {
		i++
	}
	if i == len(s) {
		return s
	}
	var result strings.Builder
	result.Grow(len(s) + 1)
	result.WriteString(s[:i])
	for offset, r := range s[i:] {
		if unicode.IsUpper(r) && i+offset > 0 {
			result.WriteByte('_')
		}
		result.WriteRune(unicode.ToLower(r))
	}
	return result.String()
}

// Index returns the generated physical name of an index or unique key.
func Index(provider, table string, columns []string, unique bool) string {
	prefix := "idx_"
	if unique {
		prefix = "uq_"
	}
	name := prefix + table + "_" + strings.Join(columns, "_")
	if provider == "mysql" || provider == "sqlite" {
		return name
	}
	return LimitIdentifier(name)
}

// PrimaryKey returns the name PostgreSQL assigns to an unnamed primary key.
func PrimaryKey(table string) string {
	const suffix = "_pkey"
	return ClipUTF8(table, MaxIdentifierBytes-len(suffix)) + suffix
}

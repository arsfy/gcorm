package pgsql

import "strings"

// ScalarType returns a canonical, allowlisted SQL type or the empty string.
// No free-form modifiers, modes or user-defined types enter generated DDL.
func ScalarType(name string) string {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "int2", "smallint":
		return "smallint"
	case "int", "int4", "integer":
		return "integer"
	case "int8", "bigint":
		return "bigint"
	case "float4", "real":
		return "real"
	case "float8", "double precision":
		return "double precision"
	case "decimal", "numeric":
		return "numeric"
	case "bool", "boolean":
		return "boolean"
	case "varchar", "character varying":
		return "character varying"
	case "timestamp", "timestamp without time zone":
		return "timestamp without time zone"
	case "timestamptz", "timestamp with time zone":
		return "timestamp with time zone"
	case "time", "time without time zone":
		return "time without time zone"
	case "uuid", "bytea", "date", "json", "jsonb", "text", "interval":
		return strings.ToLower(strings.TrimSpace(name))
	}
	return ""
}

func ReturnType(name string) string {
	s := strings.ToLower(strings.TrimSpace(name))
	if s == "void" || s == "trigger" {
		return s
	}
	return ScalarType(s)
}

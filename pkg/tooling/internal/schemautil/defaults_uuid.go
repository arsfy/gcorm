package schemautil

import "regexp"

// Only a complete, parameterless UUID generator can be represented by uuid().
var uuidDefault = regexp.MustCompile(`(?i)^([a-z_][a-z_0-9]*\.)?(uuid|gen_random_uuid|uuid_generate_v4)\s*\(\s*\)$`)

func IsUUIDDefault(expr string) bool {
	return uuidDefault.MatchString(expr)
}

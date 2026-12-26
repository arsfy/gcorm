package sqlname

import "strings"

// Internal tables must stay out of both business schemas and catalog exports.
const (
	PushesTable     = "__gco_schema_pushes"
	MigrationsTable = "__gco_migrations"
	ObjectRegistry  = "__gco_objects"
	IndexRegistry   = "__gco_unmanaged_indexes"
	SeedTable       = "__gco_seeds"
)

// IsInternalTable reports whether name is reserved for the given provider.
// An omitted provider inherits the PostgreSQL default.
func IsInternalTable(provider, name string) bool {
	if provider == "sqlite" {
		name = strings.ToLower(name)
	}
	switch name {
	case PushesTable, MigrationsTable:
		return true
	case ObjectRegistry, IndexRegistry, SeedTable:
		return provider == "" || provider == "postgresql"
	default:
		return false
	}
}

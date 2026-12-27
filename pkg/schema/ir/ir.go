// Package ir defines the resolved intermediate representation (IR) of a GCORM
// schema. The IR is produced by the resolve stage and consumed by code generators.
package ir

import "github.com/arsfy/gcorm/pkg/schema/ast"

// Schema is the fully resolved schema graph, the output of the compiler pipeline.
type Schema struct {
	Live              bool `json:"-"` // Catalog observations can distinguish missing objects from omitted definitions.
	Datasource        *Datasource
	Generators        []*Generator
	Seeds             []*Seed     `json:",omitempty"`
	Functions         []*Function `json:",omitempty"`
	Models            []*Model
	Enums             []*Enum
	UnmanagedTriggers []DatabaseTrigger `json:"-"` // SQLite definitions retained during table rebuilds.
}

// Datasource holds the resolved database connection configuration.
type Datasource struct {
	Name     string
	Provider string   // "postgresql", "mysql", "sqlite"
	URL      string   // raw URL or env() reference
	URLIsEnv bool     // true if URL comes from env()
	EnvVar   string   // environment variable name if URLIsEnv
	Schema   string   // database schema/namespace
	Schemas  []string // configured database schemas/namespaces
	Span     ast.Span
}

// Generator holds the resolved code generation configuration.
type Generator struct {
	Name        string
	Provider    string
	Output      string
	Package     string
	EmitRuntime bool
	Features    *GeneratorFeatures `json:",omitempty"` // nil keeps the complete client
	SplitClient bool               `json:",omitempty"`
	Span        ast.Span
}

// GeneratorFeatures selects optional generated APIs. CRUD and transactions
// are always present. An explicit zero value selects only the core.
type GeneratorFeatures struct {
	Bulk, Relations, Upsert, Locking, Raw, Aggregate, GroupBy bool
}

// Model holds the resolved definition of a data model.
type Model struct {
	Name             string
	DBName           string // from @@map, defaults to model name
	Schema           string // from @@schema
	Fields           []*Field
	Relations        []*Relation
	Indexes          []*Index
	Checks           []*Check     `json:",omitempty"`
	UnmanagedIndexes []string     `json:",omitempty"`
	PrimaryKeyName   string       `json:"-"` // Catalog name, including custom names.
	UnsupportedKeys  []CatalogKey `json:"-"`

	Triggers          []*Trigger `json:",omitempty"`
	PrimaryKey        *PrimaryKey
	UniqueConstraints []*UniqueConstraint
	Span              ast.Span
}

// CatalogKey describes a live primary or unique constraint with attributes
// that the schema cannot express. The column list includes INCLUDE columns.
type CatalogKey struct {
	Name    string
	Reason  string
	Columns []string
}

// Check is a named PostgreSQL table constraint. Expressions use physical column names.
type Check struct {
	Name             string
	Expression       string
	Span             ast.Span
	Unsupported      string   `json:"-"`
	DependentColumns []string `json:"-"` // Live dependencies of an unrepresentable CHECK.
}

// Trigger describes a managed row-level trigger or an external catalog
// binding retained to protect the owning table and its UPDATE OF columns.
type Trigger struct {
	Name           string
	Timing         string   // BEFORE or AFTER.
	Events         []string `json:",omitempty"`
	Function       string   `json:",omitempty"` // Logical name for export.
	FunctionSchema string   `json:",omitempty"`
	FunctionName   string   `json:",omitempty"`
	Args           []string `json:",omitempty"`
	External       bool     `json:"-"`
	OID            int64    `json:"-"`
	Event          string   // INSERT, UPDATE, or DELETE.
	// Columns restricts an UPDATE trigger to updates of these columns
	// (UPDATE OF ...). Schemas hold field names; introspection holds column
	// names. Empty means any column.
	Columns          []string `json:",omitempty"`
	Source           string   `json:",omitempty"`
	Body             string   // Provider-specific SQL.
	NeedsReplacement bool     `json:"-"` // Live catalog behavior differs from the declaration.
}

// DatabaseTrigger is a live SQLite trigger defined outside GCORM.
type DatabaseTrigger struct {
	Table string
	Name  string
	SQL   string
}

// ProtectsIndex reports whether this table explicitly delegates the index.
func (m *Model) ProtectsIndex(name string) bool {
	if m != nil {
		for _, n := range m.UnmanagedIndexes {
			if n == name {
				return true
			}
		}
	}
	return false
}

// TableName returns the database table name (DBName if set, otherwise Name).
func (m *Model) TableName() string {
	if m.DBName != "" {
		return m.DBName
	}
	return m.Name
}

// ScalarFields returns only non-relation fields.
func (m *Model) ScalarFields() []*Field {
	var out []*Field
	for _, f := range m.Fields {
		if f.Type != FieldKindRelation {
			out = append(out, f)
		}
	}
	return out
}

// Field holds the resolved definition of a single model field.
type Field struct {
	Name        string
	DBName      string // from @map, defaults to field name
	Type        FieldKind
	ScalarType  string // "String", "Int", etc. for scalar fields
	EnumType    string // enum name for enum fields
	ModelType   string // model name for relation fields
	IsOptional  bool
	IsList      bool
	IsID        bool   // has @id
	IsUnique    bool   // has @unique
	IsUpdatedAt bool   // has @updatedAt
	Identity    string `json:",omitempty"` // Explicit PostgreSQL mode: Always or ByDefault.
	// IsGenerated marks a database-generated (computed) column discovered by
	// introspection, e.g. PostgreSQL GENERATED ALWAYS AS (...) STORED. Its
	// expression is carried in Default as dbgenerated("<expr>"). Generated
	// columns are read-only: clients must never write them and migrations must
	// not try to ALTER their default.
	IsGenerated bool `json:",omitempty"`
	Default     *DefaultValue
	NativeType  *NativeType // from @db.*
	Span        ast.Span
}

// ReadOnly reports whether ordinary client writes must omit this column.
func (f *Field) ReadOnly() bool { return f.IsGenerated || f.Identity == "Always" }

// FieldKind classifies a field's type category.
type FieldKind int

const (
	FieldKindScalar   FieldKind = iota // built-in scalar type
	FieldKindEnum                      // references an enum
	FieldKindRelation                  // references another model
)

// DefaultValue holds the resolved @default value for a field.
type DefaultValue struct {
	IsFunction bool
	FuncName   string // e.g. "uuid", "now", "autoincrement"
	FuncArgs   []string
	Value      string // literal value for non-function defaults
	IsArray    bool
	ArrayValue []string
	IsString   bool
	IsNumber   bool
	IsBool     bool
}

// NativeType holds a provider-specific type annotation from @db.*.
type NativeType struct {
	Name string   // e.g. "VarChar"
	Args []string // e.g. ["255"]
}

// Relation holds the resolved relationship between two models.
type Relation struct {
	Name           string // relation name (optional)
	ConstraintName string // database foreign key constraint name, when known
	Field          *Field // the field that declared @relation
	Type           RelationType
	FromModel      string
	ToModel        string
	Fields         []string // local fields (from `fields:`)
	References     []string // remote fields (from `references:`)
	OnDelete       string
	OnUpdate       string
}

// RelationType classifies the cardinality of a relation.
type RelationType int

const (
	RelationOneToOne RelationType = iota
	RelationOneToMany
	RelationManyToOne
	RelationManyToMany
)

// Index holds a resolved model-level index (@@index or @@unique).
type Index struct {
	Name             string
	Fields           []string
	Columns          []IndexColumn
	Where            string
	DependentColumns []string `json:"-"` // Live dependencies, including predicates and INCLUDE columns.
	Unsupported      string   `json:"-"` // Catalog features that a rebuild would lose.
	IsUnique         bool
	Span             ast.Span
}

// IndexColumn holds per-column options for a model-level index.
type IndexColumn struct {
	Field      string
	Expression string // Raw database index expression, e.g. lower(email); replaces Field when set
	Sort       string // "ASC" or "DESC"
	Nulls      string // "FIRST" or "LAST"
	OpClass    string // PostgreSQL operator class, e.g. int8_ops
	Collation  string // Collation name, e.g. pg_catalog.default
}

// PrimaryKey holds the resolved primary key for a model.
type PrimaryKey struct {
	Fields      []string
	IsComposite bool
}

// UniqueConstraint holds a resolved model-level unique constraint (@@unique).
type UniqueConstraint struct {
	Name   string
	Fields []string
}

// Enum holds the resolved definition of an enumeration type.
type Enum struct {
	Name   string
	DBName string // from @@map
	Values []*EnumValue
	Span   ast.Span
}

// EnumValue holds a single resolved enum member.
type EnumValue struct {
	Name   string
	DBName string // from @map
}

// DialectType holds dialect-specific type information.
type DialectType struct {
	SQLType    string
	GoType     string
	NullGoType string
	IsNullable bool
}

// GenerationManifest records what was generated and from what.
type GenerationManifest struct {
	SchemaFiles []string
	Models      []string
	Enums       []string
	Generator   string
	Output      string
	Package     string
}

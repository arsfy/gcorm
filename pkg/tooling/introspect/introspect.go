// Package introspect implements the `gco introspect` command for generating
// schema files from an existing database.
package introspect

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"

	"github.com/arsfy/gcorm/pkg/schema/ast"
	"github.com/arsfy/gcorm/pkg/schema/formatter"
	"github.com/arsfy/gcorm/pkg/schema/ir"
	"github.com/arsfy/gcorm/pkg/tooling/dbpush"
	"github.com/arsfy/gcorm/pkg/tooling/internal/dbflags"
	"github.com/arsfy/gcorm/pkg/tooling/internal/schemautil"
	"github.com/arsfy/gcorm/pkg/tooling/migrate"
)

// TableInfo represents a database table discovered during introspection.
type TableInfo struct {
	DBName           string // Physical name when Name disambiguates tables across schemas.
	LogicalName      string // Optional original model name from --schema.
	Name             string
	Schema           string // database schema/namespace
	Columns          []ColumnInfo
	Indexes          []IndexInfo
	FKs              []ForeignKeyInfo
	Triggers         []*ir.Trigger
	Checks           []*ir.Check
	UnmanagedIndexes []string
	UnsupportedKeys  []ir.CatalogKey
}

// ColumnInfo describes a single database column.
type ColumnInfo struct {
	Name         string
	DataType     string
	IsNullable   bool
	IsPrimaryKey bool
	IsUnique     bool
	Default      string
	Comment      string
	// Field is the introspected IR field when the column comes from
	// dbpush.IntrospectDatabase. When set, GenerateSchema renders the type,
	// list modifier, native type, default and generated-column marker from
	// it instead of re-parsing DataType/Default.
	Field *ir.Field
	// EnumType is the database enum type name of an enum column (Field.Type
	// == ir.FieldKindEnum); it keys into the EnumInfo list.
	EnumType string
}

// EnumInfo describes a database enum type by its database names.
type EnumInfo struct {
	Name   string   // database type name
	Values []string // database labels in declaration order
}

// IndexInfo describes a database index. Sorts, Nulls, OpClasses and
// Collations are per-column options aligned with Columns ("" = default).
type IndexInfo struct {
	Name        string
	Columns     []string
	Expressions []string
	IsUnique    bool
	Where       string
	Sorts       []string
	Nulls       []string
	OpClasses   []string
	Collations  []string
	Unsupported string // Catalog features the schema cannot reproduce.
}

// ForeignKeyInfo describes a foreign key relationship.
type ForeignKeyInfo struct {
	Name       string
	Columns    []string
	RefTable   string
	RefColumns []string
	OnDelete   string
	OnUpdate   string
}

// Run executes the introspect command.
func Run(args []string) error {
	dsn := ""
	provider := ""
	output := "schema"
	var schemaPath string

	flags := dbflags.Flags{Values: map[string]*string{
		"--schema": &schemaPath, "--url": &dsn, "--provider": &provider, "--output": &output,
	}}
	if err := flags.Parse(args); err != nil {
		return fmt.Errorf("introspect: %w", err)
	}

	if dsn == "" {
		return fmt.Errorf("--url is required for introspection")
	}

	if provider == "" {
		provider = DetectProvider(dsn)
	}

	normalized, err := dbpush.NormalizeConnectionURL(dsn, provider)
	if err != nil {
		return err
	}
	db, err := sql.Open(introspectDriver(provider), normalized)
	if err != nil {
		return fmt.Errorf("open database: invalid %s connection configuration", provider)
	}
	defer db.Close()
	ctx := context.Background()
	if err := db.PingContext(ctx); err != nil {
		return fmt.Errorf("connect database: %w", err)
	}
	var target *ir.Schema
	var sqlSources map[string][]byte
	if schemaPath != "" {
		source, err := schemautil.LoadFromConfig(schemaPath, "")
		if err != nil {
			return err
		}
		target = source.Schema
		sqlSources = source.SQLSources
		if target.Datasource == nil || target.Datasource.Provider != provider {
			return fmt.Errorf("--schema provider does not match introspection provider")
		}
	}
	schema, err := dbpush.IntrospectDatabase(ctx, db, provider, target, normalized)
	if err != nil {
		return fmt.Errorf("introspect database: %w", err)
	}
	for _, model := range schema.Models {
		if len(model.UnsupportedKeys) > 0 {
			key := model.UnsupportedKeys[0]
			ns := model.Schema
			if ns == "" {
				ns = schema.Datasource.Schema
			}
			return fmt.Errorf("cannot export key %s.%s.%s with %s without losing constraint attributes", ns, model.TableName(), key.Name, key.Reason)
		}
	}
	if provider == "postgresql" && target == nil {
		fmt.Fprintln(os.Stderr, "warning: standalone indexes without ownership metadata are exported as managed; use --schema to retain external declarations")
	}
	// Record the PostgreSQL schema the tables were actually read from (the
	// same resolution db push uses), so later pushes target it even when the
	// URL does not carry it.
	dbSchema := ""
	if provider == "postgresql" && schema != nil && schema.Datasource != nil {
		dbSchema = schema.Datasource.Schema
	}
	content := GenerateProject(provider, dbSchema, schema, target)
	dir, filename := schemaOutput(output)
	if err := writeProject(dir, filename, content, sqlSources); err != nil {
		return err
	}
	fmt.Printf("Introspected %d table(s) into %s\n", len(schema.Models), filepath.Join(dir, filename))
	return nil
}

func introspectDriver(provider string) string {
	if provider == "postgresql" {
		return "pgx"
	}
	if provider == "sqlite" {
		return "sqlite"
	}
	return provider
}

func tablesFromIR(schema *ir.Schema) []TableInfo {
	if schema == nil {
		return nil
	}
	out := make([]TableInfo, 0, len(schema.Models))
	for _, model := range schema.Models {
		t := TableInfo{Name: model.Name, DBName: model.TableName(), Schema: model.Schema, Triggers: model.Triggers, Checks: model.Checks, UnmanagedIndexes: append([]string(nil), model.UnmanagedIndexes...), UnsupportedKeys: model.UnsupportedKeys}
		if t.Name == "" || !schema.Live {
			t.Name = t.DBName
		}
		pk := map[string]bool{}
		if model.PrimaryKey != nil {
			for _, f := range model.PrimaryKey.Fields {
				pk[f] = true
			}
		}
		for _, f := range model.ScalarFields() {
			name := f.DBName
			if name == "" {
				name = f.Name
			}
			c := ColumnInfo{Name: name, DataType: f.ScalarType, IsNullable: f.IsOptional, IsPrimaryKey: pk[f.Name] || pk[name] || f.IsID, IsUnique: f.IsUnique, Field: f}
			if f.Type == ir.FieldKindEnum {
				c.EnumType = enumDatabaseName(schema, f.EnumType)
			}
			if f.Default != nil {
				if f.Default.IsFunction {
					c.Default = f.Default.FuncName + "()"
				} else {
					c.Default = f.Default.Value
				}
			}
			t.Columns = append(t.Columns, c)
		}
		for _, idx := range model.Indexes {
			if model.ProtectsIndex(idx.Name) {
				continue
			}
			if idx.Unsupported != "" {
				t.Indexes = append(t.Indexes, IndexInfo{Name: idx.Name, Unsupported: idx.Unsupported})
				continue
			}
			info := IndexInfo{Name: idx.Name, Columns: append([]string(nil), idx.Fields...), IsUnique: idx.IsUnique, Where: idx.Where}
			if len(idx.Columns) > 0 {
				n := len(idx.Columns)
				info.Columns = make([]string, n)
				info.Expressions = make([]string, n)
				info.Sorts = make([]string, n)
				info.Nulls = make([]string, n)
				info.OpClasses = make([]string, n)
				info.Collations = make([]string, n)
				for i, col := range idx.Columns {
					info.Columns[i] = col.Field
					info.Expressions[i] = col.Expression
					info.Sorts[i] = col.Sort
					info.Nulls[i] = col.Nulls
					info.OpClasses[i] = col.OpClass
					info.Collations[i] = col.Collation
				}
			}
			t.Indexes = append(t.Indexes, info)
		}
		for _, uc := range model.UniqueConstraints {
			t.Indexes = append(t.Indexes, IndexInfo{Name: uc.Name, Columns: append([]string(nil), uc.Fields...), IsUnique: true})
		}
		for _, rel := range model.Relations {
			if len(rel.Fields) > 0 {
				t.FKs = append(t.FKs, ForeignKeyInfo{Name: rel.ConstraintName, Columns: append([]string(nil), rel.Fields...), RefTable: rel.ToModel, RefColumns: append([]string(nil), rel.References...), OnDelete: rel.OnDelete, OnUpdate: rel.OnUpdate})
			}
		}
		out = append(out, t)
	}
	return out
}

// DetectProvider infers the database provider from a connection string.
func DetectProvider(dsn string) string {
	lower := strings.ToLower(dsn)
	switch {
	case strings.HasPrefix(lower, "postgres://") || strings.HasPrefix(lower, "postgresql://"):
		return "postgresql"
	case schemautil.IsMySQLDSN(dsn):
		return "mysql"
	case strings.HasPrefix(lower, "sqlite://") || strings.HasPrefix(lower, "file:") ||
		strings.HasSuffix(lower, ".db") || strings.HasSuffix(lower, ".sqlite"):
		return "sqlite"
	default:
		return "postgresql"
	}
}

// GenerateSchema produces .gcorm schema text from introspected table info.
func GenerateSchema(provider string, tables []TableInfo) string {
	return GenerateSchemaWithEnums(provider, tables, nil)
}

// GenerateSchemaWithEnums produces .gcorm schema text from introspected
// tables and database enum types.
func GenerateSchemaWithEnums(provider string, tables []TableInfo, enums []EnumInfo) string {
	return GenerateSchemaForDatasource(provider, "", tables, enums)
}

// PostgreSQL can retain a catalog index by name without claiming to know its
// definition. Other providers have no equivalent schema declaration.
func writeExternalIndex(b *strings.Builder, provider, name, warning string) {
	fmt.Fprintf(b, "\n  // WARNING: %s\n", warning)
	if provider == "postgresql" && name != "" {
		fmt.Fprintf(b, "  @@unmanagedIndex(%q)\n", name)
	}
}

// Return only a diagnostic for a lossy export. A plain @id or @@unique
// declaration would silently discard the original constraint attributes.
func keyDiagnostic(dbSchema string, tables []TableInfo) string {
	var b strings.Builder
	for _, t := range tables {
		for _, key := range t.UnsupportedKeys {
			ns, table := t.Schema, t.DBName
			if ns == "" {
				ns = dbSchema
			}
			if table == "" {
				table = t.Name
			}
			fmt.Fprintf(&b, "// ERROR: cannot export key %q.%q.%q without losing constraint attributes (%q)\n", ns, table, key.Name, key.Reason)
		}
	}
	return b.String()
}

// GenerateSchemaForDatasource is GenerateSchemaWithEnums with the database
// schema the tables were read from. A PostgreSQL schema other than public is
// written to the datasource block so the generated schema keeps targeting it.
// Tables with UnsupportedKeys cause the entire export to return only // ERROR comments.
func GenerateSchemaForDatasource(provider, dbSchema string, tables []TableInfo, enums []EnumInfo) string {
	if diagnostic := keyDiagnostic(dbSchema, tables); diagnostic != "" {
		return diagnostic
	}
	return renderSchema(provider, dbSchema, tables, enums, newSchemaNames(tables, enums))
}

func renderSchema(provider, dbSchema string, tables []TableInfo, enums []EnumInfo, names *schemaNames) string {
	var b strings.Builder

	b.WriteString(fmt.Sprintf("datasource db {\n  provider = %q\n  url      = env(\"DATABASE_URL\")\n", provider))
	if provider == "postgresql" && dbSchema != "" && dbSchema != "public" {
		b.WriteString(fmt.Sprintf("  schema   = %q\n", dbSchema))
	}
	b.WriteString("}\n\n")
	b.WriteString("generator client {\n  provider = \"gco-go\"\n  output   = \"./gen\"\n}\n")

	for _, enum := range enums {
		writeEnum(&b, enum, names.enums[enum.Name])
	}

	for _, t := range tables {
		modelName := names.models[t.Name]
		b.WriteString(fmt.Sprintf("\nmodel %s {\n", modelName))
		pkCount := 0
		for _, col := range t.Columns {
			if col.IsPrimaryKey {
				pkCount++
			}
		}
		for _, col := range t.Columns {
			fieldName := names.fields[t.Name][col.Name]
			if col.Field != nil {
				writeIRColumn(&b, provider, col, fieldName, col.IsPrimaryKey && pkCount == 1, names)
				continue
			}
			fieldType := mapSQLType(provider, col.DataType)
			line := fmt.Sprintf("  %-20s %s", fieldName, fieldType)
			if col.IsNullable {
				line += "?"
			}
			if col.IsPrimaryKey && pkCount == 1 {
				line += " @id"
			}
			if col.IsUnique && !col.IsPrimaryKey {
				line += " @unique"
			}
			if col.Default != "" {
				line += fmt.Sprintf(" @default(%s)", mapDefaultForType(col.Default, fieldType))
			}
			if fieldName != col.Name {
				line += fmt.Sprintf(" @map(%q)", col.Name)
			}
			b.WriteString(line)
			b.WriteString("\n")
		}
		nullable := make(map[string]bool, len(t.Columns))
		for _, col := range t.Columns {
			nullable[col.Name] = col.IsNullable || (col.Field != nil && col.Field.IsOptional)
		}
		for _, rel := range names.relations[t.Name] {
			fk := rel.fk
			refType := rel.refModel
			for _, column := range fk.Columns {
				if nullable[column] {
					// A nullable foreign key makes the relation optional.
					refType += "?"
					break
				}
			}
			line := fmt.Sprintf("  %-20s %s @relation(fields: [%s], references: [%s]", rel.fieldName, refType, strings.Join(rel.local, ", "), strings.Join(rel.refs, ", "))
			if fk.Name != "" {
				line += fmt.Sprintf(", name: %q", fk.Name)
			}
			if fk.OnDelete != "" {
				line += ", onDelete: " + referentialAction(fk.OnDelete)
			}
			if fk.OnUpdate != "" {
				line += ", onUpdate: " + referentialAction(fk.OnUpdate)
			}
			line += ")"
			b.WriteString(line)
			b.WriteString("\n")
		}
		for _, back := range names.backRelations[t.Name] {
			fmt.Fprintf(&b, "  %-20s %s\n", back.fieldName, back.typ)
		}
		if pkCount > 1 {
			var cols []string
			for _, col := range t.Columns {
				if col.IsPrimaryKey {
					cols = append(cols, names.fields[t.Name][col.Name])
				}
			}
			fmt.Fprintf(&b, "\n  @@id([%s])\n", strings.Join(cols, ", "))
		}

		for _, c := range t.Checks {
			if c.Unsupported != "" {
				fmt.Fprintf(&b, "\n  // WARNING: CHECK %q omitted (%s)\n", c.Name, c.Unsupported)
				continue
			}
			fmt.Fprintf(&b, "\n  @@check(name: %q, expression: %s)\n", c.Name, formatter.FormatExpression(ast.StringLiteral{Value: c.Expression}))
		}
		for _, name := range t.UnmanagedIndexes {
			fmt.Fprintf(&b, "\n  @@unmanagedIndex(%q)\n", name)
		}
		// Model-level indexes.
		uniqueCols := make(map[string]bool)
		for _, col := range t.Columns {
			if col.IsUnique && !(col.IsPrimaryKey && pkCount == 1) {
				uniqueCols[col.Name] = true
			}
		}
		for _, idx := range t.Indexes {
			if idx.Unsupported != "" {
				writeExternalIndex(&b, provider, idx.Name, fmt.Sprintf("index %q cannot be represented (%q)", idx.Name, idx.Unsupported))
				continue
			}
			if idx.IsUnique && indexHasColumnOptions(idx) {
				writeExternalIndex(&b, provider, idx.Name, fmt.Sprintf("sort/nulls/opclass/collation options of unique index %q are not representable", idx.Name))
				continue
			}
			if idx.IsUnique && len(idx.Columns) == 1 && !hasIndexExpressions(idx.Expressions) && idx.Where == "" && uniqueCols[idx.Columns[0]] {
				table := t.DBName
				if table == "" {
					table = t.Name
				}
				if provider == "sqlite" && strings.HasPrefix(idx.Name, "sqlite_autoindex_") || idx.Name == migrate.DefaultUniqueNameFor(provider, table, idx.Columns) {
					continue
				}
			}
			cols := indexSchemaFields(t, idx, names.fields[t.Name])
			if len(cols) != len(idx.Columns) {
				writeExternalIndex(&b, provider, idx.Name, fmt.Sprintf("index %q omitted because its columns could not be represented", idx.Name))
				continue
			}
			kind := "index"
			if idx.IsUnique {
				kind = "unique"
			}
			args := []string{"[" + strings.Join(cols, ", ") + "]"}
			if idx.Name != "" {
				args = append(args, fmt.Sprintf("name: %q", idx.Name))
			}
			if hasIndexExpressions(idx.Expressions) {
				args = append(args, formatIndexExpressions(idx.Expressions))
			}
			if !idx.IsUnique {
				args = append(args, formatIndexColumnOptions(idx, len(cols))...)
			}
			if idx.Where != "" {
				args = append(args, "where: "+formatter.FormatExpression(ast.StringLiteral{Value: idx.Where}))
			}
			fmt.Fprintf(&b, "\n  @@%s(%s)\n", kind, strings.Join(args, ", "))
		}
		for _, trigger := range t.Triggers {
			columns := ""
			if len(trigger.Columns) > 0 {
				// UPDATE OF columns are written as the schema's field names.
				columns = ", columns: [" + strings.Join(mappedNames(names.fields[t.Name], trigger.Columns), ", ") + "]"
			}
			if trigger.External {
				fmt.Fprintf(&b, "\n  // WARNING: external trigger %q not exported\n", trigger.Name)
				continue
			}
			event := "event: " + trigger.Event
			if len(trigger.Events) > 0 {
				event = "events: [" + strings.Join(trigger.Events, ", ") + "]"
			}
			action := "body: " + formatter.FormatExpression(ast.StringLiteral{Value: trigger.Body})
			if trigger.Source != "" {
				action = "body: sqlFile(" + formatter.FormatExpression(ast.StringLiteral{Value: trigger.Source}) + ")"
			}
			if trigger.Function != "" {
				action = "function: " + trigger.Function
				if len(trigger.Args) > 0 {
					args := make([]string, len(trigger.Args))
					for i, s := range trigger.Args {
						args[i] = formatter.FormatExpression(ast.StringLiteral{Value: s})
					}
					action += ", args: [" + strings.Join(args, ", ") + "]"
				}
			}
			fmt.Fprintf(&b, "\n  @@trigger(name: %s, timing: %s, %s%s, %s)\n", formatter.FormatExpression(ast.StringLiteral{Value: trigger.Name}), trigger.Timing, event, columns, action)
		}

		dbName := t.DBName
		if dbName == "" {
			dbName = t.Name
		}
		if modelName != dbName {
			fmt.Fprintf(&b, "\n  @@map(%q)\n", dbName)
		}

		if t.Schema != "" {
			fmt.Fprintf(&b, "\n  @@schema(%q)\n", t.Schema)
		}

		b.WriteString("}\n")
	}

	return b.String()
}

func indexSchemaFields(table TableInfo, idx IndexInfo, mapping map[string]string) []string {
	out := make([]string, 0, len(idx.Columns))
	for i, column := range idx.Columns {
		if name := mapping[column]; name != "" {
			out = append(out, name)
			continue
		}
		expression := ""
		if i < len(idx.Expressions) {
			expression = idx.Expressions[i]
		}
		for _, candidate := range table.Columns {
			if postgresExpressionReferencesColumn(expression, candidate.Name) {
				out = append(out, mapping[candidate.Name])
				break
			}
		}
		if len(out) == i && strings.TrimSpace(expression) != "" && len(table.Columns) > 0 {
			out = append(out, mapping[table.Columns[0].Name])
		}
	}
	return out
}

func postgresExpressionReferencesColumn(expression, column string) bool {
	for _, candidate := range []string{column, `"` + strings.ReplaceAll(column, `"`, `""`) + `"`} {
		for start := 0; ; {
			i := strings.Index(expression[start:], candidate)
			if i < 0 {
				break
			}
			i += start
			beforeOK := i == 0 || !isIdentifierByte(expression[i-1])
			end := i + len(candidate)
			afterOK := end == len(expression) || !isIdentifierByte(expression[end])
			if beforeOK && afterOK {
				return true
			}
			start = end
		}
	}
	return false
}

func isIdentifierByte(b byte) bool {
	return b == '_' || b >= '0' && b <= '9' || b >= 'A' && b <= 'Z' || b >= 'a' && b <= 'z'
}

func hasIndexExpressions(expressions []string) bool {
	for _, expression := range expressions {
		if strings.TrimSpace(expression) != "" {
			return true
		}
	}
	return false
}

func formatIndexExpressions(expressions []string) string {
	if len(expressions) == 1 {
		return fmt.Sprintf("expression: %q", expressions[0])
	}
	values := make([]string, len(expressions))
	for i, expression := range expressions {
		values[i] = fmt.Sprintf("%q", expression)
	}
	return "expressions: [" + strings.Join(values, ", ") + "]"
}

func sanitizeModelName(name string) string {
	value := sanitizeIdentifier(pascalCase(name), true)
	if value == "" {
		return "Model"
	}
	return value
}
func sanitizeFieldName(name string) string {
	value := sanitizeIdentifier(name, false)
	if value == "" {
		return "field"
	}
	return value
}
func sanitizeIdentifier(name string, upper bool) string {
	var b strings.Builder
	capitalize := upper
	for _, r := range name {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' {
			if b.Len() == 0 && unicode.IsDigit(r) {
				if upper {
					b.WriteString("Model")
				} else {
					b.WriteString("field")
				}
			}
			if capitalize {
				r = unicode.ToUpper(r)
				capitalize = false
			}
			b.WriteRune(r)
		} else {
			capitalize = true
		}
	}
	value := b.String()
	if !upper && value != "" {
		rs := []rune(value)
		rs[0] = unicode.ToLower(rs[0])
		value = string(rs)
	}
	return value
}
func uniqueName(base string, used map[string]bool) string {
	name := base
	for i := 2; used[name]; i++ {
		name = base + strconv.Itoa(i)
	}
	used[name] = true
	return name
}
func mappedNames(mapping map[string]string, names []string) []string {
	out := make([]string, 0, len(names))
	for _, n := range names {
		if v := mapping[n]; v != "" {
			out = append(out, v)
		}
	}
	return out
}
func referentialAction(value string) string {
	switch strings.ToUpper(strings.ReplaceAll(value, " ", "")) {
	case "CASCADE":
		return "Cascade"
	case "RESTRICT":
		return "Restrict"
	case "SETNULL":
		return "SetNull"
	case "SETDEFAULT":
		return "SetDefault"
	default:
		return "NoAction"
	}
}

// WriteSchemaFile writes generated schema to a file.
func WriteSchemaFile(dir, filename, content string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create output directory: %w", err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	// Replace a directory entry atomically. Never truncate the target of
	// a pre-existing link, even when it points into the output directory.
	tmp := ".schema-" + rand.Text()
	file, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if err != nil {
		return fmt.Errorf("create temporary schema: %w", err)
	}
	defer root.Remove(tmp)
	_, err = file.WriteString(content)
	if err = errors.Join(err, file.Close()); err != nil {
		return fmt.Errorf("write schema file: %w", err)
	}
	if err = root.Rename(tmp, filename); err != nil {
		return fmt.Errorf("replace schema file: %w", err)
	}
	return nil
}

// mapSQLType maps a SQL column type to GCO schema type.
func mapSQLType(provider, sqlType string) string {
	upper := strings.ToUpper(strings.TrimSpace(sqlType))

	switch {
	case upper == "UUID", provider == "mysql" && upper == "CHAR(36)":
		return "UUID"
	case strings.HasPrefix(upper, "BIGINT"), strings.HasPrefix(upper, "BIGSERIAL"):
		return "BigInt"
	case strings.HasPrefix(upper, "SMALLINT"), strings.HasPrefix(upper, "INT2"):
		return "SmallInt"
	case strings.HasPrefix(upper, "INT"), strings.HasPrefix(upper, "INTEGER"),
		strings.HasPrefix(upper, "SERIAL"), strings.HasPrefix(upper, "TINYINT"):
		if upper == "TINYINT(1)" && provider == "mysql" {
			return "Boolean"
		}
		return "Int"
	case strings.HasPrefix(upper, "FLOAT"), strings.HasPrefix(upper, "DOUBLE"),
		strings.HasPrefix(upper, "REAL"):
		return "Float"
	case strings.HasPrefix(upper, "DECIMAL"), strings.HasPrefix(upper, "NUMERIC"):
		return "Decimal"
	case strings.HasPrefix(upper, "BOOL"):
		return "Boolean"
	case strings.Contains(upper, "TIMESTAMP"), strings.Contains(upper, "DATETIME"),
		strings.Contains(upper, "DATE"):
		return "DateTime"
	case strings.Contains(upper, "BYTEA"), strings.Contains(upper, "BLOB"),
		strings.Contains(upper, "BINARY"):
		return "Bytes"
	case strings.HasPrefix(upper, "JSON"):
		return "Json"
	default:
		return "String"
	}
}

// mapDefault maps a SQL default expression to a GCO schema default.
func mapDefault(def string) string {
	return mapDefaultForType(def, "")
}

func mapDefaultForType(def, fieldType string) string {
	value := strings.TrimSpace(def)
	for hasWrappingDefaultParens(value) {
		value = strings.TrimSpace(value[1 : len(value)-1])
	}

	lower := strings.ToLower(value)
	quoted := isSQLStringLiteral(value)
	switch {
	case !quoted && schemautil.IsUUIDDefault(value):
		return "uuid()"
	case !quoted && (strings.Contains(lower, "gen_random_uuid(") || strings.Contains(lower, "uuid_generate") || strings.Contains(lower, "uuid()")):
		return dbGeneratedCall(value)
	case !quoted && (strings.Contains(lower, "now()") || strings.HasPrefix(lower, "current_timestamp")):
		return "now()"
	case !quoted && (strings.Contains(lower, "nextval") || lower == "autoincrement" || lower == "autoincrement()" ||
		strings.Contains(lower, "auto_increment")):
		return "autoincrement()"
	case !quoted && lower == "cuid()":
		return "cuid()"
	}

	value = stripPostgresDefaultCast(value)
	for hasWrappingDefaultParens(value) {
		value = strings.TrimSpace(value[1 : len(value)-1])
	}
	value = unquoteSQLDefault(value)
	lower = strings.ToLower(value)

	switch fieldType {
	case "Boolean":
		switch lower {
		case "1", "true":
			return "true"
		case "0", "false":
			return "false"
		}
	case "Int", "SmallInt", "BigInt", "Float", "Decimal":
		if isNumericDefault(value) {
			return value
		}
	}

	if fieldType == "" {
		if lower == "true" || lower == "false" {
			return lower
		}
		if isNumericDefault(value) {
			return value
		}
	}
	return strconv.Quote(value)
}

func stripPostgresDefaultCast(value string) string {
	value = strings.TrimSpace(value)
	for {
		castIndex := trailingPostgresCastIndex(value)
		if castIndex < 0 {
			return value
		}
		value = strings.TrimSpace(value[:castIndex])
	}
}

func trailingPostgresCastIndex(value string) int {
	depth := 0
	quote := byte(0)
	lastCast := -1
	for i := 0; i+1 < len(value); i++ {
		if quote != 0 {
			if value[i] == quote {
				if i+1 < len(value) && value[i+1] == quote {
					i++
					continue
				}
				quote = 0
			}
			continue
		}
		switch value[i] {
		case '\'', '"':
			quote = value[i]
		case '(':
			depth++
		case ')':
			if depth > 0 {
				depth--
			}
		case ':':
			if depth == 0 && value[i+1] == ':' {
				lastCast = i
				i++
			}
		}
	}
	if lastCast < 0 || !isPostgresCastType(value[lastCast+2:]) {
		return -1
	}
	return lastCast
}

func isPostgresCastType(value string) bool {
	value = strings.TrimSpace(value)
	if value == "" {
		return false
	}
	for strings.HasSuffix(value, "[]") {
		value = strings.TrimSpace(strings.TrimSuffix(value, "[]"))
	}
	if value == "" {
		return false
	}
	if open := strings.LastIndexByte(value, '('); open > 0 && strings.HasSuffix(value, ")") {
		precision := value[open+1 : len(value)-1]
		if precision == "" {
			return false
		}
		for _, r := range precision {
			if r < '0' || r > '9' {
				if r != ',' && r != ' ' && r != '\t' {
					return false
				}
			}
		}
		value = strings.TrimSpace(value[:open])
	}

	normalized := strings.ToLower(strings.Join(strings.Fields(value), " "))
	switch normalized {
	case "bit varying", "character varying", "double precision",
		"time with time zone", "time without time zone",
		"timestamp with time zone", "timestamp without time zone":
		return true
	}
	if strings.ContainsAny(value, " \t\r\n") {
		return false
	}
	for _, r := range value {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' ||
			r == '_' || r == '$' || r == '.' || r == '"' {
			continue
		}
		return false
	}
	return true
}

func isSQLStringLiteral(value string) bool {
	value = strings.TrimSpace(value)
	if len(value) < 2 || value[0] != '\'' && value[0] != '"' {
		return false
	}
	quote := value[0]
	for i := 1; i < len(value); i++ {
		if value[i] != quote {
			continue
		}
		if i+1 < len(value) && value[i+1] == quote {
			i++
			continue
		}
		rest := strings.TrimSpace(value[i+1:])
		return rest == "" || strings.HasPrefix(rest, "::")
	}
	return false
}

func unquoteSQLDefault(value string) string {
	value = strings.TrimSpace(value)
	if len(value) < 2 {
		return value
	}
	switch value[0] {
	case '\'':
		if value[len(value)-1] == '\'' {
			return strings.ReplaceAll(value[1:len(value)-1], "''", "'")
		}
	case '"':
		if value[len(value)-1] == '"' {
			return strings.ReplaceAll(value[1:len(value)-1], `""`, `"`)
		}
	}
	return value
}

func hasWrappingDefaultParens(value string) bool {
	if len(value) < 2 || value[0] != '(' || value[len(value)-1] != ')' {
		return false
	}
	depth := 0
	quote := byte(0)
	for i := 0; i < len(value); i++ {
		if quote != 0 {
			if value[i] == quote {
				if i+1 < len(value) && value[i+1] == quote {
					i++
					continue
				}
				quote = 0
			}
			continue
		}
		switch value[i] {
		case '\'', '"':
			quote = value[i]
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 && i != len(value)-1 {
				return false
			}
		}
		if depth < 0 {
			return false
		}
	}
	return depth == 0
}

func isNumericDefault(value string) bool {
	if value == "" {
		return false
	}
	i := 0
	if value[0] == '-' {
		i++
		if i == len(value) {
			return false
		}
	}
	digitStart := i
	for i < len(value) && value[i] >= '0' && value[i] <= '9' {
		i++
	}
	if i == digitStart {
		return false
	}
	if i < len(value) && value[i] == '.' {
		i++
		fractionStart := i
		for i < len(value) && value[i] >= '0' && value[i] <= '9' {
			i++
		}
		if i == fractionStart {
			return false
		}
	}
	return i == len(value)
}

// pascalCase converts snake_case or plain names to PascalCase for model names.
func pascalCase(s string) string {
	parts := strings.FieldsFunc(s, func(r rune) bool { return r == '_' || r == '-' })
	for i, p := range parts {
		if len(p) > 0 {
			parts[i] = strings.ToUpper(p[:1]) + p[1:]
		}
	}
	return strings.Join(parts, "")
}

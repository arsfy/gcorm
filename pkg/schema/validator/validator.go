// Package validator provides semantic validation for GCORM schema ASTs.
package validator

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/arsfy/gcorm/internal/pgsql"
	"github.com/arsfy/gcorm/internal/sqlitelex"
	"github.com/arsfy/gcorm/internal/sqlname"
	"github.com/arsfy/gcorm/pkg/schema/ast"
)

// ---------------------------------------------------------------------------
// Public types
// ---------------------------------------------------------------------------

// Severity indicates the severity of a validation issue.
type Severity int

const (
	SeverityError Severity = iota
	SeverityWarning
)

// ValidationError represents a validation error with source location.
type ValidationError struct {
	Message  string
	Pos      ast.Position
	Severity Severity
}

func (e *ValidationError) Error() string {
	prefix := "error"
	if e.Severity == SeverityWarning {
		prefix = "warning"
	}
	return fmt.Sprintf("%s:%d:%d: %s: %s", e.Pos.File, e.Pos.Line, e.Pos.Column, prefix, e.Message)
}

// ValidationResult holds all validation errors and warnings.
type ValidationResult struct {
	Errors   []*ValidationError
	Warnings []*ValidationError
}

// HasErrors returns true if there are any errors (not warnings).
func (r *ValidationResult) HasErrors() bool { return len(r.Errors) > 0 }

// AllErrors returns all errors as a plain []error slice (for backward compatibility).
func (r *ValidationResult) AllErrors() []error {
	out := make([]error, len(r.Errors))
	for i, e := range r.Errors {
		out[i] = e
	}
	return out
}

// AllIssues returns all errors and warnings combined.
func (r *ValidationResult) AllIssues() []*ValidationError {
	out := make([]*ValidationError, 0, len(r.Errors)+len(r.Warnings))
	out = append(out, r.Errors...)
	out = append(out, r.Warnings...)
	return out
}

// ---------------------------------------------------------------------------
// Public API
// ---------------------------------------------------------------------------

// Validate checks semantic correctness of a single Document.
func Validate(doc *ast.Document) *ValidationResult {
	if doc == nil {
		return &ValidationResult{}
	}

	v := newValidator()
	v.collectTypes(doc)
	v.collectDatasourceSettings(&ast.DocumentSet{Documents: []*ast.Document{doc}})
	v.validateDatasourceCount(doc.Datasources)
	for _, d := range doc.Datasources {
		v.validateDatasource(d)
	}
	v.validateModelNames(doc.Models)
	for _, m := range doc.Models {
		v.validateModel(m)
	}
	v.validateEnumNames(doc.Enums)
	for _, e := range doc.Enums {
		v.validateEnum(e)
	}
	ds := &ast.DocumentSet{Documents: []*ast.Document{doc}}
	v.validateExpressionIndexProvider(ds)
	v.validateFunctions(ds)
	v.validateSeeds(ds)
	v.validateTriggers(ds)
	v.validateCrossReferences(ds)
	return v.result
}

// ValidateDocumentSet validates a multi-file schema.
func ValidateDocumentSet(ds *ast.DocumentSet) *ValidationResult {
	if ds == nil || len(ds.Documents) == 0 {
		res := &ValidationResult{}
		res.Errors = append(res.Errors, &ValidationError{Message: "no documents to validate"})
		return res
	}

	v := newValidator()

	// Collect types from all documents.
	for _, doc := range ds.Documents {
		v.collectTypes(doc)
	}
	v.collectDatasourceSettings(ds)

	// Check duplicate model/enum names across all documents.
	modelSeen := make(map[string]bool)
	for _, doc := range ds.Documents {
		for _, m := range doc.Models {
			if modelSeen[m.Name] {
				v.addError(m.Span.Start, fmt.Sprintf("duplicate model name %q", m.Name))
			}
			modelSeen[m.Name] = true
		}
	}
	enumSeen := make(map[string]bool)
	for _, doc := range ds.Documents {
		for _, e := range doc.Enums {
			if enumSeen[e.Name] {
				v.addError(e.Span.Start, fmt.Sprintf("duplicate enum name %q", e.Name))
			}
			enumSeen[e.Name] = true
		}
	}

	// Check datasource count across all documents.
	dsFound := 0
	for _, doc := range ds.Documents {
		for _, d := range doc.Datasources {
			dsFound++
			if dsFound > 1 {
				v.addError(d.Span.Start, "multiple datasource blocks are not allowed")
			}
		}
	}

	// Per-document validation.
	for _, doc := range ds.Documents {
		for _, d := range doc.Datasources {
			v.validateDatasource(d)
		}
		for _, m := range doc.Models {
			v.validateModelNaming(m)
			v.validateModel(m)
		}
		for _, e := range doc.Enums {
			v.validateEnumNaming(e)
			v.validateEnum(e)
		}
	}

	// Cross-reference validation.
	v.validateExpressionIndexProvider(ds)
	v.validateFunctions(ds)
	v.validateSeeds(ds)
	v.validateTriggers(ds)
	v.validateCrossReferences(ds)

	return v.result
}

// ---------------------------------------------------------------------------
// Internal validator
// ---------------------------------------------------------------------------

var scalarTypes = map[string]bool{
	"String":   true,
	"Int":      true,
	"SmallInt": true,
	"BigInt":   true,
	"Float":    true,
	"Decimal":  true,
	"Boolean":  true,
	"DateTime": true,
	"Bytes":    true,
	"Json":     true,
	"UUID":     true,
}

var knownDatasourceKeys = map[string]bool{
	"provider":          true,
	"url":               true,
	"shadowDatabaseUrl": true,
	"directUrl":         true,
	"relationMode":      true,
	"schema":            true,
	"schemas":           true,
	"extensions":        true,
}

var validProviders = map[string]bool{
	"postgresql": true,
	"mysql":      true,
	"sqlite":     true,
}

type validator struct {
	result      *ValidationResult
	modelFields map[string]map[string]*ast.FieldDecl
	enumValues  map[string]map[string]bool
	typeKinds   map[string]string
	// provider is the datasource provider, or "" when the schema has no
	// datasource (provider-specific checks are then skipped).
	provider string
	// datasourceSchemas lists the datasource `schemas` values, if set.
	datasourceSchema  string
	datasourceSchemas []string
	indexNames        map[indexKey]indexOwner
}

func newValidator() *validator {
	return &validator{
		result:      &ValidationResult{},
		modelFields: make(map[string]map[string]*ast.FieldDecl),
		enumValues:  make(map[string]map[string]bool),
		typeKinds:   make(map[string]string),
		indexNames:  make(map[indexKey]indexOwner),
	}
}

func (v *validator) addError(pos ast.Position, msg string) {
	v.result.Errors = append(v.result.Errors, &ValidationError{
		Message: msg, Pos: pos, Severity: SeverityError,
	})
}

func (v *validator) addWarning(pos ast.Position, msg string) {
	v.result.Warnings = append(v.result.Warnings, &ValidationError{
		Message: msg, Pos: pos, Severity: SeverityWarning,
	})
}

// collectDatasourceSettings records the provider and configured schemas of
// the first datasource so model-level checks can depend on them.
func (v *validator) collectDatasourceSettings(ds *ast.DocumentSet) {
	for _, doc := range ds.Documents {
		for _, datasource := range doc.Datasources {
			for _, entry := range datasource.Entries {
				switch entry.Key {
				case "provider":
					if value, ok := entry.Value.(ast.StringLiteral); ok {
						v.provider = value.Value
					}
				case "schema":
					if value, ok := entry.Value.(ast.StringLiteral); ok {
						v.datasourceSchema = value.Value
					}
				case "schemas":
					if arr, ok := entry.Value.(ast.ArrayLiteral); ok {
						for _, elem := range arr.Elements {
							if value, ok := elem.(ast.StringLiteral); ok {
								v.datasourceSchemas = append(v.datasourceSchemas, value.Value)
							}
						}
					}
				}
			}
			return
		}
	}
}

func (v *validator) collectTypes(doc *ast.Document) {
	for _, m := range doc.Models {
		v.registerTypeName(m.Name, "model", m.Span.Start)
	}
	for _, e := range doc.Enums {
		v.registerTypeName(e.Name, "enum", e.Span.Start)
		vals := make(map[string]bool, len(e.Values))
		for _, ev := range e.Values {
			vals[ev.Name] = true
		}
		v.enumValues[e.Name] = vals
	}
}

func (v *validator) registerTypeName(name, kind string, pos ast.Position) {
	if scalarTypes[name] {
		v.addError(pos, fmt.Sprintf("%s name %q conflicts with built-in scalar type", kind, name))
	}
	if previousKind, ok := v.typeKinds[name]; ok && previousKind != kind {
		v.addError(pos, fmt.Sprintf("type name %q is used by both a model and an enum", name))
		return
	}
	v.typeKinds[name] = kind
}

func (v *validator) isKnownType(name string) bool {
	return scalarTypes[name] || v.typeKinds[name] != ""
}

// ---------------------------------------------------------------------------
// Datasource validation
// ---------------------------------------------------------------------------

func (v *validator) validateDatasourceCount(datasources []ast.DatasourceDecl) {
	if len(datasources) > 1 {
		for _, d := range datasources[1:] {
			v.addError(d.Span.Start, "multiple datasource blocks are not allowed")
		}
	}
}

func (v *validator) validateDatasource(d ast.DatasourceDecl) {
	hasURL := false
	hasProvider := false
	provider := ""
	seen := make(map[string]bool)
	hasSchema := false
	hasSchemas := false
	for _, e := range d.Entries {
		if seen[e.Key] {
			v.addError(e.Span.Start, fmt.Sprintf("duplicate datasource config key %q", e.Key))
		}
		seen[e.Key] = true
		switch e.Key {
		case "provider":
			hasProvider = true
			if sl, ok := e.Value.(ast.StringLiteral); ok {
				provider = sl.Value
				if !validProviders[sl.Value] {
					v.addError(e.Span.Start, fmt.Sprintf(
						"invalid provider %q; must be one of: postgresql, mysql, sqlite", sl.Value))
				}
			} else {
				v.addError(e.Span.Start, "datasource provider must be a string")
			}
		case "url":
			hasURL = true
			v.validateDatasourceURL(e)
		case "schema":
			hasSchema = true
			if sl, ok := e.Value.(ast.StringLiteral); !ok || strings.TrimSpace(sl.Value) == "" {
				v.addError(e.Span.Start, "datasource schema must be a non-empty string")
			}
		case "schemas":
			hasSchemas = true
			v.validateDatasourceSchemas(e)
		default:
			if !knownDatasourceKeys[e.Key] {
				v.addError(e.Span.Start, fmt.Sprintf("unknown datasource config key %q", e.Key))
			}
		}
	}
	if !hasURL {
		v.addError(d.Span.Start, "datasource block requires a \"url\" entry")
	}
	if !hasProvider {
		v.addError(d.Span.Start, "datasource block requires a \"provider\" entry")
	}
	if hasSchema && hasSchemas {
		v.addError(d.Span.Start, "datasource schema and schemas are mutually exclusive")
	}
	if (hasSchema || hasSchemas) && provider != "" && provider != "postgresql" {
		v.addError(d.Span.Start, "datasource schema/schemas are only supported by postgresql")
	}
}

func (v *validator) validateDatasourceURL(e ast.ConfigEntry) {
	switch value := e.Value.(type) {
	case ast.StringLiteral:
		if strings.TrimSpace(value.Value) == "" {
			v.addError(e.Span.Start, "datasource url must not be empty")
		}
	case ast.FunctionCall:
		if value.Name != "env" || len(value.Args) != 1 {
			v.addError(e.Span.Start, "datasource url must be a string or env(\"NAME\")")
			return
		}
		if name, ok := value.Args[0].(ast.StringLiteral); !ok || strings.TrimSpace(name.Value) == "" {
			v.addError(e.Span.Start, "env() requires exactly one non-empty string argument")
		}
	default:
		v.addError(e.Span.Start, "datasource url must be a string or env(\"NAME\")")
	}
}

func (v *validator) validateDatasourceSchemas(e ast.ConfigEntry) {
	arr, ok := e.Value.(ast.ArrayLiteral)
	if !ok || len(arr.Elements) == 0 {
		v.addError(e.Span.Start, "datasource schemas must be a non-empty string array")
		return
	}
	seen := make(map[string]bool)
	for _, elem := range arr.Elements {
		sl, ok := elem.(ast.StringLiteral)
		if !ok || strings.TrimSpace(sl.Value) == "" {
			v.addError(elem.ExprSpan().Start, "datasource schemas values must be non-empty strings")
			continue
		}
		if seen[sl.Value] {
			v.addError(elem.ExprSpan().Start, fmt.Sprintf("duplicate datasource schema %q", sl.Value))
		}
		seen[sl.Value] = true
	}
}

// ---------------------------------------------------------------------------
// Model validation
// ---------------------------------------------------------------------------

func (v *validator) validateModelNames(models []ast.ModelDecl) {
	seen := make(map[string]bool)
	for _, m := range models {
		if seen[m.Name] {
			v.addError(m.Span.Start, fmt.Sprintf("duplicate model name %q", m.Name))
		}
		seen[m.Name] = true
		v.validateModelNaming(m)
	}
}

func (v *validator) validateModelNaming(m ast.ModelDecl) {
	if len(m.Name) > 0 {
		first, _ := utf8.DecodeRuneInString(m.Name)
		if unicode.IsUpper(first) {
			return
		}
		v.addError(m.Span.Start, fmt.Sprintf("model name %q must start with an uppercase letter", m.Name))
	}
}

func (v *validator) validateModel(m ast.ModelDecl) {
	// Empty model body check (backward compatibility).
	if len(m.Fields) == 0 {
		v.addError(m.Span.Start, "model "+m.Name+" has no fields")
	}

	fields := make(map[string]*ast.FieldDecl, len(m.Fields))
	v.modelFields[m.Name] = fields
	idCount := 0

	for i := range m.Fields {
		f := &m.Fields[i]
		if fields[f.Name] != nil {
			v.addError(f.Span.Start, fmt.Sprintf("duplicate field name %q in model %q", f.Name, m.Name))
		}
		fields[f.Name] = f

		if len(f.Name) > 0 {
			first, _ := utf8.DecodeRuneInString(f.Name)
			if !unicode.IsLower(first) {
				v.addError(f.Span.Start, fmt.Sprintf("field name %q must start with a lowercase letter", f.Name))
			}
		}

		if !v.isKnownType(f.Type.Name) {
			v.addError(f.Type.Span.Start, fmt.Sprintf("unknown type %q", f.Type.Name))
		}

		for _, a := range f.Attributes {
			v.validateFieldAttribute(a, *f, m)
			if a.Name == "id" {
				idCount++
			}
		}
	}

	keyNames := v.validateIndexOwnership(m)
	checks := map[string]bool{}
	hasModelID := false
	for _, a := range m.Attributes {
		if a.Name == "id" {
			hasModelID = true
		}
		if a.Name == "check" {
			v.validateCheck(a, checks, keyNames)
			continue
		}
		v.validateModelAttribute(a, m)
	}

	if idCount > 1 {
		v.addError(m.Span.Start, fmt.Sprintf("model %q has @id on multiple fields", m.Name))
	}
	if idCount > 0 && hasModelID {
		v.addError(m.Span.Start, fmt.Sprintf("model %q has both field-level @id and model-level @@id", m.Name))
	}
}

func (v *validator) validateFieldAttribute(a ast.Attribute, f ast.FieldDecl, m ast.ModelDecl) {
	if strings.HasPrefix(a.Name, "db.") {
		v.validateNativeType(a, f)
		return
	}
	switch a.Name {
	case "id":
		if len(a.Args) != 0 {
			v.addError(a.Span.Start, "@id does not accept arguments")
		}
		if f.Type.IsOptional {
			v.addError(a.Span.Start, "@id field cannot be optional")
		}
		if f.Type.IsList {
			v.addError(a.Span.Start, "@id field cannot be a list")
		}
		if v.typeKinds[f.Type.Name] == "model" {
			v.addError(a.Span.Start, "@id cannot be used on relation fields")
		}
	case "unique":
		if len(a.Args) != 0 {
			v.addError(a.Span.Start, "@unique does not accept arguments")
		}
		if v.typeKinds[f.Type.Name] == "model" {
			v.addError(a.Span.Start, "@unique cannot be used on relation fields")
		}
	case "identity":
		if v.provider != "" && v.provider != "postgresql" {
			v.addError(a.Span.Start, "@identity is only supported by postgresql")
		}
		if f.Type.IsList || f.Type.IsOptional || !containsString(integerScalars, f.Type.Name) {
			v.addError(a.Span.Start, "@identity requires a non-null scalar Int, SmallInt or BigInt")
		}
		if fieldHasAttr(f, "default") || fieldHasAttr(f, "generated") {
			v.addError(a.Span.Start, "@identity conflicts with @default or generated columns")
		}
		count := 0
		for _, attr := range f.Attributes {
			if attr.Name == "identity" {
				count++
			}
		}
		if count > 1 {
			v.addError(a.Span.Start, "duplicate @identity")
		}
		var mode string
		if len(a.Args) == 1 && a.Args[0].Name == "" {
			if id, ok := a.Args[0].Value.(ast.Identifier); ok {
				mode = id.Name
			}
		}
		if mode != "Always" && mode != "ByDefault" {
			v.addError(a.Span.Start, "expected @identity(Always) or @identity(ByDefault)")
		}
	case "default":
		if len(a.Args) != 1 {
			v.addError(a.Span.Start, "@default requires exactly one argument")
		} else {
			v.validateDefaultArg(a.Args[0], f)
		}
	case "map":
		if len(a.Args) != 1 {
			v.addError(a.Span.Start, "@map requires exactly one argument")
		} else if _, ok := a.Args[0].Value.(ast.StringLiteral); !ok {
			v.addError(a.Span.Start, "@map argument must be a string")
		}
	case "relation":
		v.validateRelation(a, f, m)
	case "updatedAt":
		if len(a.Args) != 0 {
			v.addError(a.Span.Start, "@updatedAt does not accept arguments")
		}
		if f.Type.Name != "DateTime" || f.Type.IsList {
			v.addError(a.Span.Start, "@updatedAt is only valid on DateTime fields (non-list)")
		}
	default:
		v.addError(a.Span.Start, fmt.Sprintf("unknown field attribute @%s", a.Name))
	}
}

// nativeTypeSpec describes a @db.* native type: the field scalar types it can
// annotate, its maximum argument count, and the providers whose DDL accepts
// the rendered type (pkg/tooling/migrate renders @db.Name(args) as
// NAME(args)). SQLite accepts any declared type name.
type nativeTypeSpec struct {
	scalars   []string
	maxArgs   int
	providers []string
}

var (
	integerScalars = []string{"Int", "SmallInt", "BigInt"}
	allProviders   = []string{"postgresql", "mysql", "sqlite"}
)

var nativeTypeSpecs = map[string]nativeTypeSpec{
	"Float":             {scalars: []string{"Float"}, providers: []string{"mysql"}},
	"Double":            {scalars: []string{"Float"}, providers: []string{"mysql"}},
	"DateTime":          {scalars: []string{"DateTime"}, providers: []string{"mysql"}, maxArgs: 1},
	"TinyText":          {scalars: []string{"String"}, providers: []string{"mysql"}},
	"MediumText":        {scalars: []string{"String"}, providers: []string{"mysql"}},
	"LongText":          {scalars: []string{"String"}, providers: []string{"mysql"}},
	"TinyBlob":          {scalars: []string{"Bytes"}, providers: []string{"mysql"}},
	"MediumBlob":        {scalars: []string{"Bytes"}, providers: []string{"mysql"}},
	"LongBlob":          {scalars: []string{"Bytes"}, providers: []string{"mysql"}},
	"MediumInt":         {scalars: integerScalars, providers: []string{"mysql"}},
	"UnsignedTinyInt":   {scalars: integerScalars, providers: []string{"mysql"}},
	"UnsignedSmallInt":  {scalars: integerScalars, providers: []string{"mysql"}},
	"UnsignedMediumInt": {scalars: integerScalars, providers: []string{"mysql"}},
	"Float4":            {scalars: []string{"Float"}, providers: []string{"postgresql"}},
	"Float8":            {scalars: []string{"Float"}, providers: []string{"postgresql"}},
	"VarChar":           {scalars: []string{"String"}, maxArgs: 1, providers: allProviders},
	"Char":              {scalars: []string{"String"}, maxArgs: 1, providers: allProviders},
	"Text":              {scalars: []string{"String"}, providers: allProviders},
	"Decimal":           {scalars: []string{"Decimal"}, maxArgs: 2, providers: allProviders},
	"Json":              {scalars: []string{"Json"}, providers: allProviders},
	"JsonB":             {scalars: []string{"Json"}, providers: []string{"postgresql", "sqlite"}},
	"Uuid":              {scalars: []string{"String", "UUID"}, providers: []string{"postgresql", "sqlite"}},
	"Timestamp":         {scalars: []string{"DateTime"}, maxArgs: 1, providers: allProviders},
	"Timestamptz":       {scalars: []string{"DateTime"}, maxArgs: 1, providers: []string{"postgresql", "sqlite"}},
	"Date":              {scalars: []string{"DateTime"}, providers: allProviders},
	"Time":              {scalars: []string{"DateTime"}, maxArgs: 1, providers: allProviders},
	"Bytes":             {scalars: []string{"Bytes"}, providers: []string{"sqlite"}},
	"Blob":              {scalars: []string{"Bytes"}, providers: []string{"mysql", "sqlite"}},
	"TinyInt":           {scalars: append([]string{"Boolean"}, integerScalars...), maxArgs: 1, providers: []string{"mysql", "sqlite"}},
	"SmallInt":          {scalars: integerScalars, providers: allProviders},
	"Int":               {scalars: integerScalars, providers: allProviders},
	"BigInt":            {scalars: integerScalars, providers: allProviders},
	"UnsignedInt":       {scalars: integerScalars, providers: []string{"mysql", "sqlite"}},
	"UnsignedBigInt":    {scalars: []string{"BigInt"}, providers: []string{"mysql", "sqlite"}},
}

func (v *validator) validateNativeType(a ast.Attribute, f ast.FieldDecl) {
	name := strings.TrimPrefix(a.Name, "db.")
	spec, known := nativeTypeSpecs[name]
	if !known {
		v.addError(a.Span.Start, fmt.Sprintf("unknown native type @db.%s", name))
		return
	}
	for _, arg := range a.Args {
		n, ok := arg.Value.(ast.NumberLiteral)
		if !ok || n.IsFloat {
			v.addError(arg.Span.Start, "native type arguments must be integers")
		}
	}
	if len(a.Args) > spec.maxArgs {
		v.addError(a.Span.Start, fmt.Sprintf("@db.%s accepts at most %d argument(s), got %d", name, spec.maxArgs, len(a.Args)))
	}
	if v.provider == "mysql" && name == "VarChar" && len(a.Args) == 0 {
		v.addError(a.Span.Start, "@db.VarChar requires a length argument on mysql")
	}
	if !containsString(spec.scalars, f.Type.Name) {
		v.addError(a.Span.Start, fmt.Sprintf("@db.%s is not compatible with field type %s (allowed: %s)", name, f.Type.Name, strings.Join(spec.scalars, ", ")))
	}
	if validProviders[v.provider] && !containsString(spec.providers, v.provider) {
		v.addError(a.Span.Start, fmt.Sprintf("@db.%s is not supported by provider %s", name, v.provider))
	}
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func (v *validator) validateDefaultArg(arg ast.AttributeArg, f ast.FieldDecl) {
	if fc, ok := arg.Value.(ast.FunctionCall); ok {
		v.validateDefaultFunction(fc, f)
		return
	}
	if f.Type.IsList {
		v.validateListDefaultArg(arg, f)
		return
	}
	switch f.Type.Name {
	case "String":
		if _, ok := arg.Value.(ast.StringLiteral); !ok {
			v.addError(arg.Span.Start,
				"@default value for String field must be a string or function call")
		}
	case "Int", "SmallInt", "BigInt", "Float", "Decimal":
		if n, ok := arg.Value.(ast.NumberLiteral); !ok {
			v.addError(arg.Span.Start, fmt.Sprintf(
				"@default value for %s field must be a number or function call", f.Type.Name))
		} else if n.IsFloat && containsString(integerScalars, f.Type.Name) {
			v.addError(arg.Span.Start, fmt.Sprintf(
				"@default value for %s field must be an integer or function call", f.Type.Name))
		}
	case "Boolean":
		if _, ok := arg.Value.(ast.BooleanLiteral); !ok {
			v.addError(arg.Span.Start,
				"@default value for Boolean field must be a boolean or function call")
		}
	case "UUID", "DateTime", "Json":
		if _, ok := arg.Value.(ast.StringLiteral); !ok {
			v.addError(arg.Span.Start, fmt.Sprintf(
				"@default value for %s field must be a string or function call", f.Type.Name))
		}
	default:
		if v.typeKinds[f.Type.Name] == "enum" {
			id, ok := arg.Value.(ast.Identifier)
			if !ok {
				v.addError(arg.Span.Start, fmt.Sprintf(
					"@default value for enum %s must be an enum value identifier or function call", f.Type.Name))
			} else if vals := v.enumValues[f.Type.Name]; vals != nil && !vals[id.Name] {
				v.addError(arg.Span.Start, fmt.Sprintf(
					"@default value %q is not a member of enum %s", id.Name, f.Type.Name))
			}
		}
	}
}

func (v *validator) validateDefaultFunction(fc ast.FunctionCall, f ast.FieldDecl) {
	requireArgs := func(n int) {
		if len(fc.Args) != n {
			v.addError(fc.Span.Start, fmt.Sprintf("%s() requires %d argument(s)", fc.Name, n))
		}
	}
	switch fc.Name {
	case "now":
		requireArgs(0)
		if f.Type.Name != "DateTime" {
			v.addError(fc.Span.Start, "now() is only valid for DateTime fields")
		}
	case "autoincrement":
		requireArgs(0)
		if f.Type.Name != "Int" && f.Type.Name != "SmallInt" && f.Type.Name != "BigInt" {
			v.addError(fc.Span.Start, "autoincrement() is only valid for integer fields")
		}
	case "uuid":
		requireArgs(0)
		if f.Type.Name != "UUID" && f.Type.Name != "String" {
			v.addError(fc.Span.Start, "uuid() is only valid for UUID or String fields")
		}
	case "cuid":
		requireArgs(0)
		if f.Type.Name != "String" {
			v.addError(fc.Span.Start, "cuid() is only valid for String fields")
		}
	case "dbgenerated":
		requireArgs(1)
		if len(fc.Args) == 1 {
			if sl, ok := fc.Args[0].(ast.StringLiteral); !ok {
				v.addError(fc.Args[0].ExprSpan().Start, "dbgenerated() argument must be a string")
			} else if strings.TrimSpace(sl.Value) == "" {
				v.addError(fc.Args[0].ExprSpan().Start, "dbgenerated() argument must be a non-empty SQL expression")
			}
		}
	default:
		v.addError(fc.Span.Start, fmt.Sprintf("unknown default function %q", fc.Name))
	}
}

func (v *validator) validateListDefaultArg(arg ast.AttributeArg, f ast.FieldDecl) {
	arr, ok := arg.Value.(ast.ArrayLiteral)
	if !ok {
		v.addError(arg.Span.Start, fmt.Sprintf(
			"@default value for %s[] field must be an array literal or function call", f.Type.Name))
		return
	}
	for _, elem := range arr.Elements {
		switch f.Type.Name {
		case "String", "UUID", "Bytes", "Json":
			if _, ok := elem.(ast.StringLiteral); !ok {
				v.addError(elem.ExprSpan().Start, fmt.Sprintf(
					"@default array values for %s[] field must be strings", f.Type.Name))
			}
		case "Int", "SmallInt", "BigInt", "Float", "Decimal":
			if n, ok := elem.(ast.NumberLiteral); !ok {
				v.addError(elem.ExprSpan().Start, fmt.Sprintf(
					"@default array values for %s[] field must be numbers", f.Type.Name))
			} else if n.IsFloat && containsString(integerScalars, f.Type.Name) {
				v.addError(elem.ExprSpan().Start, fmt.Sprintf(
					"@default array values for %s[] field must be integers", f.Type.Name))
			}
		case "Boolean":
			if _, ok := elem.(ast.BooleanLiteral); !ok {
				v.addError(elem.ExprSpan().Start,
					"@default array values for Boolean[] field must be booleans")
			}
		case "DateTime":
			if _, ok := elem.(ast.StringLiteral); !ok {
				v.addError(elem.ExprSpan().Start,
					"@default array values for DateTime[] field must be strings or use a function default")
			}
		}
	}
}

func (v *validator) validateRelation(a ast.Attribute, f ast.FieldDecl, m ast.ModelDecl) {
	if scalarTypes[f.Type.Name] || v.typeKinds[f.Type.Name] != "model" {
		v.addError(a.Span.Start, "@relation is only valid on fields with a model type")
	}

	hasFields := false
	hasReferences := false

	seenArgs := make(map[string]bool)
	for _, arg := range a.Args {
		key := arg.Name
		if key == "" {
			key = "name"
		}
		if seenArgs[key] {
			v.addError(arg.Span.Start, fmt.Sprintf("duplicate @relation argument %q", key))
		}
		seenArgs[key] = true
		switch arg.Name {
		case "fields":
			if f.Type.IsList {
				v.addError(arg.Span.Start, "@relation on list fields cannot specify fields")
			}
			hasFields = true
			if arr, ok := arg.Value.(ast.ArrayLiteral); ok {
				fmap := make(map[string]bool)
				for _, ff := range m.Fields {
					fmap[ff.Name] = true
				}
				if len(arr.Elements) == 0 {
					v.addError(arg.Span.Start, "@relation fields must not be empty")
				}
				seen := make(map[string]bool)
				for _, elem := range arr.Elements {
					if id, ok := elem.(ast.Identifier); ok {
						if seen[id.Name] {
							v.addError(id.Span.Start, fmt.Sprintf("duplicate @relation field %q", id.Name))
						}
						seen[id.Name] = true
						if !fmap[id.Name] {
							v.addError(id.Span.Start, fmt.Sprintf(
								"@relation field %q does not exist in model %q", id.Name, m.Name))
						}
					} else {
						v.addError(elem.ExprSpan().Start, "@relation fields must be identifiers")
					}
				}
			} else {
				v.addError(arg.Span.Start, "@relation \"fields\" argument must be an array")
			}
		case "references":
			hasReferences = true
			if arr, ok := arg.Value.(ast.ArrayLiteral); !ok {
				v.addError(arg.Span.Start, "@relation \"references\" argument must be an array")
			} else {
				if len(arr.Elements) == 0 {
					v.addError(arg.Span.Start, "@relation references must not be empty")
				}
				seen := make(map[string]bool)
				for _, elem := range arr.Elements {
					id, ok := elem.(ast.Identifier)
					if !ok {
						v.addError(elem.ExprSpan().Start, "@relation references must be identifiers")
						continue
					}
					if seen[id.Name] {
						v.addError(id.Span.Start, fmt.Sprintf("duplicate @relation reference %q", id.Name))
					}
					seen[id.Name] = true
				}
			}
		case "onDelete", "onUpdate":
			value := indexOptionValue(arg.Value)
			valid := map[string]bool{"CASCADE": true, "RESTRICT": true, "NOACTION": true, "SETNULL": true, "SETDEFAULT": true}
			if !valid[strings.ToUpper(strings.ReplaceAll(value, "_", ""))] {
				v.addError(arg.Span.Start, fmt.Sprintf("invalid referential action %q", value))
			}
		case "", "name":
			if _, ok := arg.Value.(ast.StringLiteral); !ok {
				v.addError(arg.Span.Start, "@relation name must be a string")
			}
		default:
			v.addError(arg.Span.Start, fmt.Sprintf("unknown @relation argument %q", arg.Name))
		}
	}

	// A named inverse points to the foreign key on the other model. Check
	// the pair once all documents and their fields have been collected.
	if inverseName(a) != "" {
		return
	}
	if !hasFields {
		v.addError(a.Span.Start, "@relation requires a \"fields\" argument")
	}
	if !hasReferences {
		v.addError(a.Span.Start, "@relation requires a \"references\" argument")
	}
}

func inverseName(a ast.Attribute) string {
	if len(a.Args) == 1 && (a.Args[0].Name == "" || a.Args[0].Name == "name") {
		if s, ok := a.Args[0].Value.(ast.StringLiteral); ok && strings.TrimSpace(s.Value) != "" {
			return s.Value
		}
	}
	return ""
}

func namedOwners(fields map[string]*ast.FieldDecl, target, name string) int {
	matches := 0
	for _, f := range fields {
		if f.Type.Name != target {
			continue
		}
		for _, a := range f.Attributes {
			if a.Name != "relation" || !hasArgument(a, "fields") || !hasArgument(a, "references") {
				continue
			}
			for _, arg := range a.Args {
				if (arg.Name == "" || arg.Name == "name") && indexOptionValue(arg.Value) == name {
					matches++
				}
			}
		}
	}
	return matches
}

func (v *validator) validateModelAttribute(a ast.Attribute, m ast.ModelDecl) {
	switch a.Name {
	case "unmanagedIndex":
		// Validated alongside managed names.
	case "trigger":
		// Validated across the document set because name scope depends on the provider.
	case "id":
		v.validateConstraintFields(a, m, "@@id")
	case "unique":
		v.validateConstraintFields(a, m, "@@unique")
		if fieldArg, ok := indexFieldsArg(a); ok {
			if arr, ok := fieldArg.Value.(ast.ArrayLiteral); ok {
				v.validateIndexExpressions(a, len(arr.Elements), "@@unique")
			}
		}
		v.validateExpressionIndexName(a, "@@unique")
	case "index":
		fieldArg, ok := indexFieldsArg(a)
		if !ok {
			v.addError(a.Span.Start, "@@index requires at least one argument")
		} else if arr, ok := fieldArg.Value.(ast.ArrayLiteral); ok {
			for _, elem := range arr.Elements {
				if id, ok := elem.(ast.Identifier); ok {
					if v.modelFields[m.Name][id.Name] == nil {
						v.addError(id.Span.Start, fmt.Sprintf(
							"@@index references unknown field %q in model %q", id.Name, m.Name))
					}
				} else {
					v.addError(elem.ExprSpan().Start, "@@index fields must be identifiers")
				}
			}
			v.validateIndexOptions(a, len(arr.Elements))
			v.validateExpressionIndexName(a, "@@index")
		} else {
			v.addError(fieldArg.Span.Start, "@@index fields argument must be an array")
		}
	case "map":
		if len(a.Args) != 1 {
			v.addError(a.Span.Start, "@@map requires exactly one argument")
		} else if name, ok := a.Args[0].Value.(ast.StringLiteral); !ok {
			v.addError(a.Span.Start, "@@map argument must be a string")
		} else if sqlname.IsInternalTable(v.provider, name.Value) {
			v.addError(a.Span.Start, fmt.Sprintf("model %s maps to reserved GCORM internal table %q", m.Name, name.Value))
		}
	case "schema":
		if len(a.Args) != 1 {
			v.addError(a.Span.Start, "@@schema requires exactly one argument")
		} else if sl, ok := a.Args[0].Value.(ast.StringLiteral); !ok || strings.TrimSpace(sl.Value) == "" {
			v.addError(a.Span.Start, "@@schema argument must be a non-empty string")
		} else if validProviders[v.provider] && v.provider != "postgresql" {
			v.addError(a.Span.Start, fmt.Sprintf("@@schema is only supported by postgresql (provider is %s)", v.provider))
		} else if len(v.datasourceSchemas) > 0 && !containsString(v.datasourceSchemas, sl.Value) {
			v.addError(a.Span.Start, fmt.Sprintf("@@schema(%q) is not listed in datasource schemas [%s]", sl.Value, strings.Join(v.datasourceSchemas, ", ")))
		}
	default:
		v.addError(a.Span.Start, fmt.Sprintf("unknown model attribute @@%s", a.Name))
	}
}

func (v *validator) validateConstraintFields(a ast.Attribute, m ast.ModelDecl, label string) {
	fieldArg, ok := indexFieldsArg(a)
	if !ok {
		v.addError(a.Span.Start, label+" requires a fields array")
		return
	}
	arr, ok := fieldArg.Value.(ast.ArrayLiteral)
	if !ok {
		v.addError(fieldArg.Span.Start, label+" fields argument must be an array")
		return
	}
	if len(arr.Elements) == 0 {
		v.addError(fieldArg.Span.Start, label+" fields must not be empty")
	}
	seenFields := make(map[string]bool)
	seenArgs := make(map[string]bool)
	for _, arg := range a.Args {
		key := arg.Name
		if key == "" {
			key = "fields"
		}
		if key == "expressions" {
			key = "expression"
		}
		if seenArgs[key] {
			v.addError(arg.Span.Start, fmt.Sprintf("duplicate %s argument %q", label, key))
		}
		seenArgs[key] = true
		isUniqueExpression := label == "@@unique" && key == "expression"
		if label == "@@unique" && key == "where" {
			v.validateIndexPredicate(arg, label)
			continue
		}
		if key != "fields" && key != "name" && !isUniqueExpression {
			v.addError(arg.Span.Start, fmt.Sprintf("unknown %s argument %q", label, key))
		}
		if key == "name" {
			if _, ok := arg.Value.(ast.StringLiteral); !ok {
				v.addError(arg.Span.Start, label+" name must be a string")
			}
		}
	}
	fields := v.modelFields[m.Name]
	expressions := attributeIndexExpressions(a, len(arr.Elements))
	for i, elem := range arr.Elements {
		id, ok := elem.(ast.Identifier)
		if !ok {
			v.addError(elem.ExprSpan().Start, label+" fields must be identifiers")
			continue
		}
		if mf := fields[id.Name]; mf == nil {
			v.addError(id.Span.Start, fmt.Sprintf("%s references unknown field %q in model %q", label, id.Name, m.Name))
		} else {
			if v.typeKinds[mf.Type.Name] == "model" {
				v.addError(id.Span.Start, fmt.Sprintf("%s cannot reference relation field %q", label, id.Name))
			} else if label == "@@id" {
				if mf.Type.IsOptional {
					v.addError(id.Span.Start, fmt.Sprintf("@@id field %q cannot be optional", id.Name))
				}
				if mf.Type.IsList {
					v.addError(id.Span.Start, fmt.Sprintf("@@id field %q cannot be a list", id.Name))
				}
			}
		}
		isExpressionItem := i < len(expressions) && strings.TrimSpace(expressions[i]) != ""
		if seenFields[id.Name] && !isExpressionItem {
			v.addError(id.Span.Start, fmt.Sprintf("%s contains duplicate field %q", label, id.Name))
		}
		seenFields[id.Name] = true
	}
}

func hasArgument(a ast.Attribute, name string) bool {
	for _, arg := range a.Args {
		if arg.Name == name {
			return true
		}
	}
	return false
}

func (v *validator) validateExpressionIndexName(a ast.Attribute, label string) {
	if label == "@@unique" && hasArgument(a, "where") {
		for _, arg := range a.Args {
			if name, ok := arg.Value.(ast.StringLiteral); arg.Name == "name" && ok && validDatabaseName(name.Value, v.provider) {
				return
			}
		}
		v.addError(a.Span.Start, "@@unique with where requires an explicit non-empty name")
		return
	}
	if !attributeHasIndexExpression(a) {
		return
	}
	for _, arg := range a.Args {
		if arg.Name != "name" {
			continue
		}
		if value, ok := arg.Value.(ast.StringLiteral); ok && validDatabaseName(value.Value, v.provider) {
			return
		}
	}
	v.addError(a.Span.Start, label+" with expressions requires an explicit non-empty name")
}

func attributeHasIndexExpression(a ast.Attribute) bool {
	for _, expression := range attributeIndexExpressions(a, 0) {
		if strings.TrimSpace(expression) != "" {
			return true
		}
	}
	return false
}

func attributeIndexExpressions(a ast.Attribute, fieldCount int) []string {
	for _, arg := range a.Args {
		if arg.Name != "expression" && arg.Name != "expressions" {
			continue
		}
		values := indexOptionExprs(arg.Value)
		out := make([]string, len(values))
		for i, value := range values {
			if literal, ok := value.(ast.StringLiteral); ok {
				out[i] = literal.Value
			}
		}
		if len(out) == 1 && fieldCount > 1 {
			repeated := make([]string, fieldCount)
			for i := range repeated {
				repeated[i] = out[0]
			}
			return repeated
		}
		return out
	}
	return nil
}

func indexFieldsArg(a ast.Attribute) (ast.AttributeArg, bool) {
	for _, arg := range a.Args {
		if arg.Name == "" || arg.Name == "fields" {
			return arg, true
		}
	}
	return ast.AttributeArg{}, false
}

func (v *validator) validateIndexPredicate(arg ast.AttributeArg, label string) {
	where, ok := arg.Value.(ast.StringLiteral)
	if !ok && label == "@@index" {
		v.addError(arg.Span.Start, label+" where must be a string")
		return
	}
	if !ok || strings.TrimSpace(where.Value) == "" || strings.ContainsRune(where.Value, 0) {
		v.addError(arg.Span.Start, label+" where must be a non-empty SQL string without NUL bytes")
		return
	}
	var err error
	switch v.provider {
	case "mysql":
		v.addError(arg.Span.Start, label+" where (partial index) is not supported by mysql")
	case "sqlite":
		err = sqlitelex.CheckPredicate(where.Value)
	default:
		err = pgsql.CheckExpression(where.Value)
	}
	if err != nil {
		v.addError(arg.Span.Start, label+" where: "+err.Error())
	}
}

func (v *validator) validateIndexOptions(a ast.Attribute, fieldCount int) {
	seen := make(map[string]bool)
	for _, arg := range a.Args {
		key := arg.Name
		switch key {
		case "":
			key = "fields"
		case "expressions":
			key = "expression"
		}
		if seen[key] && (key == "fields" || key == "expression" || key == "name" || key == "where") {
			v.addError(arg.Span.Start, fmt.Sprintf("duplicate @@index argument %q", key))
		}
		seen[key] = true
		switch arg.Name {
		case "", "fields":
			continue
		case "unique":
			v.addError(arg.Span.Start, "@@index does not accept unique; use @@unique(..., name: ..., where: ...) for a partial unique index")
		case "name":
			if _, ok := arg.Value.(ast.StringLiteral); !ok {
				v.addError(arg.Span.Start, "@@index name must be a string")
			}
		case "where":
			v.validateIndexPredicate(arg, "@@index")
		case "sort", "order":
			v.validateIndexOptionValues(arg, fieldCount, map[string]bool{"ASC": true, "DESC": true}, "@@index "+arg.Name+" values must be Asc or Desc")
		case "nulls":
			if v.provider == "mysql" {
				v.addError(arg.Span.Start, "@@index nulls is not supported by mysql")
			}
			v.validateIndexOptionValues(arg, fieldCount, map[string]bool{"FIRST": true, "LAST": true}, "@@index nulls values must be First or Last")
		case "opclass", "opclasses", "ops":
			if v.provider == "mysql" || v.provider == "sqlite" {
				v.addError(arg.Span.Start, "@@index "+arg.Name+" is only supported by postgresql")
			}
			v.validateIndexOptionValues(arg, fieldCount, nil, "")
		case "collate", "collation":
			v.validateIndexOptionValues(arg, fieldCount, nil, "")
		case "expression", "expressions":
			v.validateIndexExpressionArg(arg, fieldCount, "@@index")
		default:
			v.addWarning(arg.Span.Start, fmt.Sprintf("unknown @@index argument %q", arg.Name))
		}
	}
}

func (v *validator) validateIndexExpressions(a ast.Attribute, fieldCount int, label string) {
	for _, arg := range a.Args {
		if arg.Name == "expression" || arg.Name == "expressions" {
			v.validateIndexExpressionArg(arg, fieldCount, label)
		}
	}
}

func (v *validator) validateIndexExpressionArg(arg ast.AttributeArg, fieldCount int, label string) {
	values := indexOptionExprs(arg.Value)
	if len(values) != 1 && len(values) != fieldCount {
		v.addError(arg.Span.Start, fmt.Sprintf("%s %s option has %d value(s), expected 1 or %d", label, arg.Name, len(values), fieldCount))
		return
	}
	hasExpression := false
	for _, expr := range values {
		literal, ok := expr.(ast.StringLiteral)
		if !ok {
			v.addError(expr.ExprSpan().Start, label+" "+arg.Name+" values must be strings")
			continue
		}
		if err := pgsql.CheckExpression(literal.Value); err != nil {
			v.addError(literal.Span.Start, label+" expression: "+err.Error())
		}
		if strings.TrimSpace(literal.Value) != "" {
			hasExpression = true
		}
	}
	if !hasExpression {
		v.addError(arg.Span.Start, label+" "+arg.Name+" must contain at least one non-empty expression")
	}
}

func (v *validator) validateIndexOptionValues(arg ast.AttributeArg, fieldCount int, allowed map[string]bool, message string) {
	values := indexOptionExprs(arg.Value)
	if len(values) > 1 && len(values) != fieldCount {
		v.addError(arg.Span.Start, fmt.Sprintf("@@index %s option has %d value(s), expected 1 or %d", arg.Name, len(values), fieldCount))
		return
	}
	for _, expr := range values {
		value := strings.ToUpper(strings.TrimSpace(indexOptionValue(expr)))
		if value == "" {
			continue
		}
		if allowed != nil && !allowed[value] {
			v.addError(expr.ExprSpan().Start, message)
		}
	}
}

func indexOptionExprs(expr ast.Expression) []ast.Expression {
	if arr, ok := expr.(ast.ArrayLiteral); ok {
		return arr.Elements
	}
	return []ast.Expression{expr}
}

func indexOptionValue(expr ast.Expression) string {
	switch v := expr.(type) {
	case ast.Identifier:
		return v.Name
	case ast.StringLiteral:
		return v.Value
	default:
		return ""
	}
}

// ---------------------------------------------------------------------------
// Enum validation
// ---------------------------------------------------------------------------

func (v *validator) validateEnumNames(enums []ast.EnumDecl) {
	seen := make(map[string]bool)
	for _, e := range enums {
		if seen[e.Name] {
			v.addError(e.Span.Start, fmt.Sprintf("duplicate enum name %q", e.Name))
		}
		seen[e.Name] = true
		v.validateEnumNaming(e)
	}
}

func (v *validator) validateEnumNaming(e ast.EnumDecl) {
	if len(e.Name) > 0 {
		first, _ := utf8.DecodeRuneInString(e.Name)
		if unicode.IsUpper(first) {
			return
		}
		v.addError(e.Span.Start, fmt.Sprintf("enum name %q must start with an uppercase letter", e.Name))
	}
}

func (v *validator) validateEnum(e ast.EnumDecl) {
	seen := make(map[string]bool)
	for _, a := range e.Attributes {
		if a.Name != "map" {
			v.addError(a.Span.Start, fmt.Sprintf("unknown enum attribute @@%s", a.Name))
			continue
		}
		if len(a.Args) != 1 {
			v.addError(a.Span.Start, "@@map requires exactly one argument")
		} else if name, ok := a.Args[0].Value.(ast.StringLiteral); !ok {
			v.addError(a.Span.Start, "@@map argument must be a string")
		} else if (v.provider == "" || v.provider == "postgresql") && sqlname.IsInternalTable(v.provider, name.Value) {
			v.addError(a.Span.Start, fmt.Sprintf("enum %s conflicts with reserved GCORM internal table %q", e.Name, name.Value))
		}
	}
	for _, val := range e.Values {
		if seen[val.Name] {
			v.addError(val.Span.Start, fmt.Sprintf(
				"duplicate enum value %q in enum %q", val.Name, e.Name))
		}
		seen[val.Name] = true
		for _, a := range val.Attributes {
			if a.Name != "map" {
				v.addError(a.Span.Start, fmt.Sprintf("unknown enum value attribute @%s", a.Name))
			} else if len(a.Args) != 1 {
				v.addError(a.Span.Start, "@map requires exactly one argument")
			} else if _, ok := a.Args[0].Value.(ast.StringLiteral); !ok {
				v.addError(a.Span.Start, "@map argument must be a string")
			}
		}

		if val.Name != strings.ToUpper(val.Name) {
			v.addWarning(val.Span.Start, fmt.Sprintf(
				"enum value %q should be all uppercase", val.Name))
		}
	}
}

// ---------------------------------------------------------------------------
// Cross-reference validation (DocumentSet only)
// ---------------------------------------------------------------------------

func (v *validator) validateCrossReferences(ds *ast.DocumentSet) {
	modelFields := v.modelFields
	modelUnique := make(map[string]map[string]bool, 8)
	for _, doc := range ds.Documents {
		for _, m := range doc.Models {
			unique := make(map[string]bool, 4)
			for _, f := range m.Fields {
				for _, a := range f.Attributes {
					if a.Name == "id" || a.Name == "unique" {
						unique[f.Name] = true
					}
				}
			}
			for _, a := range m.Attributes {
				if a.Name != "id" && a.Name != "unique" {
					continue
				}
				if a.Name == "unique" && (attributeHasIndexExpression(a) || hasArgument(a, "where")) {
					continue
				}
				if arg, ok := indexFieldsArg(a); ok {
					if arr, ok := arg.Value.(ast.ArrayLiteral); ok {
						var names []string
						for _, e := range arr.Elements {
							if id, ok := e.(ast.Identifier); ok {
								names = append(names, id.Name)
							}
						}
						unique[strings.Join(names, ",")] = true
					}
				}
			}
			modelUnique[m.Name] = unique
		}
	}

	for _, doc := range ds.Documents {
		for _, m := range doc.Models {
			for _, f := range m.Fields {
				for _, a := range f.Attributes {
					if a.Name != "relation" {
						continue
					}
					refModel := f.Type.Name
					refFields, ok := modelFields[refModel]
					if !ok {
						continue
					}
					if name := inverseName(a); name != "" {
						if namedOwners(refFields, m.Name, name) != 1 {
							v.addError(a.Span.Start, fmt.Sprintf("@relation %q requires exactly one matching foreign key on model %q", name, refModel))
						}
						continue
					}
					var localNames, refNames []string
					var onDelete, onUpdate string
					for _, arg := range a.Args {
						if arg.Name == "onDelete" {
							onDelete = indexOptionValue(arg.Value)
						}
						if arg.Name == "onUpdate" {
							onUpdate = indexOptionValue(arg.Value)
						}
						if arg.Name != "references" && arg.Name != "fields" {
							continue
						}
						arr, ok := arg.Value.(ast.ArrayLiteral)
						if !ok {
							continue
						}
						for _, elem := range arr.Elements {
							id, ok := elem.(ast.Identifier)
							if !ok {
								continue
							}
							if arg.Name == "fields" {
								localNames = append(localNames, id.Name)
								continue
							}
							refNames = append(refNames, id.Name)
							if _, exists := refFields[id.Name]; !exists {
								v.addError(id.Span.Start, fmt.Sprintf(
									"@relation references unknown field %q on model %q",
									id.Name, refModel))
							}
						}
					}
					if len(localNames) != len(refNames) {
						v.addError(a.Span.Start, fmt.Sprintf("@relation fields and references must have the same length (got %d and %d)", len(localNames), len(refNames)))
					}
					for i := 0; i < len(localNames) && i < len(refNames); i++ {
						lf, lok := modelFields[m.Name][localNames[i]]
						rf, rok := refFields[refNames[i]]
						if lok && v.typeKinds[lf.Type.Name] == "model" {
							v.addError(a.Span.Start, fmt.Sprintf("@relation field %q must be a scalar or enum field, not a relation", localNames[i]))
						}
						if rok && v.typeKinds[rf.Type.Name] == "model" {
							v.addError(a.Span.Start, fmt.Sprintf("@relation referenced field %q must be a scalar or enum field, not a relation", refNames[i]))
						}
						if lok && rok && (lf.Type.Name != rf.Type.Name || lf.Type.IsList || rf.Type.IsList) {
							v.addError(a.Span.Start, fmt.Sprintf("@relation field %q type %s does not match referenced field %q type %s", localNames[i], lf.Type.String(), refNames[i], rf.Type.String()))
						}
						if strings.EqualFold(strings.ReplaceAll(onDelete, "_", ""), "SetNull") && lok && !lf.Type.IsOptional {
							v.addError(a.Span.Start, "onDelete: SetNull requires optional relation fields")
						}
						if strings.EqualFold(strings.ReplaceAll(onUpdate, "_", ""), "SetNull") && lok && !lf.Type.IsOptional {
							v.addError(a.Span.Start, "onUpdate: SetNull requires optional relation fields")
						}
						if strings.EqualFold(strings.ReplaceAll(onDelete, "_", ""), "SetDefault") && lok && !fieldHasAttr(*lf, "default") {
							v.addError(a.Span.Start, "onDelete: SetDefault requires @default on relation fields")
						}
						if strings.EqualFold(strings.ReplaceAll(onUpdate, "_", ""), "SetDefault") && lok && !fieldHasAttr(*lf, "default") {
							v.addError(a.Span.Start, "onUpdate: SetDefault requires @default on relation fields")
						}
					}
					if len(refNames) > 0 && !modelUnique[refModel][strings.Join(refNames, ",")] {
						v.addError(a.Span.Start, fmt.Sprintf("@relation references on model %q must match an id or unique constraint", refModel))
					}
				}
			}
		}
	}
}

func (v *validator) validateExpressionIndexProvider(ds *ast.DocumentSet) {
	if v.provider == "" || v.provider == "postgresql" {
		return
	}
	for _, doc := range ds.Documents {
		for _, model := range doc.Models {
			for _, attr := range model.Attributes {
				if (attr.Name == "index" || attr.Name == "unique") && attributeHasIndexExpression(attr) {
					v.addError(attr.Span.Start, fmt.Sprintf("@@%s expressions are only supported by postgresql", attr.Name))
				}
			}
		}
	}
}

func fieldHasAttr(f ast.FieldDecl, name string) bool {
	for _, a := range f.Attributes {
		if a.Name == name {
			return true
		}
	}
	return false
}

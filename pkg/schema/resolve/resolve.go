// Package resolve transforms an AST DocumentSet into a fully resolved Schema IR.
// It resolves type references, extracts attributes, and builds relation metadata.
package resolve

import (
	"crypto/sha256"
	"fmt"
	"strings"

	"github.com/arsfy/gcorm/internal/pgsql"
	"github.com/arsfy/gcorm/pkg/schema/ast"
	"github.com/arsfy/gcorm/pkg/schema/ir"
)

// Known scalar type names.
var knownScalars = map[string]bool{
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

// ResolveError represents a resolution error.
type ResolveError struct {
	Message string
	Pos     ast.Position
}

func (e *ResolveError) Error() string {
	if e.Pos.File != "" {
		return fmt.Sprintf("%s:%d:%d: %s", e.Pos.File, e.Pos.Line, e.Pos.Column, e.Message)
	}
	return e.Message
}

// Resolve takes a DocumentSet and resolves all references to produce a Schema IR.
func Resolve(ds *ast.DocumentSet) (*ir.Schema, []error) {
	r := &resolver{
		enumNames:  map[string]bool{},
		modelNames: map[string]bool{},
	}
	return r.resolve(ds)
}

type resolver struct {
	enumNames  map[string]bool
	modelNames map[string]bool
	errors     []error
}

func (r *resolver) addError(msg string, pos ast.Position) {
	r.errors = append(r.errors, &ResolveError{Message: msg, Pos: pos})
}

func (r *resolver) resolve(ds *ast.DocumentSet) (*ir.Schema, []error) {
	schema := &ir.Schema{}

	// Phase 1: collect all type names into symbol table.
	for _, doc := range ds.Documents {
		for _, m := range doc.Models {
			r.modelNames[m.Name] = true
		}
		for _, e := range doc.Enums {
			r.enumNames[e.Name] = true
		}
	}

	// Phase 2: resolve each top-level block.
	for _, doc := range ds.Documents {
		for i := range doc.Datasources {
			schema.Datasource = r.resolveDatasource(&doc.Datasources[i])
		}
		for i := range doc.Generators {
			schema.Generators = append(schema.Generators, r.resolveGenerator(&doc.Generators[i]))
		}
		for i := range doc.Models {
			schema.Models = append(schema.Models, r.resolveModel(&doc.Models[i]))
		}
		for _, d := range doc.Seeds {
			seed := &ir.Seed{Name: d.Name, Span: d.Span}
			for _, e := range d.Entries {
				switch e.Key {
				case "mode":
					seed.Mode = exprToString(e.Value)
				case "source":
					if val, ok := e.Value.(ast.StringLiteral); ok {
						seed.Source = val.Source
						seed.Checksum = fmt.Sprintf("%x", sha256.Sum256([]byte(val.Value)))
						var err error
						seed.Statements, err = pgsql.SeedStatements(val.Value)
						if err != nil {
							r.addError(err.Error(), e.Span.Start)
						}
					}
				case "dependsOn":
					seed.DependsOn = exprToStringSlice(e.Value)
				}
			}
			schema.Seeds = append(schema.Seeds, seed)
		}
		for _, decl := range doc.Functions {
			schema.Functions = append(schema.Functions, resolveFunction(decl))
		}
		for i := range doc.Enums {
			schema.Enums = append(schema.Enums, r.resolveEnum(&doc.Enums[i]))
		}
	}

	if len(schema.Functions) > 0 {
		byName := map[string]*ir.Function{}
		for _, fn := range schema.Functions {
			byName[fn.Name] = fn
		}
		for _, m := range schema.Models {
			for _, tr := range m.Triggers {
				if fn := byName[tr.Function]; fn != nil {
					tr.FunctionName = fn.DBName
					tr.FunctionSchema = fn.Schema
				}
			}
		}
	}

	return schema, r.errors
}

// ---------------------------------------------------------------------------
// Datasource
// ---------------------------------------------------------------------------

func resolveFunction(d ast.SQLDecl) *ir.Function {
	f := &ir.Function{Name: d.Name, Span: d.Span}
	for _, e := range d.Entries {
		switch e.Key {
		case "schema":
			f.Schema = exprToString(e.Value)
		case "name":
			f.DBName = exprToString(e.Value)
		case "language":
			f.Language = exprToString(e.Value)
		case "strict":
			f.Strict = exprToBool(e.Value)
		case "parallel":
			f.Parallel = exprToString(e.Value)
		case "volatility":
			f.Volatility = exprToString(e.Value)
		case "returns":
			f.Returns = pgsql.ReturnType(exprToString(e.Value))
		case "dependsOn":
			f.DependsOn = exprToStringSlice(e.Value)
		case "body":
			if s, ok := e.Value.(ast.StringLiteral); ok {
				f.Body = s.Value
				f.Source = s.Source
			}
		case "parameters":
			args, _ := e.Value.(ast.ArrayLiteral)
			for _, arg := range args.Elements {
				if p, ok := arg.(ast.FunctionCall); ok && len(p.Args) == 2 {
					f.Parameters = append(f.Parameters, ir.Parameter{Name: exprToString(p.Args[0]), Type: pgsql.ScalarType(exprToString(p.Args[1]))})
				}
			}
		}
	}
	return f
}

func (r *resolver) resolveDatasource(d *ast.DatasourceDecl) *ir.Datasource {
	ds := &ir.Datasource{
		Name: d.Name,
		Span: d.Span,
	}
	for _, entry := range d.Entries {
		switch entry.Key {
		case "provider":
			ds.Provider = exprToString(entry.Value)
		case "url":
			if fc, ok := entry.Value.(ast.FunctionCall); ok && fc.Name == "env" {
				ds.URLIsEnv = true
				if len(fc.Args) > 0 {
					ds.EnvVar = exprToString(fc.Args[0])
					ds.URL = "env(" + ds.EnvVar + ")"
				}
			} else {
				ds.URL = exprToString(entry.Value)
			}
		case "schema":
			ds.Schema = exprToString(entry.Value)
		case "schemas":
			ds.Schemas = exprToStringSlice(entry.Value)
		}
	}
	return ds
}

// ---------------------------------------------------------------------------
// Generator
// ---------------------------------------------------------------------------

func (r *resolver) generatorFeatures(entry ast.ConfigEntry) *ir.GeneratorFeatures {
	var f ir.GeneratorFeatures
	arr, ok := entry.Value.(ast.ArrayLiteral)
	if !ok {
		r.addError("generator features must be an array of strings", entry.Span.Start)
		return &f
	}
	var crud bool
	flags := map[string]*bool{
		"crud": &crud, "bulk": &f.Bulk, "relations": &f.Relations, "upsert": &f.Upsert,
		"locking": &f.Locking, "raw": &f.Raw, "aggregate": &f.Aggregate, "groupBy": &f.GroupBy,
	}
	for _, item := range arr.Elements {
		s, ok := item.(ast.StringLiteral)
		if !ok {
			r.addError("generator features must be strings", entry.Span.Start)
			continue
		}
		flag := flags[s.Value]
		switch {
		case flag == nil:
			r.addError(fmt.Sprintf("unknown generator feature %q", s.Value), entry.Span.Start)
		case *flag:
			r.addError(fmt.Sprintf("duplicate generator feature %q", s.Value), entry.Span.Start)
		default:
			*flag = true
		}
	}
	if !crud {
		r.addError("generator features must include \"crud\"", entry.Span.Start)
	}
	return &f
}

func (r *resolver) resolveGenerator(g *ast.GeneratorDecl) *ir.Generator {
	gen := &ir.Generator{
		Name: g.Name,
		Span: g.Span,
	}
	var splitSet bool
	for _, entry := range g.Entries {
		switch entry.Key {
		case "provider":
			gen.Provider = exprToString(entry.Value)
		case "output":
			gen.Output = exprToString(entry.Value)
		case "package":
			gen.Package = exprToString(entry.Value)
		case "features":
			if gen.Features != nil {
				r.addError("duplicate generator features", entry.Span.Start)
				continue
			}
			gen.Features = r.generatorFeatures(entry)
		case "splitClient":
			if splitSet {
				r.addError("duplicate generator splitClient", entry.Span.Start)
				continue
			}
			splitSet = true
			v, ok := entry.Value.(ast.BooleanLiteral)
			if !ok {
				r.addError("splitClient must be a boolean", entry.Span.Start)
			}
			gen.SplitClient = v.Value
		case "emitRuntime":
			gen.EmitRuntime = exprToBool(entry.Value)
		}
	}
	return gen
}

// ---------------------------------------------------------------------------
// Model
// ---------------------------------------------------------------------------

func (r *resolver) resolveModel(m *ast.ModelDecl) *ir.Model {
	model := &ir.Model{
		Name: m.Name,
		Span: m.Span,
	}

	// Resolve model-level attributes first.
	for _, attr := range m.Attributes {
		switch attr.Name {
		case "map":
			if len(attr.Args) > 0 {
				model.DBName = exprToString(attr.Args[0].Value)
			}
		case "schema":
			if len(attr.Args) > 0 {
				model.Schema = exprToString(attr.Args[0].Value)
			}
		case "id":
			model.PrimaryKey = r.resolveCompositePK(attr)
		case "check":
			check := &ir.Check{Span: attr.Span}
			for _, arg := range attr.Args {
				switch arg.Name {
				case "name":
					check.Name = exprToString(arg.Value)
				case "expression":
					check.Expression = strings.TrimSpace(exprToString(arg.Value))
				}
			}
			model.Checks = append(model.Checks, check)
		case "unmanagedIndex":
			if len(attr.Args) != 1 {
				r.addError("@@unmanagedIndex requires one index name", attr.Span.Start)
				continue
			}
			model.UnmanagedIndexes = append(model.UnmanagedIndexes, exprToString(attr.Args[0].Value))
		case "index":
			model.Indexes = append(model.Indexes, r.resolveIndex(attr, false))
		case "trigger":
			trigger := &ir.Trigger{}
			for _, arg := range attr.Args {
				switch arg.Name {
				case "name":
					trigger.Name = exprToString(arg.Value)
				case "timing":
					trigger.Timing = strings.ToUpper(exprToString(arg.Value))
				case "event":
					trigger.Event = strings.ToUpper(exprToString(arg.Value))
				case "events":
					for _, event := range exprToStringSlice(arg.Value) {
						trigger.Events = append(trigger.Events, strings.ToUpper(event))
					}
				case "function":
					trigger.Function = exprToString(arg.Value)
				case "args":
					trigger.Args = exprToStringSlice(arg.Value)
				case "columns":
					trigger.Columns = exprToStringSlice(arg.Value)
				case "body":
					trigger.Body = strings.TrimSpace(exprToString(arg.Value))
					if literal, ok := arg.Value.(ast.StringLiteral); ok {
						trigger.Source = literal.Source
					}
				}
			}
			model.Triggers = append(model.Triggers, trigger)
		case "unique":
			idx := r.resolveIndex(attr, true)
			if indexHasExpression(idx) || strings.TrimSpace(idx.Where) != "" {
				model.Indexes = append(model.Indexes, idx)
			} else {
				model.UniqueConstraints = append(model.UniqueConstraints, &ir.UniqueConstraint{
					Name:   idx.Name,
					Fields: idx.Fields,
				})
			}
		}
	}

	// Resolve fields.
	model.Fields = make([]*ir.Field, 0, len(m.Fields))
	fieldSlab := make([]ir.Field, len(m.Fields))
	for i := range m.Fields {
		field := r.resolveFieldInto(&fieldSlab[i], &m.Fields[i])
		model.Fields = append(model.Fields, field)

		// Track single-field @id.
		if field.IsID && model.PrimaryKey == nil {
			model.PrimaryKey = &ir.PrimaryKey{
				Fields:      []string{field.Name},
				IsComposite: false,
			}
		}

		// Build relation entry if the field references a model.
		if field.Type == ir.FieldKindRelation {
			rel := r.buildRelation(field, m.Name, &m.Fields[i])
			model.Relations = append(model.Relations, rel)
		}
	}

	return model
}

func (r *resolver) resolveFieldInto(field *ir.Field, f *ast.FieldDecl) *ir.Field {
	field.Name = f.Name
	field.IsOptional = f.Type.IsOptional
	field.IsList = f.Type.IsList
	field.Span = f.Span

	typeName := f.Type.Name
	switch {
	case knownScalars[typeName]:
		field.Type = ir.FieldKindScalar
		field.ScalarType = typeName
	case r.enumNames[typeName]:
		field.Type = ir.FieldKindEnum
		field.EnumType = typeName
	case r.modelNames[typeName]:
		field.Type = ir.FieldKindRelation
		field.ModelType = typeName
	default:
		r.addError(fmt.Sprintf("unknown type %q for field %q", typeName, f.Name), f.Span.Start)
		field.Type = ir.FieldKindScalar
		field.ScalarType = typeName
	}

	// Process field-level attributes.
	for _, attr := range f.Attributes {
		r.applyFieldAttribute(field, attr)
	}

	return field
}

func (r *resolver) applyFieldAttribute(field *ir.Field, attr ast.Attribute) {
	// Handle @db.* native type attributes.
	if strings.HasPrefix(attr.Name, "db.") {
		nativeName := strings.TrimPrefix(attr.Name, "db.")
		nt := &ir.NativeType{Name: nativeName}
		for _, arg := range attr.Args {
			nt.Args = append(nt.Args, exprToString(arg.Value))
		}
		field.NativeType = nt
		return
	}

	switch attr.Name {
	case "id":
		field.IsID = true
	case "unique":
		field.IsUnique = true
	case "identity":
		if len(attr.Args) == 1 {
			field.Identity = exprToString(attr.Args[0].Value)
		}
	case "updatedAt":
		field.IsUpdatedAt = true
	case "map":
		if len(attr.Args) > 0 {
			field.DBName = exprToString(attr.Args[0].Value)
		}
	case "default":
		if len(attr.Args) > 0 {
			field.Default = r.resolveDefault(attr.Args[0].Value)
		}
	case "relation":
		// handled at model level via buildRelation
	}
}

func (r *resolver) resolveDefault(expr ast.Expression) *ir.DefaultValue {
	dv := &ir.DefaultValue{}
	switch v := expr.(type) {
	case ast.FunctionCall:
		dv.IsFunction = true
		dv.FuncName = v.Name
		for _, arg := range v.Args {
			dv.FuncArgs = append(dv.FuncArgs, exprToString(arg))
		}
	case ast.StringLiteral:
		dv.Value = v.Value
		dv.IsString = true
	case ast.NumberLiteral:
		dv.Value = v.Value
		dv.IsNumber = true
	case ast.BooleanLiteral:
		dv.Value = fmt.Sprintf("%t", v.Value)
		dv.IsBool = true
	case ast.Identifier:
		// Enum value reference or bare identifier (e.g. autoincrement).
		dv.Value = v.Name
	case ast.ArrayLiteral:
		dv.IsArray = true
		for _, elem := range v.Elements {
			dv.ArrayValue = append(dv.ArrayValue, exprToString(elem))
		}
	}
	return dv
}

// ---------------------------------------------------------------------------
// Relations
// ---------------------------------------------------------------------------

func (r *resolver) buildRelation(field *ir.Field, fromModel string, fd *ast.FieldDecl) *ir.Relation {
	rel := &ir.Relation{
		Field:     field,
		FromModel: fromModel,
		ToModel:   field.ModelType,
	}

	// Determine relation type from modifiers.
	switch {
	case field.IsList:
		rel.Type = ir.RelationOneToMany
	case field.IsOptional:
		rel.Type = ir.RelationOneToOne
	default:
		rel.Type = ir.RelationManyToOne
	}

	// Extract @relation arguments.
	for _, attr := range fd.Attributes {
		if attr.Name != "relation" {
			continue
		}
		for _, arg := range attr.Args {
			switch arg.Name {
			case "":
				// Positional argument is the relation name.
				rel.Name = exprToString(arg.Value)
			case "name":
				rel.Name = exprToString(arg.Value)
			case "fields":
				rel.Fields = exprToStringSlice(arg.Value)
			case "references":
				rel.References = exprToStringSlice(arg.Value)
			case "onDelete":
				rel.OnDelete = exprToString(arg.Value)
			case "onUpdate":
				rel.OnUpdate = exprToString(arg.Value)
			}
		}
	}

	return rel
}

// ---------------------------------------------------------------------------
// Indexes / PrimaryKey
// ---------------------------------------------------------------------------

func (r *resolver) resolveCompositePK(attr ast.Attribute) *ir.PrimaryKey {
	pk := &ir.PrimaryKey{IsComposite: true}
	for _, arg := range attr.Args {
		if arg.Name == "" || arg.Name == "fields" {
			pk.Fields = exprToStringSlice(arg.Value)
		}
	}
	return pk
}

func (r *resolver) resolveIndex(attr ast.Attribute, isUnique bool) *ir.Index {
	idx := &ir.Index{IsUnique: isUnique, Span: attr.Span}
	for _, arg := range attr.Args {
		switch arg.Name {
		case "", "fields":
			idx.Fields = exprToStringSlice(arg.Value)
		case "name":
			idx.Name = exprToString(arg.Value)
		case "where":
			idx.Where = exprToString(arg.Value)
		}
	}
	idx.Columns = resolveIndexColumns(idx.Fields, attr.Args)
	return idx
}

func resolveIndexColumns(fields []string, args []ast.AttributeArg) []ir.IndexColumn {
	cols := make([]ir.IndexColumn, len(fields))
	for i, f := range fields {
		cols[i] = ir.IndexColumn{Field: f}
	}
	for _, arg := range args {
		values := exprToStringSlice(arg.Value)
		for i := range cols {
			value := indexOptionAt(values, i)
			switch arg.Name {
			case "sort", "order":
				cols[i].Sort = normalizeIndexKeyword(value)
			case "nulls":
				cols[i].Nulls = normalizeIndexKeyword(value)
			case "opclass", "opclasses", "ops":
				cols[i].OpClass = value
			case "collate", "collation":
				cols[i].Collation = value
			case "expression", "expressions":
				cols[i].Expression = value
			}
		}
	}
	return cols
}

func indexHasExpression(idx *ir.Index) bool {
	if idx == nil {
		return false
	}
	for _, col := range idx.Columns {
		if strings.TrimSpace(col.Expression) != "" {
			return true
		}
	}
	return false
}

func indexOptionAt(values []string, idx int) string {
	if len(values) == 0 {
		return ""
	}
	if len(values) == 1 {
		return values[0]
	}
	if idx < len(values) {
		return values[idx]
	}
	return ""
}

func normalizeIndexKeyword(v string) string {
	return strings.ToUpper(strings.TrimSpace(v))
}

// ---------------------------------------------------------------------------
// Enums
// ---------------------------------------------------------------------------

func (r *resolver) resolveEnum(e *ast.EnumDecl) *ir.Enum {
	enum := &ir.Enum{
		Name: e.Name,
		Span: e.Span,
	}
	for _, attr := range e.Attributes {
		if attr.Name == "map" && len(attr.Args) > 0 {
			enum.DBName = exprToString(attr.Args[0].Value)
		}
	}
	for _, v := range e.Values {
		ev := &ir.EnumValue{Name: v.Name}
		for _, attr := range v.Attributes {
			if attr.Name == "map" && len(attr.Args) > 0 {
				ev.DBName = exprToString(attr.Args[0].Value)
			}
		}
		enum.Values = append(enum.Values, ev)
	}
	return enum
}

// ---------------------------------------------------------------------------
// Expression helpers
// ---------------------------------------------------------------------------

func exprToString(expr ast.Expression) string {
	switch v := expr.(type) {
	case ast.StringLiteral:
		return v.Value
	case ast.NumberLiteral:
		return v.Value
	case ast.BooleanLiteral:
		return fmt.Sprintf("%t", v.Value)
	case ast.Identifier:
		return v.Name
	case ast.FunctionCall:
		return v.Name + "(...)"
	default:
		return ""
	}
}

func exprToBool(expr ast.Expression) bool {
	if b, ok := expr.(ast.BooleanLiteral); ok {
		return b.Value
	}
	return exprToString(expr) == "true"
}

func exprToStringSlice(expr ast.Expression) []string {
	switch v := expr.(type) {
	case ast.ArrayLiteral:
		var out []string
		for _, el := range v.Elements {
			out = append(out, exprToString(el))
		}
		return out
	case ast.Identifier:
		return []string{v.Name}
	default:
		s := exprToString(expr)
		if s != "" {
			return []string{s}
		}
		return nil
	}
}

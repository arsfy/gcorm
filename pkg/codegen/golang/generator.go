// Package golang implements Go code generation from a resolved GCORM schema IR.
// It produces a client/query/model package structure that provides Prisma-like
// type-safe query builders.
package golang

import (
	"bytes"
	"fmt"
	"go/format"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"text/template"
	"unicode"
	"unicode/utf8"

	"github.com/arsfy/gcorm/pkg/schema/ir"
)

// Generator produces Go source files from a resolved schema.
type Generator struct {
	schema     *ir.Schema
	pkg        string
	output     string
	dialect    string
	modulePath string
}

// GenOption configures the Generator.
type GenOption func(*Generator)

// WithModulePath sets the base Go import path for generated sub-packages.
func WithModulePath(path string) GenOption {
	return func(g *Generator) { g.modulePath = path }
}

// NewGenerator creates a new Go code generator.
func NewGenerator(schema *ir.Schema, opts ...GenOption) *Generator {
	pkg := "db"
	output := "./gen"
	dialect := "postgresql"

	if len(schema.Generators) > 0 {
		g := schema.Generators[0]
		if g.Package != "" {
			pkg = g.Package
		}
		if g.Output != "" {
			output = g.Output
		}
	}
	if schema.Datasource != nil {
		dialect = schema.Datasource.Provider
	}

	gen := &Generator{
		schema:  schema,
		pkg:     pkg,
		output:  output,
		dialect: dialect,
	}
	for _, opt := range opts {
		opt(gen)
	}
	return gen
}

// GeneratedFile represents a single generated Go source file.
type GeneratedFile struct {
	Path    string // Relative path from output root.
	Content []byte // Go source content.
}

// Generate produces all Go source files for the schema.
func (g *Generator) Generate() ([]*GeneratedFile, error) {
	if err := validateSchemaNames(g.schema); err != nil {
		return nil, err
	}

	var baseImport string
	if len(g.schema.Models) > 0 {
		baseImport = g.baseImportPath()
		if baseImport == "" {
			return nil, fmt.Errorf("cannot determine the Go module path for generated imports in output %q: no go.mod found in the output directory or any parent; pass WithModulePath to set the base import path explicitly", g.output)
		}
	}

	sortedModels := make([]*ir.Model, len(g.schema.Models))
	copy(sortedModels, g.schema.Models)
	sort.Slice(sortedModels, func(i, j int) bool { return sortedModels[i].Name < sortedModels[j].Name })

	metas := make([]*modelMeta, len(sortedModels))
	for i, m := range sortedModels {
		metas[i] = buildModelMeta(m)
	}

	plan := planGeneration(g.schema, metas)
	capacity := len(sortedModels) + 3
	if plan.split {
		capacity += len(sortedModels)
	}
	files := make([]*GeneratedFile, 0, capacity)

	// Generate model types.
	modelFiles, err := g.generateModels(sortedModels, metas)
	if err != nil {
		return nil, fmt.Errorf("generate models: %w", err)
	}
	files = append(files, modelFiles...)

	// Generate query builders.
	queryFiles, err := g.generateQueries(sortedModels, metas, baseImport, plan)
	if err != nil {
		return nil, fmt.Errorf("generate queries: %w", err)
	}
	files = append(files, queryFiles...)

	// Generate client entry point.
	var includes map[string][]includeSpec
	if plan.Relations {
		includes = buildModelIncludes(g.schema)
		for _, specs := range includes {
			for _, spec := range specs {
				if plan.targets == nil {
					plan.targets = make(map[string]bool)
				}
				plan.targets[spec.RemoteModel] = true
			}
		}
	}
	clientFile, err := g.generateClient(sortedModels, metas, baseImport, plan, includes)
	if err != nil {
		return nil, fmt.Errorf("generate client: %w", err)
	}
	files = append(files, clientFile)
	if plan.split {
		for _, mm := range metas {
			files = append(files, plan.actionFile(mm, includes[mm.model.Name], baseImport))
		}
	}

	return files, nil
}

// Manifest returns the generation manifest.
func (g *Generator) Manifest() *ir.GenerationManifest {
	m := &ir.GenerationManifest{
		Generator: "gco-go",
		Output:    g.output,
		Package:   g.pkg,
	}
	for _, model := range g.schema.Models {
		m.Models = append(m.Models, model.Name)
	}
	for _, enum := range g.schema.Enums {
		m.Enums = append(m.Enums, enum.Name)
	}
	return m
}

// generateModels produces model struct and enum type files.
func (g *Generator) generateModels(models []*ir.Model, metas []*modelMeta) ([]*GeneratedFile, error) {
	files := make([]*GeneratedFile, 0, 2)

	// Enums file.
	if len(g.schema.Enums) > 0 {
		var content []byte
		var err error
		if enumsTmpl == defaultEnumsTmplSrc {
			content, err = emitEnums(g.schema.Enums)
		} else {
			content, err = g.renderTemplate("enums", enumsTmpl, map[string]any{
				"Package": g.pkg,
				"Enums":   g.schema.Enums,
			})
		}
		if err != nil {
			return nil, err
		}
		files = append(files, &GeneratedFile{
			Path:    filepath.Join("model", "enums.go"),
			Content: content,
		})
	}

	// Model structs file.
	if len(models) > 0 {
		var content []byte
		var err error
		if modelsTmpl == defaultModelsTmplSrc {
			content, err = emitModels(metas)
		} else {
			content, err = g.renderTemplate("models", modelsTmpl, map[string]any{
				"Package": g.pkg,
				"Models":  models,
				"GoType":  goTypeForField,
			})
		}
		if err != nil {
			return nil, err
		}
		files = append(files, &GeneratedFile{
			Path:    filepath.Join("model", "models.go"),
			Content: content,
		})
	}

	return files, nil
}

// generateQueries produces query builder files per model.
func (g *Generator) generateQueries(models []*ir.Model, metas []*modelMeta, baseImport string, plan generationPlan) ([]*GeneratedFile, error) {
	files := make([]*GeneratedFile, 0, len(models))
	modelImport := baseImport + "/model"
	// The legacy templates only implement the default, single-file profile.
	useFast := plan.configured || plan.split || queryTmpl == defaultQueryTmplSrc

	for i, model := range models {
		var content []byte
		var err error
		if useFast {
			content = emitQuery(metas[i], modelImport, plan, i == 0)
		} else {
			content, err = g.renderTemplate("query_"+model.Name, queryTmpl, map[string]any{
				"Package":     g.pkg,
				"Model":       model,
				"GoType":      queryGoTypeForField,
				"SetGoType":   setGoTypeForField,
				"Lower":       toLowerFirst,
				"ModelImport": modelImport,
				"First":       i == 0,
				"BoxInt64In":  plan.boxInt64In,
			})
			if err != nil {
				return nil, err
			}
		}
		if i == 0 {
			content = append(content, sharedQueryTypes...)
			if plan.typedInt64In() {
				content = append(content, int64QueryTypes...)
			}
			if plan.Upsert {
				content = append(content, excludedType...)
			}
			if plan.Locking {
				content = append(content, lockTypes...)
			}
		}
		files = append(files, &GeneratedFile{
			Path:    filepath.Join("query", strings.ToLower(model.Name)+".go"),
			Content: content,
		})
	}

	return files, nil
}

// generatedTypeSuffixes are the query-package types that share a namespace
// with model query variables. Client-package types do not collide with them.
var generatedTypeSuffixes = []string{
	"Query", "QueryOption", "QueryConfig",
	"WhereClause", "OrderByClause", "IncludeClause",
	"TakeOption", "SkipOption", "SetClause",
	"AggregateOption", "AggregateResult", "GroupByResult",
	"CreateInput", "CreateNestedInput", "WhereUniqueInput",
}

// validateSchemaNames rejects schemas whose model or field names would produce
// colliding Go identifiers or generated file names.
func validateSchemaNames(s *ir.Schema) error {
	// Model names that differ only in case map to the same generated query
	// file (strings.ToLower(name) + ".go") and would overwrite each other.
	seenLower := make(map[string]string, len(s.Models))
	for _, m := range s.Models {
		switch m.Name {
		case "NoWait", "SkipLocked", "LockPolicy", "ExcludedColumn", "RawScan":
			return fmt.Errorf("model name %q conflicts with a generated client or query identifier", m.Name)
		}
		key := strings.ToLower(m.Name)
		if prev, ok := seenLower[key]; ok {
			return fmt.Errorf("model names %q and %q collide: both generate query/%s.go", prev, m.Name, key)
		}
		seenLower[key] = m.Name
	}

	// A model name must not collide with a type name derived from another
	// model (e.g. model "UserQuery" vs. type "UserQuery" from model "User").
	for _, m := range s.Models {
		for _, other := range s.Models {
			if len(other.Name) <= len(m.Name) || !strings.HasPrefix(other.Name, m.Name) {
				continue
			}
			tail := other.Name[len(m.Name):]
			if slices.Contains(generatedTypeSuffixes, tail) {
				return fmt.Errorf("model name %q conflicts with generated type %q for model %q; rename one of the models", other.Name, other.Name, m.Name)
			}
		}
	}

	// Field helper types are named lower(model) + Upper(field); two distinct
	// model+field pairs can produce the same helper (e.g. User.nameX and
	// UserName.x both yield userNameXField).
	type fieldRef struct{ model, field string }
	helpers := make(map[string]fieldRef)
	for _, m := range s.Models {
		fields := make(map[string]string, len(m.Fields))
		for _, f := range m.Fields {
			field := toUpperFirst(f.Name)
			if prev, ok := fields[field]; ok {
				return fmt.Errorf("fields %s.%s and %s.%s both generate Go field %q; rename one of the fields", m.Name, prev, m.Name, f.Name, field)
			}
			fields[field] = f.Name
			kind := "Field"
			if f.Type == ir.FieldKindRelation {
				kind = "Relation"
			}
			helper := toLowerFirst(m.Name) + field + kind
			if prev, ok := helpers[helper]; ok {
				return fmt.Errorf("fields %s.%s and %s.%s both generate helper type %q; rename one of the fields",
					prev.model, prev.field, m.Name, f.Name, helper)
			}
			helpers[helper] = fieldRef{model: m.Name, field: f.Name}
		}
	}

	return nil
}

// generateClient produces the main client entry point.
func (g *Generator) generateClient(models []*ir.Model, metas []*modelMeta, baseImport string, plan generationPlan, includes map[string][]includeSpec) (*GeneratedFile, error) {
	var content []byte
	var err error
	if plan.configured || plan.split || clientTmpl == defaultClientTmplSrc {
		content = emitClient(metas, includes, baseImport, g.dialect, plan)
	} else {
		loads := make(map[string]string)
		for _, m := range metas {
			w := newCodeWriter(4096)
			emitIncludes(&w, m, includes[m.model.Name])
			loads[m.model.Name] = string(w.buf)
		}
		content, err = g.renderTemplate("client", clientTmpl, map[string]any{
			"RelationRuntime": relationRuntime(metas),
			"Loads":           loads,
			"Package":         g.pkg,
			"Models":          models,
			"Includes":        includes,
			"BaseImport":      baseImport,
			"Dialect":         g.dialect,
			"Predicates":      plan.predicates(),
			"TypedInt64In":    plan.typedInt64In(),
		})
		if err != nil {
			return nil, err
		}
	}
	return &GeneratedFile{
		Path:    filepath.Join("client", "client.go"),
		Content: content,
	}, nil
}

type includeSpec struct {
	Local, Remote  []*ir.Field
	RelationName   string
	GoField        string
	RemoteModel    string
	RemoteGoField  string
	RemoteOptional bool
	RemoteIndexed  bool
	IsList         bool
	KeyGoType      string
}

func includeKeyGoType(localF, remoteF *ir.Field) string {
	// loadIncludes skips nil keys and dereferences optional fields on both sides.
	lt := setGoTypeForField(localF)
	rt := setGoTypeForField(remoteF)
	if lt != "" && lt == rt {
		return lt
	}
	return "any"
}

func isComparableKeyField(f *ir.Field) bool {
	if f == nil || f.IsList || f.Type == ir.FieldKindRelation {
		return false
	}
	if f.Type == ir.FieldKindScalar && (f.ScalarType == "Bytes" || f.ScalarType == "Json") {
		return false
	}
	return true
}

// Only advertise a complete leading key. A partial or expression index may
// not be usable for the relation's equality predicate.
func indexedRelationField(m *ir.Model, f *ir.Field) bool {
	leading := func(names []string) bool { return len(names) > 0 && names[0] == f.Name }
	if f.IsID || f.IsUnique || m.PrimaryKey != nil && leading(m.PrimaryKey.Fields) {
		return true
	}
	for _, u := range m.UniqueConstraints {
		if leading(u.Fields) {
			return true
		}
	}
	for _, idx := range m.Indexes {
		if idx.Where != "" || idx.Unsupported != "" || !leading(idx.Fields) {
			continue
		}
		if len(idx.Columns) == 0 || idx.Columns[0].Expression == "" && idx.Columns[0].OpClass == "" && idx.Columns[0].Collation == "" {
			return true
		}
	}
	return false
}

func buildModelIncludes(schema *ir.Schema) map[string][]includeSpec {
	result := make(map[string][]includeSpec)
	if schema == nil {
		return result
	}
	models := make(map[string]*ir.Model)
	for _, m := range schema.Models {
		models[m.Name] = m
	}
	fields := func(m *ir.Model, names []string) []*ir.Field {
		var out []*ir.Field
		for _, n := range names {
			for _, f := range m.Fields {
				if f.Name == n && isComparableKeyField(f) {
					out = append(out, f)
					break
				}
			}
		}
		return out
	}
	for _, m := range schema.Models {
		for _, f := range m.Fields {
			target := models[f.ModelType]
			if f.Type != ir.FieldKindRelation || target == nil {
				continue
			}
			var local, remote []string
			var name string
			for _, rel := range m.Relations {
				if rel.Field != nil && rel.Field.Name == f.Name {
					local, remote, name = rel.Fields, rel.References, rel.Name
					break
				}
			}
			if len(local) == 0 {
				// Resolve only an unambiguous inverse. Named relations may share a target.
				for _, rel := range target.Relations {
					if rel.ToModel != m.Name || len(rel.Fields) == 0 || name != "" && rel.Name != name {
						continue
					}
					if len(local) > 0 {
						local = nil
						break
					}
					local, remote = rel.References, rel.Fields
				}
			}
			if len(local) == 0 || len(local) != len(remote) {
				continue
			}
			left, right := fields(m, local), fields(target, remote)
			if len(left) != len(local) || len(right) != len(remote) {
				continue
			}
			a, b := left[0], right[0]
			result[m.Name] = append(result[m.Name], includeSpec{
				RelationName: f.Name, GoField: toUpperFirst(f.Name), RemoteModel: target.Name,
				Local: left, Remote: right, IsList: f.IsList,
				RemoteGoField: toUpperFirst(b.Name), RemoteOptional: b.IsOptional,
				KeyGoType:     includeKeyGoType(a, b),
				RemoteIndexed: len(right) == 1 && indexedRelationField(target, b),
			})
		}
	}
	return result
}

var (
	baseFuncMap = template.FuncMap{
		"goType":            goTypeForField,
		"queryGoType":       queryGoTypeForField,
		"setGoType":         setGoTypeForField,
		"lower":             toLowerFirst,
		"upper":             toUpperFirst,
		"queryMember":       queryMember,
		"snakeCase":         toSnakeCase,
		"pluralize":         simplePluralize,
		"scalarCols":        scalarColumns,
		"hasEnumFields":     hasEnumFields,
		"quote":             func(s string) string { return fmt.Sprintf("%q", s) },
		"quoteTagValue":     func(s string) string { return strings.ReplaceAll(fmt.Sprintf("%q", s), "`", `\x60`) },
		"tableName":         func(m *ir.Model) string { return m.TableName() },
		"equalFold":         strings.EqualFold,
		"columnCSV":         columnCSV,
		"scanFields":        scanFieldsStr,
		"columnName":        columnName,
		"binaryColumns":     binaryColumns,
		"isNumeric":         isNumericField,
		"uniqueFields":      uniqueFields,
		"sqliteRowID":       sqliteRowID,
		"autoIntKey":        autoIntKey,
		"mysqlAutoColumn":   mysqlAutoColumn,
		"upsertKeys":        upsertKeyLiterals,
		"hasRelations":      hasRelationFields,
		"createInputValues": createInputValues,
		"scalarColNamesCSV": scalarColNamesCSV,
		"writableFields":    writableFields,
		"writableColNamesCSV": func(m *ir.Model) string {
			return quotedGoStrings(fieldColumns(writableFields(m)))
		},
		"generatedFields":   generatedFields,
		"listFields":        listFields,
		"cuidFields":        cuidFields,
		"isCUID":            isCUIDField,
		"updatedAtFields":   updatedAtFields,
		"isUpdatedAt":       isUpdatedAtField,
		"hasAutoFillFields": hasAutoFillFields,
		"singlePKField":     singlePKField,
		"isIntScalar":       isIntScalar,
		"hasDBDefault":      hasDBDefault,
		"createInputGoType": createInputGoType,
		"scanDests":         scanDestsStr,
		"pkColumnsLiteral":  pkColumnsLiteral,
		"enumDBValue":       enumDBValue,
	}

	defaultEnumsTmplSrc  = enumsTmpl
	defaultModelsTmplSrc = modelsTmpl
	defaultQueryTmplSrc  = queryTmpl
	defaultClientTmplSrc = clientTmpl

	tmplCacheOnce sync.Once
	tmplCache     map[string]*template.Template
	tmplCacheErr  error
)

func getBuiltinTemplate(tmplSrc string) (*template.Template, bool, error) {
	if tmplSrc != defaultEnumsTmplSrc && tmplSrc != defaultModelsTmplSrc && tmplSrc != defaultQueryTmplSrc && tmplSrc != defaultClientTmplSrc {
		return nil, false, nil
	}
	tmplCacheOnce.Do(func() {
		tmplCache = make(map[string]*template.Template, 4)
		for _, entry := range []struct {
			name string
			src  string
		}{
			{"enums", defaultEnumsTmplSrc},
			{"models", defaultModelsTmplSrc},
			{"query", defaultQueryTmplSrc},
			{"client", defaultClientTmplSrc},
		} {
			t, err := template.New(entry.name).Funcs(baseFuncMap).Parse(entry.src)
			if err != nil {
				tmplCacheErr = fmt.Errorf("parse template %s: %w", entry.name, err)
				return
			}
			tmplCache[entry.src] = t
		}
	})
	if tmplCacheErr != nil {
		return nil, true, tmplCacheErr
	}
	return tmplCache[tmplSrc], true, nil
}

func (g *Generator) renderTemplate(name, tmplSrc string, data any) ([]byte, error) {
	tmpl, cached, err := getBuiltinTemplate(tmplSrc)
	if err != nil {
		return nil, err
	}
	if !cached {
		funcMap := make(template.FuncMap, len(baseFuncMap)+2)
		for k, v := range baseFuncMap {
			funcMap[k] = v
		}
		funcMap["quotedTableName"] = func(m *ir.Model) string { return quotedGeneratedTable(g.schema.Datasource, m) }
		funcMap["quotedColumnCSV"] = func(m *ir.Model) string { return quotedColumnCSV(g.schema.Datasource, m) }
		tmpl, err = template.New(name).Funcs(funcMap).Parse(tmplSrc)
		if err != nil {
			return nil, fmt.Errorf("parse template %s: %w", name, err)
		}
	}

	var buf bytes.Buffer
	buf.Grow(len(tmplSrc))
	if err := tmpl.Execute(&buf, data); err != nil {
		return nil, fmt.Errorf("execute template %s: %w", name, err)
	}

	// Format with gofmt.
	formatted, err := format.Source(buf.Bytes())
	if err != nil {
		return nil, fmt.Errorf("format generated template %s: %w", name, err)
	}
	return formatted, nil
}

func quoteGeneratedIdentifier(ds *ir.Datasource, name string) string {
	dialect := "postgresql"
	if ds != nil && ds.Provider != "" {
		dialect = ds.Provider
	}
	if dialect == "mysql" {
		return "`" + strings.ReplaceAll(name, "`", "``") + "`"
	}
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

// quotedGeneratedTable returns the quoted table reference for a model. Only
// PostgreSQL honours @@schema; other dialects use the bare table name.
func quotedGeneratedTable(ds *ir.Datasource, m *ir.Model) string {
	table := quoteGeneratedIdentifier(ds, m.TableName())
	if m.Schema != "" && (ds == nil || ds.Provider == "" || ds.Provider == "postgresql") {
		return quoteGeneratedIdentifier(ds, m.Schema) + "." + table
	}
	return table
}

func quotedColumnCSV(ds *ir.Datasource, m *ir.Model) string {
	fields := m.ScalarFields()
	cols := make([]string, len(fields))
	for i, f := range fields {
		cols[i] = quoteGeneratedIdentifier(ds, columnName(f))
	}
	return strings.Join(cols, ", ")
}

// goTypeForField returns the Go type for an IR field.
func goTypeForField(f *ir.Field) string {
	var base string
	switch f.Type {
	case ir.FieldKindEnum:
		base = f.EnumType
	case ir.FieldKindRelation:
		base = "*" + f.ModelType
		if f.IsList {
			return "[]*" + f.ModelType
		}
		if f.IsOptional {
			return "*" + f.ModelType
		}
		return "*" + f.ModelType
	default:
		base = scalarGoType(f.ScalarType)
	}

	if f.IsList {
		return "[]" + base
	}
	if f.IsOptional {
		return "*" + base
	}
	return base
}

func queryGoTypeForField(f *ir.Field) string {
	if f.Type == ir.FieldKindEnum {
		base := "model." + f.EnumType
		if f.IsList {
			return "[]" + base
		}
		if f.IsOptional {
			return "*" + base
		}
		return base
	}
	return goTypeForField(f)
}

func setGoTypeForField(f *ir.Field) string {
	if f == nil {
		return "any"
	}
	if f.Type == ir.FieldKindEnum {
		return "model." + f.EnumType
	}
	clone := *f
	clone.IsOptional = false
	return goTypeForField(&clone)
}

func hasEnumFields(m *ir.Model) bool {
	for _, f := range m.Fields {
		if f.Type == ir.FieldKindEnum {
			return true
		}
	}
	return false
}

var (
	cwdCacheMu   sync.RWMutex
	cwdCacheInfo os.FileInfo
	cwdCacheDir  string
)

func fastAbs(path string) (string, error) {
	if filepath.IsAbs(path) {
		return filepath.Clean(path), nil
	}
	dot, err := os.Stat(".")
	if err != nil {
		return filepath.Abs(path)
	}
	cwdCacheMu.RLock()
	cachedInfo, cachedDir := cwdCacheInfo, cwdCacheDir
	cwdCacheMu.RUnlock()

	// Verify both that "." matches the cached inode AND that cachedDir still
	// exists and points to that same live inode. On Linux filesystems (ext4/
	// tmpfs), a newly created temp directory can reuse a recently deleted
	// directory's inode; checking os.Stat(cachedDir) prevents returning a
	// stale deleted path.
	if cachedInfo != nil && os.SameFile(dot, cachedInfo) {
		if dirInfo, statErr := os.Stat(cachedDir); statErr == nil && os.SameFile(dot, dirInfo) {
			return filepath.Join(cachedDir, path), nil
		}
	}

	wd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	cwdCacheMu.Lock()
	cwdCacheInfo = dot
	cwdCacheDir = wd
	cwdCacheMu.Unlock()
	return filepath.Join(wd, path), nil
}

func (g *Generator) baseImportPath() string {
	if g.modulePath != "" {
		return strings.TrimSuffix(g.modulePath, "/")
	}

	output, err := fastAbs(g.output)
	if err != nil {
		return ""
	}
	modulePath, moduleDir := findModule(output)
	if modulePath == "" {
		return ""
	}

	rel, err := filepath.Rel(moduleDir, output)
	if err != nil {
		return ""
	}
	if rel == "." {
		return modulePath
	}
	return modulePath + "/" + filepath.ToSlash(rel)
}

func findModule(dir string) (modulePath, moduleDir string) {
	for {
		data, err := os.ReadFile(filepath.Join(dir, "go.mod"))
		if err == nil {
			if mod := parseModulePath(data); mod != "" {
				return mod, dir
			}
		}

		parent := filepath.Dir(dir)
		if parent == dir {
			return "", ""
		}
		dir = parent
	}
}

func parseModulePath(data []byte) string {
	for len(data) > 0 {
		var line []byte
		if idx := bytes.IndexByte(data, '\n'); idx >= 0 {
			line = data[:idx]
			data = data[idx+1:]
		} else {
			line = data
			data = nil
		}
		line = bytes.TrimSpace(line)
		if bytes.HasPrefix(line, []byte("module ")) || bytes.HasPrefix(line, []byte("module\t")) {
			rest := bytes.TrimSpace(line[len("module"):])
			if len(rest) == 0 {
				continue
			}
			end := 0
			for end < len(rest) && rest[end] != ' ' && rest[end] != '\t' && rest[end] != '\r' {
				end++
			}
			if end > 0 {
				return string(rest[:end])
			}
		}
	}
	return ""
}

// scalarGoType maps schema scalar types to Go types.
func scalarGoType(t string) string {
	switch t {
	case "String":
		return "string"
	case "Int":
		return "int"
	case "SmallInt":
		return "int16"
	case "BigInt":
		return "int64"
	case "Float":
		return "float64"
	case "Decimal":
		return "string" // simplified; production would use decimal.Decimal
	case "Boolean":
		return "bool"
	case "DateTime":
		return "time.Time"
	case "Bytes":
		return "[]byte"
	case "Json":
		return "json.RawMessage"
	case "UUID":
		return "string"
	default:
		return t
	}
}

func toLowerFirst(s string) string {
	if s == "" {
		return s
	}
	b := s[0]
	if b < utf8.RuneSelf {
		if b >= 'A' && b <= 'Z' {
			var buf [64]byte
			if len(s) <= len(buf) {
				buf[0] = b + ('a' - 'A')
				copy(buf[1:], s[1:])
				return string(buf[:len(s)])
			}
			out := make([]byte, len(s))
			out[0] = b + ('a' - 'A')
			copy(out[1:], s[1:])
			return string(out)
		}
		return s
	}
	r := []rune(s)
	r[0] = unicode.ToLower(r[0])
	return string(r)
}

// Only disambiguate the query namespace. Model fields, SQL names and
// existing non-conflicting query members keep their original spelling.
func queryMember(m *ir.Model, name string) string {
	member := toUpperFirst(name)
	switch member {
	case "Where", "OrderBy", "Include", "Take", "Skip", "AND", "OR", "NOT", "Cursor", "CursorAfter", "AllowAll":
		for {
			member += "Field"
			if !slices.ContainsFunc(m.Fields, func(f *ir.Field) bool { return toUpperFirst(f.Name) == member }) {
				return member
			}
		}
	}
	return member
}

func toUpperFirst(s string) string {
	if s == "" {
		return s
	}
	b := s[0]
	if b < utf8.RuneSelf {
		if b >= 'a' && b <= 'z' {
			var buf [64]byte
			if len(s) <= len(buf) {
				buf[0] = b - ('a' - 'A')
				copy(buf[1:], s[1:])
				return string(buf[:len(s)])
			}
			out := make([]byte, len(s))
			out[0] = b - ('a' - 'A')
			copy(out[1:], s[1:])
			return string(out)
		}
		return s
	}
	r := []rune(s)
	r[0] = unicode.ToUpper(r[0])
	return string(r)
}

func toSnakeCase(s string) string {
	allLowerASCII := true
	isASCII := true
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= utf8.RuneSelf {
			isASCII = false
			allLowerASCII = false
			break
		}
		if c >= 'A' && c <= 'Z' {
			allLowerASCII = false
		}
	}
	if allLowerASCII {
		return s
	}
	if isASCII {
		var stack [64]byte
		out := stack[:0]
		if len(s)*2 > len(stack) {
			out = make([]byte, 0, len(s)+4)
		}
		for i := 0; i < len(s); i++ {
			c := s[i]
			if c >= 'A' && c <= 'Z' {
				if i > 0 {
					out = append(out, '_')
				}
				out = append(out, c+('a'-'A'))
			} else {
				out = append(out, c)
			}
		}
		return string(out)
	}
	var result []rune
	for i, r := range s {
		if unicode.IsUpper(r) && i > 0 {
			result = append(result, '_')
		}
		result = append(result, unicode.ToLower(r))
	}
	return string(result)
}

func simplePluralize(s string) string {
	if strings.HasSuffix(s, "s") || strings.HasSuffix(s, "x") || strings.HasSuffix(s, "z") ||
		strings.HasSuffix(s, "ch") || strings.HasSuffix(s, "sh") {
		return s + "es"
	}
	if strings.HasSuffix(s, "y") && len(s) > 1 {
		prev := s[len(s)-2]
		if prev != 'a' && prev != 'e' && prev != 'i' && prev != 'o' && prev != 'u' {
			return s[:len(s)-1] + "ies"
		}
	}
	return s + "s"
}

func scalarColumns(model *ir.Model) []*ir.Field {
	return model.ScalarFields()
}

// needsTimeImport checks if any field uses time.Time.
func needsTimeImport(fields []*ir.Field) bool {
	for _, f := range fields {
		if f.Type == ir.FieldKindScalar && f.ScalarType == "DateTime" {
			return true
		}
	}
	return false
}

// needsJSONImport checks if any field uses json.RawMessage.
func needsJSONImport(fields []*ir.Field) bool {
	for _, f := range fields {
		if f.Type == ir.FieldKindScalar && f.ScalarType == "Json" {
			return true
		}
	}
	return false
}

// columnName returns the database column name for a field.
func columnName(f *ir.Field) string {
	if f.DBName != "" {
		return f.DBName
	}
	return toSnakeCase(f.Name)
}

// columnCSV returns comma-separated snake_case column names for scalar fields.
func columnCSV(m *ir.Model) string {
	fields := m.ScalarFields()
	cols := make([]string, len(fields))
	for i, f := range fields {
		cols[i] = columnName(f)
	}
	return strings.Join(cols, ", ")
}

// scanFieldsStr returns "&item.Field1, &item.Field2, ..." for Scan calls.
func scanFieldsStr(m *ir.Model) string {
	fields := m.ScalarFields()
	refs := make([]string, len(fields))
	for i, f := range fields {
		refs[i] = "&item." + toUpperFirst(f.Name)
	}
	return strings.Join(refs, ", ")
}

// isNumericField returns true if the field is a numeric scalar type.
func isNumericField(f *ir.Field) bool {
	if f.Type != ir.FieldKindScalar {
		return false
	}
	switch f.ScalarType {
	case "Int", "SmallInt", "BigInt", "Float", "Decimal":
		return true
	}
	return false
}

// collectSingleColumnKeys excludes expression and partial indexes. Their fields
// cannot identify a row across the entire table.
func collectSingleColumnKeys(m *ir.Model, keys map[string]bool) {
	if m.PrimaryKey != nil && len(m.PrimaryKey.Fields) == 1 {
		keys[m.PrimaryKey.Fields[0]] = true
	}
	for _, uc := range m.UniqueConstraints {
		if len(uc.Fields) == 1 {
			keys[uc.Fields[0]] = true
		}
	}
	for _, idx := range m.Indexes {
		if len(idx.Fields) == 1 && globalUniqueIndex(idx) {
			keys[idx.Fields[0]] = true
		}
	}
}

func globalUniqueIndex(idx *ir.Index) bool {
	return idx.IsUnique && idx.Where == "" && !slices.ContainsFunc(idx.Columns, func(col ir.IndexColumn) bool {
		return col.Expression != ""
	})
}

func autoIntKey(f *ir.Field) bool {
	return isIntScalar(f) && (f.Identity != "" || f.Default != nil && f.Default.IsFunction && f.Default.FuncName == "autoincrement")
}

func mysqlAutoColumn(m *ir.Model) string {
	for _, f := range m.ScalarFields() {
		if autoIntKey(f) {
			return fmt.Sprintf("%q", columnName(f))
		}
	}
	return ""
}

// SQLite's three hidden rowid aliases can each be shadowed by a mapped
// column, including a generated column. Only use an alias that is free.
func sqliteRowID(m *ir.Model) string {
	fields := m.ScalarFields()
	for _, alias := range []string{"rowid", "_rowid_", "oid"} {
		if !slices.ContainsFunc(fields, func(f *ir.Field) bool {
			return strings.EqualFold(columnName(f), alias)
		}) {
			return alias
		}
	}
	if pk := singlePKField(m); autoIntKey(pk) {
		return quotePGIdent(columnName(pk))
	}
	return ""
}

// uniqueFields returns fields that are ID or unique.
func uniqueFields(m *ir.Model) []*ir.Field {
	keys := make(map[string]bool)
	collectSingleColumnKeys(m, keys)
	var result []*ir.Field
	for _, f := range m.ScalarFields() {
		if f.IsID || f.IsUnique || keys[f.Name] {
			result = append(result, f)
		}
	}
	return result
}

// hasRelationFields checks if a model has any relation fields.
func hasRelationFields(m *ir.Model) bool {
	for _, f := range m.Fields {
		if f.Type == ir.FieldKindRelation {
			return true
		}
	}
	return false
}

// createInputValues generates "d.Field1, d.Field2, ..." for CreateInput extraction.
func createInputValues(m *ir.Model) string {
	fields := writableFields(m)
	refs := make([]string, len(fields))
	for i, f := range fields {
		refs[i] = "d." + toUpperFirst(f.Name)
	}
	return strings.Join(refs, ", ")
}

// scalarColNamesCSV returns quoted column names as Go source: "col1", "col2", ...
func scalarColNamesCSV(m *ir.Model) string {
	fields := m.ScalarFields()
	quoted := make([]string, len(fields))
	for i, f := range fields {
		quoted[i] = fmt.Sprintf("%q", columnName(f))
	}
	return strings.Join(quoted, ", ")
}

// writableFields returns the scalar fields the generated client may write:
// computed columns and GENERATED ALWAYS identities are read-only.
func writableFields(m *ir.Model) []*ir.Field {
	var out []*ir.Field
	for _, f := range m.ScalarFields() {
		if !f.ReadOnly() {
			out = append(out, f)
		}
	}
	return out
}

// generatedFields returns the read-only, database-generated scalar fields.
func generatedFields(m *ir.Model) []*ir.Field {
	var out []*ir.Field
	for _, f := range m.ScalarFields() {
		if f.ReadOnly() {
			out = append(out, f)
		}
	}
	return out
}

// listFields returns the scalar and enum list fields of a model.
func listFields(m *ir.Model) []*ir.Field {
	var out []*ir.Field
	for _, f := range m.ScalarFields() {
		if f.IsList {
			out = append(out, f)
		}
	}
	return out
}

// cuidFields returns the writable fields whose id is generated client-side by
// @default(cuid()).
func cuidFields(m *ir.Model) []*ir.Field {
	var out []*ir.Field
	for _, f := range writableFields(m) {
		if isCUIDField(f) {
			out = append(out, f)
		}
	}
	return out
}

// isCUIDField reports whether the field uses @default(cuid()). The database
// has no default for such columns; the generated client fills the value.
func isCUIDField(f *ir.Field) bool {
	return f != nil && f.Default != nil && f.Default.IsFunction && f.Default.FuncName == "cuid"
}

// isUpdatedAtField reports whether the field is annotated with @updatedAt.
func isUpdatedAtField(f *ir.Field) bool {
	return f != nil && f.IsUpdatedAt && !f.ReadOnly()
}

// updatedAtFields returns writable @updatedAt fields of a model.
func updatedAtFields(m *ir.Model) []*ir.Field {
	var out []*ir.Field
	for _, f := range writableFields(m) {
		if isUpdatedAtField(f) {
			out = append(out, f)
		}
	}
	return out
}

// hasAutoFillFields reports whether a model has client-managed cuid() or @updatedAt fields.
func hasAutoFillFields(m *ir.Model) bool {
	return len(cuidFields(m)) > 0 || len(updatedAtFields(m)) > 0
}

// singlePKField returns the model's primary key field when it has a single-column PK.
func singlePKField(m *ir.Model) *ir.Field {
	if m.PrimaryKey == nil || len(m.PrimaryKey.Fields) != 1 {
		return nil
	}
	name := m.PrimaryKey.Fields[0]
	for _, f := range m.ScalarFields() {
		if f.Name == name {
			return f
		}
	}
	return nil
}

// isIntScalar reports whether f is an integer scalar suitable for LastInsertId.
func isIntScalar(f *ir.Field) bool {
	return f != nil && f.Type == ir.FieldKindScalar && (f.ScalarType == "Int" || f.ScalarType == "SmallInt" || f.ScalarType == "BigInt")
}

// hasDBDefault reports whether the database fills the column when it is
// omitted: any @default except cuid() (which is generated client-side).
func hasDBDefault(f *ir.Field) bool {
	return f != nil && (f.Default != nil || f.Identity == "ByDefault") && !isCUIDField(f) && !f.ReadOnly()
}

// createInputGoType returns the CreateInput field type. Fields with a database
// default or @updatedAt use a pointer so nil means "use the default / current time".
func createInputGoType(f *ir.Field) string {
	t := queryGoTypeForField(f)
	if (hasDBDefault(f) || isUpdatedAtField(f)) && !strings.HasPrefix(t, "*") {
		return "*" + t
	}
	return t
}

// scanDestsStr returns the Scan destinations for a model row in the client
// package; list fields scan through the dialect-aware listScanner and DateTime
// fields through timeScanner, which also accepts drivers that return text.
func scanDestsStr(m *ir.Model) string {
	fields := m.ScalarFields()
	refs := make([]string, len(fields))
	for i, f := range fields {
		ref := "&item." + toUpperFirst(f.Name)
		switch {
		case f.IsList:
			ref = "listScanner{dialect: c.dialect, dest: " + ref + "}"
		case f.Type == ir.FieldKindScalar && f.ScalarType == "DateTime":
			ref = "timeScanner{dest: " + ref + "}"
		}
		refs[i] = ref
	}
	return strings.Join(refs, ", ")
}

// pkColumnsLiteral returns the primary key column names as a Go []string
// literal, or "nil" when the model has no primary key.
func pkColumnsLiteral(m *ir.Model) string {
	if m.PrimaryKey == nil || len(m.PrimaryKey.Fields) == 0 {
		return "nil"
	}
	byName := make(map[string]*ir.Field, len(m.Fields))
	for _, f := range m.ScalarFields() {
		byName[f.Name] = f
	}
	cols := make([]string, 0, len(m.PrimaryKey.Fields))
	for _, name := range m.PrimaryKey.Fields {
		if f, ok := byName[name]; ok {
			cols = append(cols, columnName(f))
		} else {
			cols = append(cols, name)
		}
	}
	return "[]string{" + quotedGoStrings(cols) + "}"
}

// enumDBValue returns the value stored in the database for an enum member:
// its @map name when present, otherwise the member name.
func enumDBValue(v *ir.EnumValue) string {
	if v.DBName != "" {
		return v.DBName
	}
	return v.Name
}

func fieldColumns(fields []*ir.Field) []string {
	cols := make([]string, len(fields))
	for i, f := range fields {
		cols[i] = columnName(f)
	}
	return cols
}

func quotedGoStrings(values []string) string {
	quoted := make([]string, len(values))
	for i, v := range values {
		quoted[i] = fmt.Sprintf("%q", v)
	}
	return strings.Join(quoted, ", ")
}

// Aggregate scans use *any, so only the schema can distinguish a binary
// field from text or a decimal returned as []byte by the driver.
func binaryColumns(m *ir.Model) string {
	var names []string
	for _, f := range m.Fields {
		if f.ScalarType == "Bytes" && !f.IsList {
			names = append(names, columnName(f))
		}
	}
	if len(names) == 0 {
		return "nil"
	}
	return "[]string{" + quotedGoStrings(names) + "}"
}

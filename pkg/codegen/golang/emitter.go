package golang

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/arsfy/gcorm/pkg/schema/ir"
)

func isValidGoIdent(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		if i == 0 {
			if r != '_' && !unicode.IsLetter(r) {
				return false
			}
		} else if r != '_' && !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

const padSpaces = "                                                                                                                                "

type codeWriter struct {
	buf []byte
}

func newCodeWriter(capHint int) codeWriter {
	return codeWriter{buf: make([]byte, 0, capHint)}
}

func (w *codeWriter) str(s string) {
	w.buf = append(w.buf, s...)
}

func (w *codeWriter) byte(c byte) {
	w.buf = append(w.buf, c)
}

func (w *codeWriter) line(s string) {
	w.buf = append(w.buf, s...)
	w.buf = append(w.buf, '\n')
}

// shortBody keeps small generated forwarding methods on one gofmt-stable line.
func (w *codeWriter) shortBody(body string) {
	w.shortBlock(body, "", "")
}

// shortBlock also handles nested callbacks followed by more arguments.
func (w *codeWriter) shortBlock(body, indent, suffix string) {
	start := len(w.buf)
	for start > 0 && w.buf[start-1] != '\n' {
		start--
	}
	if len(w.buf)-start+len(body)+len(suffix)+5 <= 98 {
		w.str(" { ")
		w.str(body)
		w.str(" }")
	} else {
		w.line(" {")
		w.str(indent)
		w.str("\t")
		w.line(body)
		w.str(indent)
		w.byte('}')
	}
	w.line(suffix)
}

func (w *codeWriter) quoted(s string) {
	w.buf = strconv.AppendQuote(w.buf, s)
}

func (w *codeWriter) int(n int) {
	w.buf = strconv.AppendInt(w.buf, int64(n), 10)
}

// padded matches gofmt's rune-based column widths and leaves one space.
func (w *codeWriter) padded(s string, width int) {
	w.str(s)
	n := width - utf8.RuneCountInString(s) + 1
	for n > len(padSpaces) {
		w.buf = append(w.buf, padSpaces...)
		n -= len(padSpaces)
	}
	if n > 0 {
		w.buf = append(w.buf, padSpaces[:n]...)
	}
}

type fieldMeta struct {
	field        *ir.Field
	goName       string // Upper(field.Name)
	lowerName    string // Lower(field.Name)
	colName      string // DBName or snake_case(field.Name)
	colQuoted    string // Go string literal of colName, e.g. "created_at"
	pgColQuoted  string // Go string literal of PG/SQLite quoted column, e.g. "\"created_at\""
	myColQuoted  string // Go string literal of MySQL quoted column, e.g. "`created_at`"
	tagCol       string // quoteTagValue(colName)
	modelGoType  string // goTypeForField(f)
	queryGoType  string // queryGoTypeForField(f)
	setGoType    string // setGoTypeForField(f) (used when optional)
	createGoType string // createInputGoType(f)
	isRelation   bool
	isComparable bool // Int/SmallInt/BigInt/Float/Decimal/DateTime
	isString     bool
	isDateTime   bool
	isJSON       bool
	isEnum       bool
	isCUID       bool
	isUpdatedAt  bool
	keyTimestamp bool
	hasDBDefault bool
	isWritable   bool
	isGenerated  bool
	isList       bool
}

type modelMeta struct {
	model                  *ir.Model
	lowerName              string
	tableName              string
	tableQuoted            string
	pgTableQuoted          string // Go string literal of `"table"` or `"schema"."table"`
	sqliteTableQuoted      string // Go string literal of `"table"` (bare)
	myTableQuoted          string // Go string literal of `` `table` ``
	fields                 []fieldMeta
	scalarFields           []*fieldMeta
	relationFields         []*fieldMeta
	writableFields         []*fieldMeta
	generatedFields        []*fieldMeta
	listFields             []*fieldMeta
	cuidFields             []*fieldMeta
	updatedAtFields        []*fieldMeta
	uniqueFields           []*fieldMeta
	singlePK               *fieldMeta
	pgSingleRowPrefix      string
	sqliteSingleRowPrefix  string
	pgColumnsCSVQuoted     string // Go string literal of `"col1", "col2"`
	myColumnsCSVQuoted     string // Go string literal of `` `col1`, `col2` ``
	pgSelectFromQuoted     string // Go constant expression for `SELECT "c1", ... FROM "t"` (or `"s"."t"`)
	sqliteSelectFromQuoted string // Go constant expression for `SELECT "c1", ... FROM "t"`
	mySelectFromQuoted     string // Go constant expression for "SELECT `c1`, ... FROM `t`"
	pgPKWhereQuoted        string // Go string literal for ` WHERE "pk" = $1 LIMIT 1`
	sqlitePKWhereQuoted    string // Go string literal for ` WHERE "pk" = ? LIMIT 1`
	myPKWhereQuoted        string // Go string literal for " WHERE `pk` = ? LIMIT 1"
	pgSelectLen            int
	pgInsertPrefixQuoted   string // Go string literal of `INSERT INTO "t" ("w1", ...) VALUES `
	sqliteInsertQuoted     string
	myInsertPrefixQuoted   string // Go string literal of "INSERT INTO `t` (`w1`, ...) VALUES "
	firstMyWritableQuoted  string // Go string literal of first writable MySQL quoted column
	scalarColNamesCSV      string
	writableColNamesCSV    string
	scanDests              string
	scanDestsClient        string
	needsTime              bool
	needsJSON              bool
	hasEnum                bool
	hasAutoFill            bool
}

// A shared timestamp can turn otherwise distinct inserts into conflicts,
// including on compound keys and partial unique indexes.
func participatesInKey(m *ir.Model, f *ir.Field) bool {
	if f.IsID || f.IsUnique || m.PrimaryKey != nil && slices.Contains(m.PrimaryKey.Fields, f.Name) {
		return true
	}
	for _, key := range m.UniqueConstraints {
		if slices.Contains(key.Fields, f.Name) {
			return true
		}
	}
	for _, idx := range m.Indexes {
		if idx.IsUnique && slices.Contains(idx.Fields, f.Name) {
			return true
		}
	}
	return false
}

func buildModelMeta(m *ir.Model) *modelMeta {
	mm := &modelMeta{
		model:     m,
		lowerName: toLowerFirst(m.Name),
		tableName: m.TableName(),
		fields:    make([]fieldMeta, len(m.Fields)),
	}
	mm.tableQuoted = strconv.Quote(mm.tableName)
	barePGTable := quotePGIdent(mm.tableName)
	pgTable := barePGTable
	if m.Schema != "" {
		pgTable = quotePGIdent(m.Schema) + "." + barePGTable
	}
	myTable := quoteMySQLIdent(mm.tableName)
	mm.pgTableQuoted = strconv.Quote(pgTable)
	mm.sqliteTableQuoted = strconv.Quote(barePGTable)
	mm.myTableQuoted = strconv.Quote(myTable)

	keys := make(map[string]bool)
	collectSingleColumnKeys(m, keys)
	var singlePKName string
	if m.PrimaryKey != nil && len(m.PrimaryKey.Fields) == 1 {
		singlePKName = m.PrimaryKey.Fields[0]
	}

	var fieldByName map[string]*fieldMeta
	if m.PrimaryKey != nil && len(m.PrimaryKey.Fields) > 0 {
		fieldByName = make(map[string]*fieldMeta, len(m.Fields))
	}

	for i, f := range m.Fields {
		fm := &mm.fields[i]
		fm.field = f
		fm.goName = toUpperFirst(f.Name)
		fm.lowerName = toLowerFirst(f.Name)
		fm.isRelation = f.Type == ir.FieldKindRelation
		fm.isEnum = f.Type == ir.FieldKindEnum
		fm.modelGoType = goTypeForField(f)
		fm.isList = f.IsList
		if fm.isEnum {
			mm.hasEnum = true
		}
		if fm.isRelation {
			mm.relationFields = append(mm.relationFields, fm)
			continue
		}

		fm.colName = columnName(f)
		fm.colQuoted = strconv.Quote(fm.colName)
		fm.pgColQuoted = strconv.Quote(quotePGIdent(fm.colName))
		fm.myColQuoted = strconv.Quote(quoteMySQLIdent(fm.colName))
		fm.tagCol = quoteTagValueStr(fm.colName)
		fm.queryGoType = queryGoTypeForField(f)
		if f.IsOptional {
			fm.setGoType = setGoTypeForField(f)
		} else {
			fm.setGoType = fm.queryGoType
		}
		if f.Type == ir.FieldKindScalar {
			switch f.ScalarType {
			case "DateTime":
				fm.isDateTime = true
				fm.isComparable = true
				mm.needsTime = true
			case "Json":
				fm.isJSON = true
				mm.needsJSON = true
			case "String":
				fm.isString = true
			case "Int", "SmallInt", "BigInt", "Float", "Decimal":
				fm.isComparable = true
			}
		}
		fm.isGenerated = f.ReadOnly()
		fm.isWritable = !fm.isGenerated
		fm.isCUID = isCUIDField(f)
		fm.isUpdatedAt = isUpdatedAtField(f)
		fm.keyTimestamp = fm.isUpdatedAt && participatesInKey(m, f)
		fm.hasDBDefault = hasDBDefault(f)
		fm.createGoType = createInputGoType(f)

		mm.scalarFields = append(mm.scalarFields, fm)
		if fieldByName != nil {
			fieldByName[f.Name] = fm
		}
		if singlePKName != "" && f.Name == singlePKName {
			mm.singlePK = fm
		}
		if fm.isWritable {
			mm.writableFields = append(mm.writableFields, fm)
			if fm.isCUID {
				mm.cuidFields = append(mm.cuidFields, fm)
			}
			if fm.isUpdatedAt {
				mm.updatedAtFields = append(mm.updatedAtFields, fm)
			}
		} else {
			mm.generatedFields = append(mm.generatedFields, fm)
		}
		if fm.isList {
			mm.listFields = append(mm.listFields, fm)
		}
		if f.IsID || f.IsUnique || keys[f.Name] {
			mm.uniqueFields = append(mm.uniqueFields, fm)
		}
	}

	mm.hasAutoFill = len(mm.cuidFields) > 0 || len(mm.updatedAtFields) > 0

	// Pre-compute quoted column CSV strings and scan destination strings.
	var pgCols, myCols, scalarQuoted, scanDests, scanDestsClient strings.Builder
	for i, fm := range mm.scalarFields {
		if i > 0 {
			pgCols.WriteString(", ")
			myCols.WriteString(", ")
			scalarQuoted.WriteString(", ")
			scanDests.WriteString(", ")
			scanDestsClient.WriteString(", ")
		}
		pgCols.WriteString(quotePGIdent(fm.colName))
		myCols.WriteString(quoteMySQLIdent(fm.colName))
		scalarQuoted.WriteString(fm.colQuoted)

		ref := "&item." + fm.goName
		switch {
		case fm.isList:
			scanDests.WriteString("&listScanner{dialect: c.dialect, dest: ")
			scanDests.WriteString(ref)
			scanDests.WriteByte('}')
			scanDestsClient.WriteString("&listScanner{dialect: a.client.dialect, dest: ")
			scanDestsClient.WriteString(ref)
			scanDestsClient.WriteByte('}')
		case fm.isDateTime:
			if fm.field.IsOptional {
				scanDests.WriteString("optTimeScanner{")
				scanDests.WriteString(ref)
				scanDests.WriteByte('}')
				scanDestsClient.WriteString("optTimeScanner{")
				scanDestsClient.WriteString(ref)
				scanDestsClient.WriteByte('}')
			} else {
				scanDests.WriteString("timeScanner{")
				scanDests.WriteString(ref)
				scanDests.WriteByte('}')
				scanDestsClient.WriteString("timeScanner{")
				scanDestsClient.WriteString(ref)
				scanDestsClient.WriteByte('}')
			}
		case fm.isString && fm.field.IsOptional:
			scanDests.WriteString("optStringScanner{")
			scanDests.WriteString(ref)
			scanDests.WriteByte('}')
			scanDestsClient.WriteString("optStringScanner{")
			scanDestsClient.WriteString(ref)
			scanDestsClient.WriteByte('}')
		default:
			scanDests.WriteString(ref)
			scanDestsClient.WriteString(ref)
		}
	}
	mm.pgColumnsCSVQuoted = strconv.Quote(pgCols.String())
	mm.myColumnsCSVQuoted = strconv.Quote(myCols.String())
	// Factor projections into constants. Go folds the concatenations at
	// compile time, preserving a single literal on the read path.
	mm.pgSelectFromQuoted = "\"SELECT \" + pg" + m.Name + "Columns + " + strconv.Quote(" FROM "+pgTable)
	mm.sqliteSelectFromQuoted = "\"SELECT \" + pg" + m.Name + "Columns + " + strconv.Quote(" FROM "+barePGTable)
	mm.mySelectFromQuoted = "\"SELECT \" + my" + m.Name + "Columns + " + strconv.Quote(" FROM "+myTable)
	mm.pgSelectLen = len("SELECT ") + pgCols.Len() + len(" FROM ") + len(pgTable)
	if mm.singlePK != nil && !mm.singlePK.isList {
		pgPKCol := quotePGIdent(mm.singlePK.colName)
		myPKCol := quoteMySQLIdent(mm.singlePK.colName)
		mm.pgPKWhereQuoted = strconv.Quote(" WHERE " + pgPKCol + " = $1 LIMIT 1")
		mm.sqlitePKWhereQuoted = strconv.Quote(" WHERE " + pgPKCol + " = ? LIMIT 1")
		mm.myPKWhereQuoted = strconv.Quote(" WHERE " + myPKCol + " = ? LIMIT 1")
	}
	mm.scalarColNamesCSV = scalarQuoted.String()
	mm.scanDests = scanDests.String()
	mm.scanDestsClient = scanDestsClient.String()

	var writableQuoted, pgWritableCols, myWritableCols strings.Builder
	for i, fm := range mm.writableFields {
		if i > 0 {
			writableQuoted.WriteString(", ")
			pgWritableCols.WriteString(", ")
			myWritableCols.WriteString(", ")
		}
		writableQuoted.WriteString(fm.colQuoted)
		pgWritableCols.WriteString(quotePGIdent(fm.colName))
		myWritableCols.WriteString(quoteMySQLIdent(fm.colName))
	}
	mm.writableColNamesCSV = writableQuoted.String()
	if len(mm.writableFields) > 0 {
		mm.pgInsertPrefixQuoted = strconv.Quote("INSERT INTO " + pgTable + " (" + pgWritableCols.String() + ") VALUES ")
		if m.Schema != "" {
			mm.sqliteInsertQuoted = strconv.Quote("INSERT INTO " + barePGTable + " (" + pgWritableCols.String() + ") VALUES ")
		}
		mm.myInsertPrefixQuoted = strconv.Quote("INSERT INTO " + myTable + " (" + myWritableCols.String() + ") VALUES ")
		mm.firstMyWritableQuoted = mm.writableFields[0].myColQuoted
	} else {
		mm.firstMyWritableQuoted = `""`
	}

	// Resolve the target row by its stable key even when a concurrent update
	// changes its physical location. Tables without keys need dialect-specific IDs.
	pgKey, sqliteKey := "tableoid, ctid", "rowid"
	if m.PrimaryKey != nil && len(m.PrimaryKey.Fields) > 0 {
		cols := make([]string, len(m.PrimaryKey.Fields))
		for i, name := range m.PrimaryKey.Fields {
			if fm := fieldByName[name]; fm != nil {
				name = fm.colName
			}
			cols[i] = quotePGIdent(name)
		}
		pgKey = strings.Join(cols, ", ")
		// A table column can compare more loosely than the index enforcing
		// its primary key. Match the selected value exactly on SQLite.
		for i, name := range m.PrimaryKey.Fields {
			if fm := fieldByName[name]; fm != nil && !isIntScalar(fm.field) {
				cols[i] += " COLLATE BINARY"
			}
		}
		sqliteKey = strings.Join(cols, ", ")
	}
	mm.pgSingleRowPrefix = strconv.Quote(" WHERE (" + pgKey + ") = (SELECT " + pgKey + " FROM " + pgTable + " WHERE ")
	mm.sqliteSingleRowPrefix = strconv.Quote(" WHERE (" + sqliteKey + ") = (SELECT " + sqliteKey + " FROM " + barePGTable + " WHERE ")

	return mm
}

func quotePGIdent(name string) string {
	if strings.IndexByte(name, '"') < 0 {
		return `"` + name + `"`
	}
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

func quoteMySQLIdent(name string) string {
	if strings.IndexByte(name, '`') < 0 {
		return "`" + name + "`"
	}
	return "`" + strings.ReplaceAll(name, "`", "``") + "`"
}

func quoteTagValueStr(s string) string {
	q := strconv.Quote(s)
	if strings.IndexByte(q, '`') < 0 {
		return q
	}
	return strings.ReplaceAll(q, "`", `\x60`)
}

// emitEnums directly emits gofmt-formatted model/enums.go.
func emitEnums(enums []*ir.Enum) ([]byte, error) {
	w := newCodeWriter(len(enums) * 320)
	w.line("// Code generated by GCORM. DO NOT EDIT.")
	w.line("package model")

	for _, enum := range enums {
		if !isValidGoIdent(enum.Name) {
			return nil, fmt.Errorf("invalid Go enum identifier %q", enum.Name)
		}
		for _, v := range enum.Values {
			if !isValidGoIdent(enum.Name + v.Name) {
				return nil, fmt.Errorf("invalid Go enum value identifier %q", enum.Name+v.Name)
			}
		}
		w.str("\n// ")
		w.str(enum.Name)
		w.str(" represents the ")
		w.str(enum.Name)
		w.line(" enum type.")
		w.str("type ")
		w.str(enum.Name)
		w.line(" string")

		w.str("\n// ")
		w.str(enum.Name)
		w.line(" constants hold the database value (@map name when present).")
		if len(enum.Values) == 0 {
			w.line("const ()")
		} else {
			w.line("const (")
			maxName := 0
			for _, v := range enum.Values {
				maxName = max(maxName, utf8.RuneCountInString(v.Name))
			}
			for _, v := range enum.Values {
				w.byte('\t')
				w.str(enum.Name)
				w.padded(v.Name, maxName)
				w.str(enum.Name)
				w.str(" = ")
				w.quoted(enumDBValue(v))
				w.byte('\n')
			}
			w.line(")")
		}

		w.str("\n// Valid")
		w.str(enum.Name)
		w.str("Values returns all valid values for the ")
		w.str(enum.Name)
		w.line(" enum.")
		w.str("func Valid")
		w.str(enum.Name)
		w.str("Values() []")
		w.str(enum.Name)
		w.line(" {")
		if len(enum.Values) == 0 {
			w.str("\treturn []")
			w.str(enum.Name)
			w.line("{}")
		} else {
			w.str("\treturn []")
			w.str(enum.Name)
			w.line("{")
			for _, v := range enum.Values {
				w.str("\t\t")
				w.str(enum.Name)
				w.str(v.Name)
				w.line(",")
			}
			w.line("\t}")
		}
		w.line("}")
	}

	return w.buf, nil
}

// emitModels directly emits gofmt-formatted model/models.go.
func emitModels(metas []*modelMeta) ([]byte, error) {
	for _, mm := range metas {
		if !isValidGoIdent(mm.model.Name) {
			return nil, fmt.Errorf("invalid Go model identifier %q", mm.model.Name)
		}
		for i := range mm.fields {
			if !isValidGoIdent(mm.fields[i].goName) {
				return nil, fmt.Errorf("invalid Go field identifier %q", mm.fields[i].goName)
			}
		}
	}
	needsTime := false
	needsJSON := false
	est := 256
	for _, mm := range metas {
		if mm.needsTime {
			needsTime = true
		}
		if mm.needsJSON {
			needsJSON = true
		}
		est += 128 + len(mm.fields)*64
	}

	w := newCodeWriter(est)
	w.line("// Code generated by GCORM. DO NOT EDIT.")
	w.line("package model")

	if needsJSON && needsTime {
		w.line("")
		w.line("import (")
		w.line("\t\"encoding/json\"")
		w.line("\t\"time\"")
		w.line(")")
	} else if needsJSON {
		w.line("")
		w.line("import (")
		w.line("\t\"encoding/json\"")
		w.line(")")
	} else if needsTime {
		w.line("")
		w.line("import (")
		w.line("\t\"time\"")
		w.line(")")
	}

	for _, mm := range metas {
		w.str("\n// ")
		w.str(mm.model.Name)
		w.str(" represents the ")
		w.str(mm.model.Name)
		w.line(" model.")
		w.str("type ")
		w.str(mm.model.Name)
		w.line(" struct {")

		maxName := 0
		maxType := 0
		for i := range mm.fields {
			maxName = max(maxName, utf8.RuneCountInString(mm.fields[i].goName))
			maxType = max(maxType, utf8.RuneCountInString(mm.fields[i].modelGoType))
		}

		for _, fm := range mm.scalarFields {
			w.byte('\t')
			w.padded(fm.goName, maxName)
			w.padded(fm.modelGoType, maxType)
			w.str("`db:")
			w.str(fm.tagCol)
			w.str(" json:\"")
			w.str(fm.lowerName)
			w.line("\"`")
		}
		for _, fm := range mm.relationFields {
			w.byte('\t')
			w.padded(fm.goName, maxName)
			w.padded(fm.modelGoType, maxType)
			w.str("`db:\"-\" json:\"")
			w.str(fm.lowerName)
			w.line(",omitempty\"`")
		}
		w.line("}")
	}

	return w.buf, nil
}

// emitQuery directly emits gofmt-formatted query/<model>.go.
func emitQuery(mm *modelMeta, modelImport string, p generationPlan, first bool) []byte {
	name := mm.model.Name
	lower := mm.lowerName
	w := newCodeWriter(4096 + len(mm.fields)*1400)

	w.line("// Code generated by GCORM. DO NOT EDIT.")
	w.line("package query")

	if first || mm.needsJSON || mm.needsTime || mm.hasEnum {
		w.line("")
		w.line("import (")
		if mm.needsJSON {
			w.line("\t\"encoding/json\"")
		}
		if first {
			w.line("\t\"fmt\"")
			w.line("\t\"reflect\"")
			w.line("\t\"strings\"")
		}
		if mm.needsTime {
			w.line("\t\"time\"")
		}
		if mm.hasEnum {
			if first || mm.needsJSON || mm.needsTime {
				w.byte('\n')
			}
			w.str("\t\"")
			w.str(modelImport)
			w.line("\"")
		}
		w.line(")")
	}

	w.line("")
	w.str("type ")
	w.str(name)
	w.line("QueryOption interface {")
	w.str("\tapply")
	w.str(name)
	w.str("Query(*")
	w.str(name)
	w.line("QueryConfig)")
	w.line("}")

	w.line("")
	w.str("type ")
	w.str(name)
	w.line("QueryConfig struct {")
	w.str("\tWheres   []")
	w.str(name)
	w.line("WhereClause")
	w.str("\tOrderBys []")
	w.str(name)
	w.line("OrderByClause")
	w.str("\tIncludes []")
	w.str(name)
	w.line("IncludeClause")
	w.line("\tTake     *int")
	w.line("\tSkip     *int")
	w.line("}")

	w.line("")
	w.str("func Apply")
	w.str(name)
	w.str("Options(opts []")
	w.str(name)
	w.str("QueryOption) ")
	w.str(name)
	w.line("QueryConfig {")
	w.str("\tvar cfg ")
	w.str(name)
	w.line("QueryConfig")
	w.line("\tfor _, opt := range opts {")
	w.str("\t\topt.apply")
	w.str(name)
	w.line("Query(&cfg)")
	w.line("\t}")
	w.line("\treturn cfg")
	w.line("}")

	w.line("")
	w.str("type ")
	w.str(name)
	w.line("Query struct {")
	maxFieldName := 0
	for i := range mm.fields {
		if !p.Relations && mm.fields[i].isRelation {
			continue
		}
		maxFieldName = max(maxFieldName, utf8.RuneCountInString(queryMember(mm.model, mm.fields[i].goName)))
	}
	for i := range mm.fields {
		fm := &mm.fields[i]
		if !p.Relations && fm.isRelation {
			continue
		}
		w.byte('\t')
		w.padded(queryMember(mm.model, fm.goName), maxFieldName)
		w.str(lower)
		w.str(fm.goName)
		if fm.isRelation {
			w.line("Relation")
		} else {
			w.line("Field")
		}
	}
	w.line("}")

	w.str("\nconst ")
	w.str(name)
	w.str("Table = ")
	w.line(mm.tableQuoted)
	for _, fm := range mm.scalarFields {
		w.str("const ")
		w.str(name)
		w.str(fm.goName)
		w.str("Column = ")
		w.line(fm.colQuoted)
	}

	w.line("")
	// Field and relation receivers are stateless. Their zero values already
	// carry the correct concrete type.
	w.line("var " + name + " = " + name + "Query{}")

	w.line("")
	w.str("type ")
	w.str(name)
	w.line("WhereClause struct {")
	w.line("\tField    string")
	w.line("\tOperator string")
	w.line("\tValue    any")
	w.line("}")

	w.str("\nfunc (w ")
	w.str(name)
	w.str("WhereClause) apply")
	w.str(name)
	w.str("Query(c *")
	w.str(name)
	w.str("QueryConfig)")
	w.shortBody("c.Wheres = append(c.Wheres, w)")

	w.line("")
	w.str("type ")
	w.str(name)
	w.line("OrderByClause struct {")
	w.line("\tField     string")
	w.line("\tDirection string // \"ASC\" or \"DESC\"")
	w.line("}")

	w.str("\nfunc (o ")
	w.str(name)
	w.str("OrderByClause) apply")
	w.str(name)
	w.str("Query(c *")
	w.str(name)
	w.str("QueryConfig)")
	w.shortBody("c.OrderBys = append(c.OrderBys, o)")

	w.line("")
	w.str("type ")
	w.str(name)
	w.line("IncludeClause struct{ Relation string }")

	if p.Relations {
		w.str("\nfunc (i ")
		w.str(name)
		w.str("IncludeClause) apply")
		w.str(name)
		w.str("Query(c *")
		w.str(name)
		w.str("QueryConfig)")
		w.shortBody("c.Includes = append(c.Includes, i)")
	}

	w.line("")
	w.str("type ")
	w.str(name)
	w.line("TakeOption struct{ N int }")

	w.str("\nfunc (t ")
	w.str(name)
	w.str("TakeOption) apply")
	w.str(name)
	w.str("Query(c *")
	w.str(name)
	w.str("QueryConfig)")
	w.shortBody("c.Take = &t.N")

	w.line("")
	w.str("type ")
	w.str(name)
	w.line("SkipOption struct{ N int }")

	w.str("\nfunc (s ")
	w.str(name)
	w.str("SkipOption) apply")
	w.str(name)
	w.str("Query(c *")
	w.str(name)
	w.str("QueryConfig)")
	w.shortBody("c.Skip = &s.N")

	w.line("")
	w.str("func (")
	w.str(name)
	w.str("Query) Where(clauses ...")
	w.str(name)
	w.str("WhereClause) []")
	w.str(name)
	w.str("WhereClause")
	w.shortBody("return clauses")

	w.line("")
	w.str("func (")
	w.str(name)
	w.str("Query) AllowAll() " + name + "WhereClause")
	w.shortBody("return " + name + "WhereClause{Operator: \"ALL\"}")

	w.line("")
	w.str("func (")
	w.str(name)
	w.str("Query) OrderBy(clause ")
	w.str(name)
	w.str("OrderByClause) ")
	w.str(name)
	w.str("OrderByClause")
	w.shortBody("return clause")

	if p.Relations {
		w.line("")
		w.str("func (")
		w.str(name)
		w.str("Query) Include(clauses ...")
		w.str(name)
		w.str("IncludeClause) []")
		w.str(name)
		w.str("IncludeClause")
		w.shortBody("return clauses")
	}

	w.line("")
	w.str("func (")
	w.str(name)
	w.str("Query) Take(n int) ")
	w.str(name)
	w.str("TakeOption")
	w.shortBody("return " + name + "TakeOption{N: n}")

	w.line("")
	w.str("func (")
	w.str(name)
	w.str("Query) Skip(n int) ")
	w.str(name)
	w.str("SkipOption")
	w.shortBody("return " + name + "SkipOption{N: n}")

	w.line("")
	w.str("func (")
	w.str(name)
	w.str("Query) AND(clauses ...")
	w.str(name)
	w.str("WhereClause) ")
	w.str(name)
	w.line("WhereClause {")
	w.str("\treturn ")
	w.str(name)
	w.line("WhereClause{\"__AND__\", \"\", clauses}")
	w.line("}")

	w.line("")
	w.str("func (")
	w.str(name)
	w.str("Query) OR(clauses ...")
	w.str(name)
	w.str("WhereClause) ")
	w.str(name)
	w.line("WhereClause {")
	w.str("\treturn ")
	w.str(name)
	w.line("WhereClause{\"__OR__\", \"\", clauses}")
	w.line("}")

	w.line("")
	w.str("func (")
	w.str(name)
	w.str("Query) NOT(clause ")
	w.str(name)
	w.str("WhereClause) ")
	w.str(name)
	w.line("WhereClause {")
	w.str("\treturn ")
	w.str(name)
	w.line("WhereClause{\"__NOT__\", \"\", clause}")
	w.line("}")

	w.line("")
	w.str("func (")
	w.str(name)
	w.str("Query) Cursor(field string, value any) ")
	w.str(name)
	w.line("WhereClause {")
	w.str("\treturn ")
	w.str(name)
	w.line("WhereClause{field, \">\", value}")
	w.line("}")

	w.line("\nfunc (" + name + "Query) CursorAfter(order []" + name + "OrderByClause, values ...any) (" + name + "WhereClause, error) {")
	w.line("	return cursorAfter[" + name + "WhereClause](order, values)")
	w.line("}")

	for i := range mm.fields {
		fm := &mm.fields[i]
		if !fm.isRelation {
			recv := lower + fm.goName + "Field"
			w.str("\ntype ")
			w.str(recv)
			w.line(" struct{}\n")

			emitFieldClauseMethod(&w, recv, "Equals", fm.queryGoType, name, fm.colQuoted, "=")
			emitFieldClauseMethod(&w, recv, "Not", fm.queryGoType, name, fm.colQuoted, "!=")

			inFn := "inValues"
			if fm.queryGoType == "int64" && !p.boxInt64In {
				inFn = "inInt64"
			}
			for _, op := range []string{"In", "NotIn"} {
				sqlOp := "IN"
				if op == "NotIn" {
					sqlOp = "NOT IN"
				}
				w.line("func (" + recv + ") " + op + "(vals ..." + fm.queryGoType + ") " + name + "WhereClause {")
				w.line("	return " + name + "WhereClause{" + fm.colQuoted + ", " + strconv.Quote(sqlOp) + ", " + inFn + "(vals)}")
				w.line("}")
			}

			if fm.isComparable {
				if p.Upsert {
					w.line("func (" + recv + ") LtExcluded() " + name + "WhereClause {")
					w.line("\treturn " + name + "WhereClause{" + fm.colQuoted + ", \"< EXCLUDED\", nil}")
					w.line("}")
					w.line("func (" + recv + ") GtExcluded() " + name + "WhereClause {")
					w.line("\treturn " + name + "WhereClause{" + fm.colQuoted + ", \"> EXCLUDED\", nil}")
					w.line("}")
				}
				emitFieldClauseMethod(&w, recv, "Lt", fm.queryGoType, name, fm.colQuoted, "<")
				emitFieldClauseMethod(&w, recv, "Lte", fm.queryGoType, name, fm.colQuoted, "<=")
				emitFieldClauseMethod(&w, recv, "Gt", fm.queryGoType, name, fm.colQuoted, ">")
				emitFieldClauseMethod(&w, recv, "Gte", fm.queryGoType, name, fm.colQuoted, ">=")
			}
			if fm.isString {
				emitFieldClauseMethod(&w, recv, "Contains", "string", name, fm.colQuoted, "CONTAINS")
				emitFieldClauseMethod(&w, recv, "StartsWith", "string", name, fm.colQuoted, "STARTS_WITH")
				emitFieldClauseMethod(&w, recv, "EndsWith", "string", name, fm.colQuoted, "ENDS_WITH")
			}
			if fm.field.IsOptional {
				w.str("func (")
				w.str(recv)
				w.str(") IsNull() ")
				w.str(name)
				w.line("WhereClause {")
				w.str("\treturn ")
				w.str(name)
				w.str("WhereClause{")
				w.str(fm.colQuoted)
				w.line(", \"IS NULL\", nil}")
				w.line("}")
			}
			if fm.isWritable {
				if p.Upsert {
					w.line("func (" + recv + ") SetExcluded() " + name + "SetClause {")
					w.line("\treturn " + name + "SetClause{Value: ExcludedColumn(" + fm.colQuoted + ")}")
					w.line("}")
				}
				w.str("func (")
				w.str(recv)
				w.str(") Set(v ")
				w.str(fm.setGoType)
				w.str(") ")
				w.str(name)
				w.str("SetClause")
				w.shortBody("return " + name + "SetClause{" + fm.colQuoted + ", v}")
				if fm.field.IsOptional {
					w.str("func (")
					w.str(recv)
					w.str(") SetNull() ")
					w.str(name)
					w.line("SetClause {")
					w.str("\treturn ")
					w.str(name)
					w.str("SetClause{")
					w.str(fm.colQuoted)
					w.line(", nil}")
					w.line("}")
				}
			}
			w.str("func (")
			w.str(recv)
			w.str(") Asc() ")
			w.str(name)
			w.line("OrderByClause {")
			w.str("\treturn ")
			w.str(name)
			w.str("OrderByClause{")
			w.str(fm.colQuoted)
			w.line(", \"ASC\"}")
			w.line("}")

			w.str("func (")
			w.str(recv)
			w.str(") Desc() ")
			w.str(name)
			w.str("OrderByClause")
			w.shortBody("return " + name + "OrderByClause{" + fm.colQuoted + ", \"DESC\"}")
		} else if p.Relations {
			recv := lower + fm.goName + "Relation"
			w.str("\ntype ")
			w.str(recv)
			w.line(" struct{}")
			w.str("\nfunc (")
			w.str(recv)
			w.str(") Fetch() ")
			w.str(name)
			w.line("IncludeClause {")
			w.str("\treturn ")
			w.str(name)
			w.str("IncludeClause{Relation: \"")
			w.str(fm.field.Name)
			w.line("\"}")
			w.line("}")
		}
	}

	w.line("")
	w.str("type ")
	w.str(name)
	w.line("SetClause struct {")
	w.line("\tField string")
	w.line("\tValue any")
	w.line("}")

	if p.aggregates() {
		w.line("")
		w.str("type ")
		w.str(name)
		w.line("AggregateOption struct {")
		w.line("\tFn    string")
		w.line("\tField string")
		w.line("}")
	}

	if p.Aggregate {
		w.line("")
		w.str("type ")
		w.str(name)
		w.line("AggregateResult struct {")
		w.line("\tCount int64")
		w.line("\tAvg   map[string]*float64")
		w.line("\tSum   map[string]*float64")
		w.line("\tMin   map[string]any")
		w.line("\tMax   map[string]any")
		w.line("}")
	}

	if p.GroupBy {
		w.line("")
		w.str("type ")
		w.str(name)
		w.line("GroupByResult struct {")
		w.line("\tGroup map[string]any")
		w.line("\tCount int64")
		w.line("\tAvg   map[string]*float64")
		w.line("\tSum   map[string]*float64")
		w.line("\tMin   map[string]any")
		w.line("\tMax   map[string]any")
		w.line("}")
	}

	w.str("\n// ")
	w.str(name)
	w.str("CreateInput holds data for creating a ")
	w.str(name)
	w.line(" record.")
	w.line("// Fields with a database default are pointers: nil uses the column DEFAULT.")
	w.line("// A cuid() field left empty gets a client-generated id. Generated (computed)")
	w.line("// columns are read-only and therefore absent.")
	w.str("type ")
	w.str(name)
	w.line("CreateInput struct {")
	maxCreate := 0
	for _, fm := range mm.writableFields {
		maxCreate = max(maxCreate, utf8.RuneCountInString(fm.goName))
	}
	for _, fm := range mm.relationFields {
		maxCreate = max(maxCreate, utf8.RuneCountInString(fm.goName))
	}
	for _, fm := range mm.writableFields {
		w.byte('\t')
		w.padded(fm.goName, maxCreate)
		w.line(fm.createGoType)
	}
	for _, fm := range mm.relationFields {
		w.byte('\t')
		w.padded(fm.goName, maxCreate)
		w.byte('*')
		w.str(fm.field.ModelType)
		w.line("CreateNestedInput")
	}
	w.line("}")

	w.line("\n// ScalarValues returns the writable scalar field values in column order.")
	w.line("// Defaulted fields are returned as their pointer (nil means DEFAULT).")
	w.str("func (d ")
	w.str(name)
	w.line("CreateInput) ScalarValues() []any {")
	w.str("\treturn []any{")
	for i, fm := range mm.writableFields {
		if i > 0 {
			w.str(", ")
		}
		w.str("d.")
		w.str(fm.goName)
	}
	w.line("}")
	w.line("}")

	w.line("")
	w.str("type ")
	w.str(name)
	w.line("CreateNestedInput struct {")
	w.str("\tCreate  *")
	w.str(name)
	w.line("CreateInput")
	w.str("\tConnect *")
	w.str(name)
	w.line("WhereUniqueInput")
	w.line("}")

	w.line("")
	w.str("type ")
	w.str(name)
	w.line("WhereUniqueInput struct {")
	maxUniq := 0
	for _, fm := range mm.uniqueFields {
		maxUniq = max(maxUniq, utf8.RuneCountInString(fm.goName))
	}
	for _, fm := range mm.uniqueFields {
		w.byte('\t')
		w.padded(fm.goName, maxUniq)
		w.byte('*')
		w.line(setGoTypeForField(fm.field))
	}
	w.line("}")

	return w.buf
}

func emitFieldClauseMethod(w *codeWriter, recv, method, argType, modelName, colQuoted, op string) {
	w.str("func (")
	w.str(recv)
	w.str(") ")
	w.str(method)
	w.str("(v ")
	w.str(argType)
	w.str(") ")
	w.str(modelName)
	if method == "Equals" {
		w.str("WhereClause")
		w.shortBody("return " + modelName + "WhereClause{" + colQuoted + ", \"=\", v}")
		return
	}
	w.line("WhereClause {")
	w.str("\treturn ")
	w.str(modelName)
	w.str("WhereClause{")
	w.str(colQuoted)
	w.str(", \"")
	w.str(op)
	w.line("\", v}")
	w.line("}")
}

// clientWideBulkHelpers is only emitted when at least one model has >64 writable columns.
const clientWideBulkHelpers = `
// bulkStatement is one INSERT statement of a bulk create.
type bulkStatement struct {
	query string
	args  []any
}

// buildBulkInsert splits rows into INSERT statements. provided[r][i] reports
// whether column i of row r has a value; unprovided columns use the database
// default: the DEFAULT keyword on postgresql/mysql, and on sqlite (which has no
// DEFAULT in multi-row VALUES) consecutive rows with the same provided columns
// share a statement that omits the unprovided columns, preserving row order.
func (c *Client) buildBulkInsert(table, rowID string, columns []string, rows [][]any, provided [][]bool, batchSize int, conflictDoNothing bool, conflictColumns, returningColumns []string) ([]bulkStatement, error) {
	type rowGroup struct {
		cols []int
		rows []int
	}
	var groups []*rowGroup
	if c.dialect == "sqlite" {
		for r := range rows {
			if r > 0 && slices.Equal(provided[r], provided[r-1]) {
				last := groups[len(groups)-1]
				last.rows = append(last.rows, r)
				continue
			}
			var cols []int
			for i := range columns {
				if provided[r][i] {
					cols = append(cols, i)
				}
			}
			groups = append(groups, &rowGroup{cols: cols, rows: []int{r}})
		}
	} else {
		all := &rowGroup{cols: make([]int, len(columns)), rows: make([]int, len(rows))}
		for i := range columns {
			all.cols[i] = i
		}
		for r := range rows {
			all.rows[r] = r
		}
		groups = append(groups, all)
	}

	var stmts []bulkStatement
	for _, g := range groups {
		quotedCols := make([]string, len(g.cols))
		for j, col := range g.cols {
			quotedCols[j] = c.quoteIdentifier(columns[col])
		}
		firstQuotedCol := ""
		if len(quotedCols) > 0 {
			firstQuotedCol = quotedCols[0]
		}
		suffix := c.bulkInsertSuffix(firstQuotedCol, conflictDoNothing, conflictColumns, returningColumns)
		if len(g.cols) == 0 {
			var q string
			switch c.dialect {
			case "sqlite":
				var err error
				q, err = sqliteDefaultInsert(table, rowID, suffix, conflictDoNothing)
				if err != nil {
					return nil, err
				}
			case "mysql":
				q = "INSERT INTO " + table + " () VALUES ()" + suffix
			default:
				q = "INSERT INTO " + table + " DEFAULT VALUES" + suffix
			}
			for range g.rows {
				stmts = append(stmts, bulkStatement{query: q})
			}
			continue
		}
		prefix := "INSERT INTO " + table + " (" + strings.Join(quotedCols, ", ") + ") VALUES "
		perStatement := c.bulkRowsPerStatement(batchSize, len(g.cols))
		if perStatement == 0 {
			return nil, errBulkWidth
		}
		for start := 0; start < len(g.rows); start += perStatement {
			end := min(start+perStatement, len(g.rows))
			rowCount := end - start
			argIdx := 0
			args := make([]any, 0, rowCount*len(g.cols))
			var qb strings.Builder
			qb.Grow(len(prefix) + rowCount*(len(g.cols)*5+4) + len(suffix))
			qb.WriteString(prefix)
			for idx, r := range g.rows[start:end] {
				if idx > 0 {
					qb.WriteString(", ")
				}
				qb.WriteByte('(')
				for j, col := range g.cols {
					if j > 0 {
						qb.WriteString(", ")
					}
					if !provided[r][col] {
						qb.WriteString("DEFAULT")
						continue
					}
					argIdx++
					c.appendPlaceholder(&qb, argIdx)
					args = append(args, rows[r][col])
				}
				qb.WriteByte(')')
			}
			qb.WriteString(suffix)
			stmts = append(stmts, bulkStatement{query: qb.String(), args: args})
		}
	}
	return stmts, nil
}
`

// clientCUIDHelpers is emitted only when at least one model uses @default(cuid()).
const clientCUIDHelpers = `
type cuidRandBuf struct {
	buf [512]byte
	pos int
}

var (
	cuidCounter     atomic.Uint32
	cuidFingerprint = newCUIDFingerprint()
	cuidRandPool    = sync.Pool{New: func() any { return &cuidRandBuf{pos: 512} }}
)

const cuidBlockSize = 36 * 36 * 36 * 36

func init() {
	cuidCounter.Store(uint32(cuidRandomUint64()))
}

func cuidRandomUint64() uint64 {
	b := cuidRandPool.Get().(*cuidRandBuf)
	if b.pos+8 > len(b.buf) {
		_, _ = cryptorand.Read(b.buf[:])
		b.pos = 0
	}
	v := binary.BigEndian.Uint64(b.buf[b.pos : b.pos+8])
	b.pos += 8
	cuidRandPool.Put(b)
	return v
}

// newCUID returns a 25-character collision-resistant id in the cuid layout:
// "c" + timestamp + counter + host fingerprint + 8 random base36 characters.
func newCUID() string {
	var out [25]byte
	var tmp [16]byte
	rnd := cuidRandomUint64()
	r1 := uint32(rnd >> 32)
	r2 := uint32(rnd)
	out[0] = 'c'
	writeCUIDPad(out[1:9], strconv.AppendInt(tmp[:0], time.Now().UnixMilli(), 36))
	writeCUIDPad(out[9:13], strconv.AppendUint(tmp[:0], uint64(cuidCounter.Add(1)%cuidBlockSize), 36))
	copy(out[13:17], cuidFingerprint)
	writeCUIDPad(out[17:21], strconv.AppendUint(tmp[:0], uint64(r1%cuidBlockSize), 36))
	writeCUIDPad(out[21:25], strconv.AppendUint(tmp[:0], uint64(r2%cuidBlockSize), 36))
	return string(out[:])
}

func writeCUIDPad(dst, src []byte) {
	n := len(dst)
	if len(src) >= n {
		copy(dst, src[len(src)-n:])
		return
	}
	pad := n - len(src)
	for i := 0; i < pad; i++ {
		dst[i] = '0'
	}
	copy(dst[pad:], src)
}

func newCUIDFingerprint() string {
	host, _ := os.Hostname()
	sum := len(host) + 36
	for _, r := range host {
		sum += int(r)
	}
	var out [4]byte
	var tmp [16]byte
	writeCUIDPad(out[0:2], strconv.AppendInt(tmp[:0], int64(os.Getpid()), 36))
	writeCUIDPad(out[2:4], strconv.AppendInt(tmp[:0], int64(sum), 36))
	return string(out[:])
}

func resolveCUID(s string) string {
	if s == "" {
		return newCUID()
	}
	return s
}

func resolveOptCUID(p *string) string {
	if p != nil {
		return *p
	}
	return newCUID()
}
`

const arrayFormatHelpers = `
func writePGQuotedString(b *strings.Builder, s string) {
	b.WriteByte('"')
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' || s[i] == '"' {
			if i > start {
				b.WriteString(s[start:i])
			}
			b.WriteByte('\\')
			b.WriteByte(s[i])
			start = i + 1
		}
	}
	if start < len(s) {
		b.WriteString(s[start:])
	}
	b.WriteByte('"')
}

func formatDelimArray[T any](xs []T, open, close byte, grow int, write func(*strings.Builder, T)) string {
	if len(xs) == 0 {
		if open == '[' {
			return "[]"
		}
		return "{}"
	}
	var b strings.Builder
	b.Grow(len(xs)*grow + 2)
	b.WriteByte(open)
	for i, x := range xs {
		if i > 0 {
			b.WriteByte(',')
		}
		write(&b, x)
	}
	b.WriteByte(close)
	return b.String()
}
`

// Exactly one of xs and boxed supplies the array elements.
// Count the leading run of nonnegative IDs with the same decimal width.
// Check the sign before converting: the 19-digit range extends past MaxInt64.
const integerArrayHelper = `
func formatIntArray[T ~int | ~int16 | ~int32 | ~int64](xs []T, boxed []any, open, close byte) string {
	at := func(i int) int64 {
		if boxed != nil {
			return boxed[i].(int64)
		}
		return int64(xs[i])
	}
	n := max(len(xs), len(boxed))
	if n == 0 {
		if open == '[' {
			return "[]"
		}
		return "{}"
	}
	size := 2*n + 1 // Delimiters, commas and one digit per value.
	i := 0
	if len(xs) > 0 && xs[0] >= 0 {
		lo, hi, extra := uint64(0), uint64(10), 0
		for uint64(xs[0]) >= hi {
			lo, hi, extra = hi, hi*10, extra+1
		}
		for i < len(xs) && xs[i] >= 0 && uint64(xs[i])-lo < hi-lo {
			i++
		}
		size += i * extra
	}
	for ; i < n; i++ {
		v := at(i)
		u := uint64(v)
		if v < 0 {
			size++
			u = -u // Unsigned negation also handles MinInt64.
		}
		for u >= 100_000_000 {
			u /= 100_000_000
			size += 8
		}
		if u >= 10_000 {
			u /= 10_000
			size += 4
		}
		if u >= 100 {
			u /= 100
			size += 2
		}
		if u >= 10 {
			size++
		}
	}
	var b strings.Builder
	b.Grow(size)
	b.WriteByte(open)
	var scratch [256]byte
	buf := scratch[:0]
	for i := range n {
		if cap(buf)-len(buf) < 21 { // A comma and a signed int64.
			b.Write(buf)
			buf = buf[:0]
		}
		if i > 0 {
			buf = append(buf, ',')
		}
		buf = strconv.AppendInt(buf, at(i), 10)
	}
	b.Write(buf)
	b.WriteByte(close)
	return b.String()
}
`

const clientListEncodeHelpers = `
func formatJSONStringArray(xs []string) (string, bool) {
	if len(xs) == 0 {
		return "[]", true
	}
	var b strings.Builder
	b.Grow(len(xs)*8 + 2)
	b.WriteByte('[')
	for i, s := range xs {
		for j := 0; j < len(s); j++ {
			c := s[j]
			if c < 0x20 || c >= 0x80 || c == '"' || c == '\\' || c == '<' || c == '>' || c == '&' {
				return "", false
			}
		}
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteByte('"')
		b.WriteString(s)
		b.WriteByte('"')
	}
	b.WriteByte(']')
	return b.String(), true
}

// Value implements driver.Valuer.
func (v listValue) Value() (driver.Value, error) {
	if v.dialect == "postgresql" {
		switch xs := v.list.(type) {
		case []string:
			return formatDelimArray(xs, '{', '}', 8, writePGQuotedString), nil
		case []int:
			return formatIntArray(xs, nil, '{', '}'), nil
		case []int64:
			return formatIntArray(xs, nil, '{', '}'), nil
		case []int32:
			return formatIntArray(xs, nil, '{', '}'), nil
		case []int16:
			return formatIntArray(xs, nil, '{', '}'), nil
		case []float64:
			var num [32]byte
			return formatDelimArray(xs, '{', '}', 10, func(b *strings.Builder, f float64) {
				b.Write(strconv.AppendFloat(num[:0], f, 'g', -1, 64))
			}), nil
		case []bool:
			return formatDelimArray(xs, '{', '}', 2, func(b *strings.Builder, flag bool) {
				if flag {
					b.WriteByte('t')
				} else {
					b.WriteByte('f')
				}
			}), nil
		}
	} else {
		switch xs := v.list.(type) {
		case []string:
			if s, ok := formatJSONStringArray(xs); ok {
				return s, nil
			}
		case []int:
			return formatIntArray(xs, nil, '[', ']'), nil
		case []int64:
			return formatIntArray(xs, nil, '[', ']'), nil
		case []int32:
			return formatIntArray(xs, nil, '[', ']'), nil
		case []int16:
			return formatIntArray(xs, nil, '[', ']'), nil
		case []bool:
			return formatDelimArray(xs, '[', ']', 6, func(b *strings.Builder, flag bool) {
				if flag {
					b.WriteString("true")
				} else {
					b.WriteString("false")
				}
			}), nil
		}
	}
	rv := reflect.ValueOf(v.list)
	if !rv.IsValid() || rv.Kind() != reflect.Slice {
		return nil, fmt.Errorf("list value: expected a slice, got %T", v.list)
	}
	if v.dialect != "postgresql" {
		if rv.IsNil() {
			return "[]", nil
		}
		data, err := json.Marshal(v.list)
		if err != nil {
			return nil, err
		}
		return string(data), nil
	}
	var b strings.Builder
	b.Grow(rv.Len()*8 + 2)
	b.WriteByte('{')
	for i := 0; i < rv.Len(); i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		text, err := pgArrayElementText(rv.Index(i).Interface())
		if err != nil {
			return nil, err
		}
		writePGQuotedString(&b, text)
	}
	b.WriteByte('}')
	return b.String(), nil
}

func pgArrayElementText(v any) (string, error) {
	switch x := v.(type) {
	case time.Time:
		return x.Format("2006-01-02 15:04:05.999999999Z07:00"), nil
	case json.RawMessage:
		return string(x), nil
	case []byte:
		return "\\x" + hex.EncodeToString(x), nil
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.String:
		return rv.String(), nil
	case reflect.Bool:
		if rv.Bool() {
			return "t", nil
		}
		return "f", nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return strconv.FormatInt(rv.Int(), 10), nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return strconv.FormatUint(rv.Uint(), 10), nil
	case reflect.Float32, reflect.Float64:
		return strconv.FormatFloat(rv.Float(), 'g', -1, rv.Type().Bits()), nil
	}
	return "", fmt.Errorf("list value: unsupported element type %T", v)
}
`

// clientStaticHelpers is pre-gofmt'd runtime helper code emitted once when a
// schema contains at least one model.
const clientStaticHelpers = `
type Option func(*Client)

` + sqliteLimitOption + `// WithDialect sets the SQL dialect ("postgresql", "mysql", "sqlite").
func WithDialect(d string) Option {
	return func(c *Client) { c.dialect = d }
}

// WithErrorHandler installs a hook applied to database errors returned by the client.
func WithErrorHandler(handler func(error) error) Option {
	return func(c *Client) { c.errorHandler = handler }
}

func (c *Client) dbError(err error) error {
	if err == nil || c.errorHandler == nil {
		return err
	}
	handled := c.errorHandler(err)
	if handled == nil {
		return err
	}
	if v := reflect.ValueOf(handled); v.Kind() == reflect.Pointer && v.IsNil() {
		return err
	}
	return handled
}

func (c *Client) Close() error {
	return c.db.Close()
}

func (c *Client) DB() *sql.DB {
	return c.db
}

var pgPlaceholders = [33]string{
	"", "$1", "$2", "$3", "$4", "$5", "$6", "$7", "$8", "$9", "$10", "$11", "$12", "$13", "$14", "$15", "$16",
	"$17", "$18", "$19", "$20", "$21", "$22", "$23", "$24", "$25", "$26", "$27", "$28", "$29", "$30", "$31", "$32",
}

func (c *Client) appendPlaceholder(b *strings.Builder, n int) {
	if c.dialect == "postgresql" {
		if n > 0 && n < len(pgPlaceholders) {
			b.WriteString(pgPlaceholders[n])
			return
		}
		var num [20]byte
		num[0] = '$'
		b.Write(strconv.AppendInt(num[:1], int64(n), 10))
		return
	}
	b.WriteByte('?')
}

func (c *Client) pickQuote(std, mysql string) string {
	if c.dialect == "mysql" {
		return mysql
	}
	return std
}

func (c *Client) pickDialect(pg, mysql, sqlite string) string {
	switch c.dialect {
	case "mysql":
		return mysql
	case "sqlite":
		return sqlite
	default:
		return pg
	}
}

func optInt(p *int) (int, bool) {
	if p == nil {
		return 0, false
	}
	return *p, true
}

func writePair(b *strings.Builder, s1, s2 string) {
	b.WriteString(s1)
	b.WriteString(s2)
}

func driverArg(v any) any {
	switch x := v.(type) {
	case int:
		return int64(x)
	case int32:
		return int64(x)
	case int16:
		return int64(x)
	case *string:
		if x != nil {
			return *x
		}
		return nil
	case *int:
		if x != nil {
			return int64(*x)
		}
		return nil
	case *int64:
		if x != nil {
			return *x
		}
		return nil
	case *bool:
		if x != nil {
			return *x
		}
		return nil
	}
	return v
}

type optStringScanner struct{ dest **string }

func (s optStringScanner) Scan(src any) error {
	if src == nil {
		*s.dest = nil
		return nil
	}
	var v string
	switch x := src.(type) {
	case string:
		v = x
	case []byte:
		v = string(x)
	default:
		var ns sql.NullString
		if err := ns.Scan(src); err != nil {
			return err
		}
		v = ns.String
	}
	*s.dest = &v
	return nil
}
`

const aggregateExpression = `
func appendAggExpr(b *strings.Builder, fn, field string) {
	b.WriteString(", ")
	b.WriteString(fn)
	b.WriteByte('(')
	b.WriteString(field)
	b.WriteByte(')')
}
`

const orderingHelpers = `
func appendOrderBy[T ~struct{ Field, Direction string }](qb *strings.Builder, c *Client, orderBys []T, quote func(*Client, string) (string, error), take, skip int) error {
	if take < 0 || skip < 0 {
		return fmt.Errorf("negative Take or Skip")
	}
	if len(orderBys) == 0 {
		return nil
	}
	qb.WriteString(" ORDER BY ")
	for i, option := range orderBys {
		ob := struct{ Field, Direction string }(option)
		if i > 0 {
			qb.WriteString(", ")
		}
		field, err := quote(c, ob.Field)
		if err != nil {
			return err
		}
		dir := ob.Direction
		if dir != "ASC" && dir != "DESC" {
			if dir = strings.ToUpper(dir); dir != "ASC" && dir != "DESC" {
				return fmt.Errorf("invalid order direction %q", ob.Direction)
			}
		}
		writePair(qb, field, " ")
		qb.WriteString(dir)
	}
	return nil
}

func appendLimitOffset(b *strings.Builder, dialect string, take int, hasTake bool, skip int, hasSkip bool) {
	var numBuf [20]byte
	if hasTake {
		b.WriteString(" LIMIT ")
		b.Write(strconv.AppendInt(numBuf[:0], int64(take), 10))
	}
	if hasSkip {
		if !hasTake {
			switch dialect {
			case "mysql":
				b.WriteString(" LIMIT 18446744073709551615")
			case "sqlite":
				b.WriteString(" LIMIT -1")
			}
		}
		b.WriteString(" OFFSET ")
		b.Write(strconv.AppendInt(numBuf[:0], int64(skip), 10))
	}
}

const (
	pgValuesPrefix = "$1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16"
	qValuesPrefix  = "?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?"
)

func (c *Client) appendValuesPlaceholders(b *strings.Builder, n int) {
	b.WriteString(") VALUES (")
	if n > 0 && n <= 16 {
		if c.dialect == "postgresql" {
			end := 4*n - 2
			if n > 9 {
				end = 34 + 5*(n-9)
			}
			b.WriteString(pgValuesPrefix[:end])
		} else {
			b.WriteString(qValuesPrefix[:3*n-2])
		}
		b.WriteByte(')')
		return
	}
	for i := 1; i <= n; i++ {
		if i > 1 {
			b.WriteString(", ")
		}
		c.appendPlaceholder(b, i)
	}
	b.WriteByte(')')
}
`

// A fixed column set lets all batches reuse one statement and argument buffer.
// Keep the bind budget and execution boundaries identical to the dynamic path.
const fixedBulkHelper = `
func (c *Client) fixedBulk(n, width, requested int, prefix, row, suffix string, values func([]any, int) []any, fn func(string, []any) error) error {
	if n == 0 {
		return nil
	}
	size := min(n, c.bulkRowsPerStatement(requested, width))
	if size == 0 {
		return errBulkWidth
	}
	var b strings.Builder
	rowBytes := len(row) + 2
	if c.dialect == "postgresql" {
		rowBytes = width*8 + 2
	}
	b.Grow(len(prefix) + size*rowBytes + len(suffix))
	b.WriteString(prefix)
	tail, remainder := 0, n%size
	for i := range size {
		if i == remainder {
			tail = b.Len()
		}
		if i != 0 {
			b.WriteString(", ")
		}
		if c.dialect != "postgresql" {
			b.WriteString(row)
			continue
		}
		b.WriteByte('(')
		for j := range width {
			if j != 0 {
				b.WriteString(", ")
			}
			c.appendPlaceholder(&b, i*width+j+1)
		}
		b.WriteByte(')')
	}
	b.WriteString(suffix)
	stmt := b.String()
	args := make([]any, 0, size*width)
	for start := 0; start < n; start += size {
		end := min(n, start+size)
		args = args[:0]
		for i := start; i < end; i++ {
			args = values(args, i)
		}
		if end-start != size {
			// Keep numbered placeholders in the final PostgreSQL batch.
			stmt = stmt[:tail] + suffix
		}
		if err := fn(stmt, args); err != nil {
			return err
		}
	}
	return nil
}
`

const bulkHelpers = `
var errBulkWidth = fmt.Errorf("bulk row exceeds bind parameter limit")

func (c *Client) bulkRowsPerStatement(requested, width int) int {
	limit := c.maxBindParams() / max(1, width)
	if requested > 0 {
		return min(requested, limit)
	}
	return limit
}
`

const variableBulkBatches = `
func (c *Client) sqliteBulkBatches(n int, table, rowID string, cols []string, batchSize int, conflictDoNothing bool, conflictCols, returningCols []string, maskAt func(int) uint64, writeRow func(*strings.Builder, []any, int, uint64) []any, fn func(string, []any) error) error {
	if limit := c.maxBindParams(); limit < len(cols) {
		for i := range n {
			if bits.OnesCount64(maskAt(i)) > limit {
				return errBulkWidth
			}
		}
	}
	suffix := c.bulkInsertSuffix("", conflictDoNothing, conflictCols, returningCols)
	var qb strings.Builder
	var args []any
	for runStart := 0; runStart < n; {
		mask := maskAt(runStart)
		runEnd := runStart + 1
		for runEnd < n && maskAt(runEnd) == mask {
			runEnd++
		}
		if mask == 0 {
			q, err := sqliteDefaultInsert(table, rowID, suffix, conflictDoNothing)
			if err != nil {
				return err
			}
			for r := runStart; r < runEnd; r++ {
				if err := fn(q, nil); err != nil {
					return err
				}
			}
			runStart = runEnd
			continue
		}
		prefix, activeCols := c.sqliteInsertPrefix(table, cols, mask)
		perStatement := c.bulkRowsPerStatement(batchSize, activeCols)
		for start := runStart; start < runEnd; start += perStatement {
			end := min(start+perStatement, runEnd)
			qb.Reset()
			qb.Grow(len(prefix) + (end-start)*(activeCols*3+4) + len(suffix))
			qb.WriteString(prefix)
			needArgs := (end - start) * activeCols
			if cap(args) < needArgs {
				args = make([]any, 0, needArgs)
			} else {
				args = args[:0]
			}
			qb.WriteByte('(')
			for r := start; r < end; r++ {
				if r > start {
					qb.WriteString("), (")
				}
				args = writeRow(&qb, args, r, mask)
			}
			qb.WriteByte(')')
			qb.WriteString(suffix)
			if err := fn(qb.String(), args); err != nil {
				return err
			}
		}
		runStart = runEnd
	}
	return nil
}

func (c *Client) standardBulkBatches(n, wCount int, prefix, suffix string, batchSize int, writeRow func(*strings.Builder, int, []any, int) (int, []any), fn func(string, []any) error) error {
	perStatement := c.bulkRowsPerStatement(batchSize, wCount)
	if perStatement == 0 {
		return errBulkWidth
	}
	var qb strings.Builder
	args := make([]any, 0, min(n, perStatement)*wCount)
	perCol := 7
	if c.dialect == "mysql" {
		perCol = 5
	}
	for start := 0; start < n; start += perStatement {
		end := min(start+perStatement, n)
		argIdx := 0
		args = args[:0]
		qb.Reset()
		qb.Grow(len(prefix) + (end-start)*(wCount*perCol+4) + len(suffix))
		qb.WriteString(prefix)
		qb.WriteByte('(')
		for r := start; r < end; r++ {
			if r > start {
				qb.WriteString("), (")
			}
			argIdx, args = writeRow(&qb, argIdx, args, r)
		}
		qb.WriteByte(')')
		qb.WriteString(suffix)
		if err := fn(qb.String(), args); err != nil {
			return err
		}
	}
	return nil
}
`

const bulkExecHelpers = `
func (c *Client) execBulk(ctx context.Context, op string, n int, each func(context.Context, []string, func(string, []any) error) error) (int64, error) {
	if n == 0 {
		return 0, nil
	}
	var total int64
	err := each(ctx, nil, func(q string, args []any) error {
		affected, err := c.execRowsAffected(ctx, op, q, args)
		if err == nil {
			total += affected
		}
		return err
	})
	return total, err
}

func queryBulkReturning[T any](ctx context.Context, c *Client, op string, n int, customRet, cols []string, each func(context.Context, []string, func(string, []any) error) error, scan func(*sql.Rows, *[]T) error) ([]T, error) {
	if c.dialect != "postgresql" && c.dialect != "sqlite" {
		return nil, fmt.Errorf("%s: RETURNING is only supported for postgresql and sqlite", op)
	}
	if len(customRet) > 0 {
		return nil, fmt.Errorf("%s: custom returning columns require DoReturningValues", op)
	}
	if n == 0 {
		return []T{}, nil
	}
	results := make([]T, 0, n)
	err := each(ctx, cols, func(q string, args []any) error {
		rows, err := c.executor.QueryContext(ctx, q, args...)
		if err != nil {
			return fmt.Errorf("%s: %w", op, c.dbError(err))
		}
		scanErr := scan(rows, &results)
		rowsErr := rows.Err()
		closeErr := rows.Close()
		if scanErr != nil {
			return fmt.Errorf("%s scan: %w", op, c.dbError(scanErr))
		}
		if rowsErr != nil {
			return fmt.Errorf("%s rows: %w", op, c.dbError(rowsErr))
		}
		if closeErr != nil {
			return fmt.Errorf("%s close: %w", op, c.dbError(closeErr))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return results, nil
}

func (c *Client) queryBulkMaps(ctx context.Context, op string, n int, retCols, defaultCols []string, each func(context.Context, []string, func(string, []any) error) error) ([]map[string]any, error) {
	if len(retCols) == 0 {
		retCols = defaultCols
	}
	return queryBulkReturning(ctx, c, op, n, nil, retCols, each, func(rows *sql.Rows, results *[]map[string]any) error {
		batch, err := scanRowsToMaps(rows)
		*results = append(*results, batch...)
		return err
	})
}
`

// Finish explicitly to report close errors before loading includes. Clearing
// the pointer keeps the deferred cleanup safe on both success and early exit.
const executionHelpers = `
func finishRows(p **sql.Rows) error {
	rows := *p
	if rows == nil {
		return nil
	}
	*p = nil
	err := rows.Err()
	closeErr := rows.Close()
	if err != nil {
		return err
	}
	return closeErr
}

func (c *Client) execRowsAffected(ctx context.Context, op, q string, args []any) (int64, error) {
	result, err := c.executor.ExecContext(ctx, q, args...)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", op, c.dbError(err))
	}
	n, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("%s rows affected: %w", op, c.dbError(err))
	}
	return n, nil
}

func (c *Client) queryCount(ctx context.Context, op, q string, args []any) (int64, error) {
	var count int64
	if err := c.executor.QueryRowContext(ctx, q, args...).Scan(&count); err != nil {
		return 0, fmt.Errorf("%s: %w", op, c.dbError(err))
	}
	return count, nil
}
`

// SQLite rejects ON CONFLICT after DEFAULT VALUES. Supplying NULL for the
// hidden rowid lets SQLite fill every user column and enforce the exact target.
const sqliteDefaultInsert = `
func sqliteDefaultInsert(table, rowID, suffix string, ignore bool) (string, error) {
	if !ignore {
		return "INSERT INTO " + table + " DEFAULT VALUES" + suffix, nil
	}
	if rowID == "" {
		return "", fmt.Errorf("SQLite default insert with ON CONFLICT requires an accessible rowid")
	}
	return "INSERT INTO " + table + " (" + rowID + ") VALUES (NULL)" + suffix, nil
}
`

const bulkValues = sqliteDefaultInsert + `
func (c *Client) sqliteInsertPrefix(table string, cols []string, mask uint64) (string, int) {
	var pb strings.Builder
	pb.WriteString("INSERT INTO ")
	pb.WriteString(table)
	pb.WriteString(" (")
	active := 0
	for i, col := range cols {
		if mask&(1<<uint(i)) == 0 {
			continue
		}
		if active > 0 {
			pb.WriteString(", ")
		}
		pb.WriteString(col)
		active++
	}
	pb.WriteString(") VALUES ")
	return pb.String(), active
}

func appendSQLiteVal(qb *strings.Builder, args []any, first bool, v any) ([]any, bool) {
	if !first {
		qb.WriteString(", ")
	}
	qb.WriteByte('?')
	return append(args, v), false
}

func (c *Client) appendBulkVal(qb *strings.Builder, comma bool, argIdx int, args []any, v any) (int, []any) {
	argIdx++
	if c.dialect == "postgresql" {
		var buf [16]byte
		i := len(buf)
		for n := argIdx; n > 0; n /= 10 {
			i--
			buf[i] = byte('0' + n%10)
		}
		i--
		buf[i] = '$'
		if comma {
			i -= 2
			buf[i], buf[i+1] = ',', ' '
		}
		qb.Write(buf[i:])
		return argIdx, append(args, v)
	}
	if comma {
		qb.WriteString(", ?")
	} else {
		qb.WriteByte('?')
	}
	return argIdx, append(args, v)
}
`

const bulkUpdatedTime = `
func resolveUpdatedAtAny(p *time.Time, cached *any) any {
	if p != nil {
		return *p
	}
	if *cached == nil {
		*cached = time.Now().UTC()
	}
	return *cached
}
`

const bulkKeyClock = `
// Each key column has its own clock for one execution, across all batches.
// Wait for the next representable timestamp instead of writing future times.
func bulkKeyTime(ctx context.Context, step time.Duration) func(*time.Time) any {
	var last time.Time
	return func(p *time.Time) any {
		if p != nil {
			return *p
		}
		now := time.Now().UTC().Truncate(step)
		for !now.After(last) {
			select {
			case <-ctx.Done():
				// ExecContext or QueryContext will return the cancellation.
				return nil
			case <-time.After(time.Until(last.Add(step))):
				now = time.Now().UTC().Truncate(step)
			}
		}
		last = now
		return now
	}
}
`

const bulkSuffix = `
func (c *Client) bulkInsertSuffix(firstQuotedCol string, conflictDoNothing bool, conflictColumns, returningColumns []string) string {
	if !conflictDoNothing && len(returningColumns) == 0 {
		return ""
	}
	var b strings.Builder
	if conflictDoNothing {
		switch c.dialect {
		case "mysql":
			if firstQuotedCol != "" {
				b.WriteString(" ON DUPLICATE KEY UPDATE ")
				b.WriteString(firstQuotedCol)
				b.WriteString(" = ")
				b.WriteString(firstQuotedCol)
			}
		default:
			b.WriteString(" ON CONFLICT")
			if len(conflictColumns) > 0 {
				b.WriteString(" (")
				for i, field := range conflictColumns {
					if i > 0 {
						b.WriteString(", ")
					}
					b.WriteString(c.quoteIdentifier(field))
				}
				b.WriteByte(')')
			}
			b.WriteString(" DO NOTHING")
		}
	}
	if len(returningColumns) > 0 {
		b.WriteString(" RETURNING ")
		for i, field := range returningColumns {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(c.quoteIdentifier(field))
		}
	}
	return b.String()
}
`

const predicateHelpers = `
func (c *Client) appendLeafCondition(b *strings.Builder, field, rawField, operator string, value any, encode func(*Client, string, any) any, argIdx *int, args *[]any) error {
	switch operator {
	case "=", "!=", "<>", "<", "<=", ">", ">=":
		b.WriteString(field)
		b.WriteByte(' ')
		b.WriteString(operator)
		b.WriteByte(' ')
		*argIdx++
		encoded := value
		if encode != nil {
			encoded = encode(c, rawField, value)
		} else {
			encoded = driverArg(value)
		}
		if _, isList := encoded.(listValue); isList && c.dialect == "mysql" {
			b.WriteString("CAST(")
			c.appendPlaceholder(b, *argIdx)
			b.WriteString(" AS JSON)")
		} else {
			c.appendPlaceholder(b, *argIdx)
		}
		*args = append(*args, encoded)
		return nil
	case "CONTAINS", "STARTS_WITH", "ENDS_WITH":
		*argIdx++
		b.WriteString(field)
		b.WriteString(" LIKE ")
		c.appendPlaceholder(b, *argIdx)
		if c.dialect == "mysql" {
			b.WriteString(" ESCAPE X'5C'")
		} else {
			b.WriteString(" ESCAPE '\\'")
		}
		*args = append(*args, formatLikePattern(operator, value))
		return nil
	case "IS NULL", "IS NOT NULL":
		b.WriteString(field)
		b.WriteByte(' ')
		b.WriteString(operator)
		return nil
	case "IN", "NOT IN":
		vals, ok := value.([]any)
		if !ok {
			return fmt.Errorf("where operator %s expects []any, got %T", operator, value)
		}
		if len(vals) == 0 {
			if operator == "IN" {
				b.WriteString("1 = 0")
			} else {
				b.WriteString("1 = 1")
			}
			return nil
		}
		// An initial run of int64 arguments already has the driver representation.
		reuse := len(*args) == 0
		if reuse {
			for _, v := range vals {
				if _, ok := v.(int64); !ok {
					reuse = false
					break
				}
			}
		}
		if reuse {
			*args = vals[:len(vals):len(vals)]
		} else if cap(*args)-len(*args) < len(vals) {
			grown := make([]any, len(*args), len(*args)+len(vals))
			copy(grown, *args)
			*args = grown
		}
		width := 3
		if c.dialect == "postgresql" {
			for n := *argIdx + len(vals); n > 0; n /= 10 {
				width++
			}
		}
		b.Grow(len(field) + len(operator) + len(vals)*width + 4)
		b.WriteString(field)
		b.WriteByte(' ')
		b.WriteString(operator)
		b.WriteString(" (")
		for i, v := range vals {
			if i > 0 {
				b.WriteString(", ")
			}
			*argIdx++
			if reuse {
				c.appendPlaceholder(b, *argIdx)
				continue
			}
			encoded := v
			if encode != nil {
				encoded = encode(c, rawField, v)
			} else {
				encoded = driverArg(v)
			}
			if _, isList := encoded.(listValue); isList && c.dialect == "mysql" {
				b.WriteString("CAST(")
				c.appendPlaceholder(b, *argIdx)
				b.WriteString(" AS JSON)")
			} else {
				c.appendPlaceholder(b, *argIdx)
			}
			*args = append(*args, encoded)
		}
		b.WriteByte(')')
		return nil
	default:
		return fmt.Errorf("unsupported where operator %q", operator)
	}
}
`

const aggregateHelpers = `
func appendAggregates[T ~struct{ Fn, Field string }](qb *strings.Builder, c *Client, opts []T, quote func(*Client, string) (string, error)) ([]string, []string, error) {
	n := len(opts)
	meta := make([]string, 2*n)
	fns, fields := meta[:n:n], meta[n:]
	for i, option := range opts {
		opt := struct{ Fn, Field string }(option)
		fn, err := validAggregateFn(opt.Fn)
		if err != nil {
			return nil, nil, err
		}
		field, err := quote(c, opt.Field)
		if err != nil {
			return nil, nil, err
		}
		fns[i], fields[i] = fn, opt.Field
		appendAggExpr(qb, fn, field)
	}
	return fns, fields, nil
}
` + aggregateScans

const aggregateScans = `
func validAggregateFn(fn string) (string, error) {
	upper := strings.ToUpper(fn)
	switch upper {
	case "AVG", "SUM", "MIN", "MAX":
		return upper, nil
	}
	return "", fmt.Errorf("invalid aggregate function %q", fn)
}

func newAggregateDest(fn string) any {
	if fn == "AVG" || fn == "SUM" {
		return new(sql.NullFloat64)
	}
	return new(any)
}

func aggregateValue(v any, field string, binary []string) any {
	if b, ok := v.([]byte); ok && !slices.Contains(binary, field) {
		return string(b)
	}
	return v
}

func storeAggregate(fn, field string, dest any, binary []string, avg, sum map[string]*float64, minVals, maxVals map[string]any) {
	switch fn {
	case "AVG", "SUM":
		v := dest.(*sql.NullFloat64)
		if !v.Valid {
			return
		}
		f := v.Float64
		if fn == "AVG" {
			avg[field] = &f
		} else {
			sum[field] = &f
		}
	default:
		v := *dest.(*any)
		if v == nil {
			return
		}
		v = aggregateValue(v, field, binary)
		if fn == "MIN" {
			minVals[field] = v
		} else {
			maxVals[field] = v
		}
	}
}
`

const scanAggregateHelper = `
func (c *Client) scanAggregate(ctx context.Context, op, q string, args []any, fns, aggFields, binary []string) (int64, map[string]*float64, map[string]*float64, map[string]any, map[string]any, error) {
	var count int64
	avg := make(map[string]*float64)
	sum := make(map[string]*float64)
	minVals := make(map[string]any)
	maxVals := make(map[string]any)
	scanDest := make([]any, 0, 1+len(fns))
	scanDest = append(scanDest, &count)
	for _, fn := range fns {
		scanDest = append(scanDest, newAggregateDest(fn))
	}
	if err := c.executor.QueryRowContext(ctx, q, args...).Scan(scanDest...); err != nil {
		return 0, nil, nil, nil, nil, fmt.Errorf("%s: %w", op, c.dbError(err))
	}
	for i, field := range aggFields {
		storeAggregate(fns[i], field, scanDest[i+1], binary, avg, sum, minVals, maxVals)
	}
	return count, avg, sum, minVals, maxVals, nil
}
`

// Reuse the exact quoted projection in GROUP BY without a slice or join.
const groupCountHelpers = `
func appendGroupFields(qb *strings.Builder, c *Client, fields []string, quote func(*Client, string) (string, error)) (string, error) {
	if len(fields) == 0 {
		return "", fmt.Errorf("GroupBy requires at least one field")
	}
	qb.Grow(32)
	qb.WriteString("SELECT ")
	start := qb.Len()
	for i, field := range fields {
		quoted, err := quote(c, field)
		if err != nil {
			return "", err
		}
		if i > 0 {
			qb.WriteString(", ")
		}
		qb.WriteString(quoted)
	}
	projection := qb.String()[start:]
	qb.WriteString(", COUNT(*)")
	return projection, nil
}

func scanGroupCounts[W predicateType](ctx context.Context, c *Client, table string, fields []string, wheres []W, dest []any, visit func(int64) error, quote func(*Client, string) (string, error), encode func(*Client, string, any) any) (err error) {
	if len(fields) == 0 || len(fields) != len(dest) || visit == nil {
		return fmt.Errorf("ScanGroupCounts requires a destination per group field and a callback")
	}
	for _, d := range dest {
		if v := reflect.ValueOf(d); v.Kind() != reflect.Pointer || v.IsNil() {
			return fmt.Errorf("ScanGroupCounts requires non-nil destination pointers")
		}
	}
	var qb strings.Builder
	projection, err := appendGroupFields(&qb, c, fields, quote)
	if err != nil {
		return err
	}
	writePair(&qb, " FROM ", table)
	var args []any
	var idx int
	if err := appendWheres(&qb, c, " WHERE ", wheres, &idx, &args, quote, encode); err != nil {
		return err
	}
	writePair(&qb, " GROUP BY ", projection)
	rows, err := c.executor.QueryContext(ctx, qb.String(), args...)
	if err != nil {
		return c.dbError(err)
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil {
			err = errors.Join(err, c.dbError(closeErr))
		}
	}()
	var count int64
	targets := append(slices.Clip(dest), &count)
	for rows.Next() {
		if err := rows.Scan(targets...); err != nil {
			return c.dbError(err)
		}
		if err := visit(count); err != nil {
			return err
		}
	}
	return c.dbError(rows.Err())
}
`

// Each destination is *any, *int64 or *sql.NullFloat64. A successful Scan
// replaces all values, including NULLs, before the group is consumed.
const groupHelpers = groupCountHelpers + `
func (c *Client) scanGroupBy(ctx context.Context, op, q string, args []any, fields, fns, aggFields, binary []string, onRow func(map[string]any, int64, map[string]*float64, map[string]*float64, map[string]any, map[string]any)) error {
	rows, err := c.executor.QueryContext(ctx, q, args...)
	if err != nil {
		return fmt.Errorf("%s: %w", op, c.dbError(err))
	}
	defer finishRows(&rows)
	groupVals := make([]any, len(fields))
	aggDest := make([]any, len(fns))
	scanDest := make([]any, 0, len(fields)+1+len(fns))
	for i := range fields {
		scanDest = append(scanDest, &groupVals[i])
	}
	var count int64
	scanDest = append(scanDest, &count)
	for i, fn := range fns {
		aggDest[i] = newAggregateDest(fn)
		scanDest = append(scanDest, aggDest[i])
	}
	for rows.Next() {
		if err := rows.Scan(scanDest...); err != nil {
			return fmt.Errorf("%s scan: %w", op, c.dbError(err))
		}
		group := make(map[string]any, len(fields))
		avg := make(map[string]*float64)
		sum := make(map[string]*float64)
		minVals := make(map[string]any)
		maxVals := make(map[string]any)
		for i, f := range fields {
			group[f] = aggregateValue(groupVals[i], f, binary)
		}
		for i, field := range aggFields {
			storeAggregate(fns[i], field, aggDest[i], binary, avg, sum, minVals, maxVals)
		}
		onRow(group, count, avg, sum, minVals, maxVals)
	}
	if err := finishRows(&rows); err != nil {
		return fmt.Errorf("%s: %w", op, c.dbError(err))
	}
	return nil
}
`

// listValue encodes a scalar list argument: a 1-D PostgreSQL array literal, or
// a JSON array on MySQL/SQLite where lists are stored as JSON/TEXT.
const listValueType = `
type listValue struct {
	dialect string
	list    any
}
`

// listScanner scans a list column (PostgreSQL array text or a JSON array) into
// a pointer to a slice. NULL scans as a nil slice; NULL array elements become
// the element's zero value.
const listScanHelpers = `
type listScanner struct {
	dialect string
	dest    any
}

func unescapePGArrayElem(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for j := 0; j < len(s); j++ {
		if s[j] == '\\' && j+1 < len(s) {
			j++
		}
		b.WriteByte(s[j])
	}
	return b.String()
}

func pgArrayBody(text string) (string, error) {
	orig := text
	if strings.HasPrefix(text, "[") {
		if eq := strings.IndexByte(text, '='); eq >= 0 {
			text = text[eq+1:]
		}
	}
	if len(text) < 2 || text[0] != '{' || text[len(text)-1] != '}' {
		return "", fmt.Errorf("list scan: invalid array literal %q", orig)
	}
	return text[1 : len(text)-1], nil
}

func nextPGArrayElem(body string, i int, orig string) (elem string, isNull bool, next int, done bool, err error) {
	quoted := i < len(body) && body[i] == '"'
	if quoted {
		i++
		start, escaped := i, false
		for i < len(body) && body[i] != '"' {
			if body[i] == '\\' && i+1 < len(body) {
				escaped = true
				i += 2
				continue
			}
			i++
		}
		if i >= len(body) {
			return "", false, 0, true, fmt.Errorf("list scan: unterminated quoted element in %q", orig)
		}
		elem = body[start:i]
		if escaped {
			elem = unescapePGArrayElem(elem)
		}
		i++
	} else {
		start, escaped := i, false
		for i < len(body) && body[i] != ',' {
			switch body[i] {
			case '{', '}', '"':
				return "", false, 0, true, fmt.Errorf("list scan: only one-dimensional arrays are supported: %q", orig)
			case '\\':
				escaped = true
				if i+1 < len(body) {
					i++
				}
			}
			i++
		}
		elem = body[start:i]
		if escaped {
			elem = unescapePGArrayElem(elem)
		}
		elem = strings.TrimSpace(elem)
	}
	isNull = !quoted && strings.EqualFold(elem, "NULL")
	if i >= len(body) {
		return elem, isNull, i, true, nil
	}
	if body[i] != ',' {
		return "", false, 0, true, fmt.Errorf("list scan: unexpected %q in array literal %q", body[i], orig)
	}
	return elem, isNull, i + 1, false, nil
}

func pgArrayCapacity(body string) int {
	if len(body) > 256 && strings.ContainsAny(body, "\\\"") {
		body = body[:256]
	}
	return strings.Count(body, ",") + 1
}

func sliceDest(v any) (reflect.Value, error) {
	d := reflect.ValueOf(v)
	if d.Kind() != reflect.Pointer || d.Elem().Kind() != reflect.Slice {
		return reflect.Value{}, fmt.Errorf("list scan: destination must be a pointer to a slice, got %T", v)
	}
	return d.Elem(), nil
}

func (s listScanner) Scan(src any) error {
	if src == nil {
		list, err := sliceDest(s.dest)
		if err != nil {
			return err
		}
		list.Set(reflect.Zero(list.Type()))
		return nil
	}
	var text string
	var raw []byte
	switch x := src.(type) {
	case string:
		text = x
	case []byte:
		raw = x
		text = string(x)
	default:
		return fmt.Errorf("list scan: unsupported source type %T", src)
	}
	if handled, err := scanListFast(s.dialect, s.dest, text); handled {
		return err
	}
	if s.dialect != "postgresql" {
		list, err := sliceDest(s.dest)
		if err != nil {
			return err
		}
		if raw == nil {
			raw = []byte(text)
		}
		out := reflect.New(list.Type())
		if err := json.Unmarshal(raw, out.Interface()); err != nil {
			return fmt.Errorf("list scan: %w", err)
		}
		list.Set(out.Elem())
		return nil
	}
	list, err := sliceDest(s.dest)
	if err != nil {
		return err
	}
	body, err := pgArrayBody(text)
	if err != nil {
		return err
	}
	if body == "" {
		list.Set(reflect.MakeSlice(list.Type(), 0, 0))
		return nil
	}
	out := reflect.MakeSlice(list.Type(), 0, pgArrayCapacity(body))
	elemType := list.Type().Elem()
	for i := 0; ; {
		elem, isNull, next, done, err := nextPGArrayElem(body, i, text)
		if err != nil {
			return err
		}
		v := reflect.New(elemType).Elem()
		if !isNull {
			if err := setPGArrayElement(v, elem); err != nil {
				return err
			}
		}
		out = reflect.Append(out, v)
		if done {
			list.Set(out)
			return nil
		}
		i = next
	}
}
`

const listScanFastStub = `
func scanListFast(string, any, string) (bool, error) { return false, nil }
`

const listScanFastHelpers = `
func scanPGSlice[T any](dest *[]T, text string, parse func(string) (T, error)) error {
	body, err := pgArrayBody(text)
	if err != nil {
		return err
	}
	if body == "" {
		*dest = make([]T, 0)
		return nil
	}
	out := make([]T, 0, pgArrayCapacity(body))
	for i := 0; ; {
		elem, isNull, next, done, err := nextPGArrayElem(body, i, text)
		if err != nil {
			return err
		}
		var zero T
		if isNull {
			out = append(out, zero)
		} else {
			v, err := parse(elem)
			if err != nil {
				return fmt.Errorf("list scan: %w", err)
			}
			out = append(out, v)
		}
		if done {
			*dest = out
			return nil
		}
		i = next
	}
}

func scanPGIntSlice[T ~int | ~int16 | ~int32 | ~int64](dest *[]T, text string, bits int) error {
	return scanPGSlice(dest, text, func(elem string) (T, error) {
		n, err := strconv.ParseInt(elem, 10, bits)
		return T(n), err
	})
}

func isJSONSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\r' || c == '\n'
}

func trimJSONSpace(s string) string {
	for len(s) != 0 && isJSONSpace(s[0]) {
		s = s[1:]
	}
	for len(s) != 0 && isJSONSpace(s[len(s)-1]) {
		s = s[:len(s)-1]
	}
	return s
}

func scanJSONSlice[T any](dest *[]T, text string, quoted bool, parse func(string) (T, bool)) bool {
	s := trimJSONSpace(text)
	if len(s) < 2 || s[0] != '[' || s[len(s)-1] != ']' {
		return false
	}
	body := trimJSONSpace(s[1 : len(s)-1])
	if body == "" {
		*dest = make([]T, 0)
		return true
	}
	out := make([]T, 0, pgArrayCapacity(body))
	for i := 0; ; {
		for i < len(body) && isJSONSpace(body[i]) {
			i++
		}
		var zero T
		if strings.HasPrefix(body[i:], "null") {
			out = append(out, zero)
			i += 4
		} else if quoted {
			if i >= len(body) || body[i] != '"' {
				return false
			}
			i++
			start := i
			for i < len(body) && body[i] != '"' {
				c := body[i]
				if c >= 0x20 && c < utf8.RuneSelf && c != '\\' {
					i++
					continue
				}
				if c < utf8.RuneSelf {
					return false
				}
				_, size := utf8.DecodeRuneInString(body[i:])
				if size == 1 {
					return false // Let encoding/json replace invalid UTF-8.
				}
				i += size
			}
			if i >= len(body) {
				return false
			}
			// Bound how much unrelated text a retained tag can pin.
			token := body[start:i]
			if len(text) > 4096 && len(token) < len(text)/4 {
				token = strings.Clone(token)
			}
			v, _ := parse(token)
			out = append(out, v)
			i++
		} else {
			start := i
			for i < len(body) && body[i] != ',' && !isJSONSpace(body[i]) {
				i++
			}
			if i == start {
				return false
			}
			v, ok := parse(body[start:i])
			if !ok {
				return false
			}
			out = append(out, v)
		}
		for i < len(body) && isJSONSpace(body[i]) {
			i++
		}
		if i >= len(body) {
			*dest = out
			return true
		}
		if body[i] != ',' {
			return false
		}
		i++
	}
}

// ParseInt and ParseFloat accept a leading plus and redundant leading zeros.
func jsonNumberStart(tok string) bool {
	s := strings.TrimPrefix(tok, "-")
	return len(s) > 0 && s[0]-'0' <= 9 && (s[0] != '0' || len(s) == 1 || s[1]-'0' > 9)
}

func parseJSONFloat(tok string) (float64, bool) {
	if !jsonNumberStart(tok) {
		return 0, false
	}
	// Only allow decimal syntax. ParseFloat checks signs, exponents and range.
	for i := 1; i < len(tok); i++ {
		c := tok[i]
		if c-'0' <= 9 || c == 'e' || c == 'E' || c == '+' || c == '-' {
			continue
		}
		if c != '.' || i+1 == len(tok) || tok[i+1]-'0' > 9 {
			return 0, false
		}
	}
	f, err := strconv.ParseFloat(tok, 64)
	return f, err == nil
}

func scanJSONIntSlice[T ~int | ~int16 | ~int32 | ~int64](dest *[]T, text string, bits int) bool {
	return scanJSONSlice(dest, text, false, func(tok string) (T, bool) {
		if !jsonNumberStart(tok) {
			return 0, false
		}
		n, err := strconv.ParseInt(tok, 10, bits)
		return T(n), err == nil
	})
}

func scanListFast(dialect string, dest any, text string) (bool, error) {
	if dialect != "postgresql" {
		switch d := dest.(type) {
		case *[]string:
			return scanJSONSlice(d, text, true, func(tok string) (string, bool) { return tok, true }), nil
		case *[]int:
			return scanJSONIntSlice(d, text, strconv.IntSize), nil
		case *[]int64:
			return scanJSONIntSlice(d, text, 64), nil
		case *[]int32:
			return scanJSONIntSlice(d, text, 32), nil
		case *[]int16:
			return scanJSONIntSlice(d, text, 16), nil
		case *[]float64:
			return scanJSONSlice(d, text, false, parseJSONFloat), nil
		case *[]bool:
			return scanJSONSlice(d, text, false, func(tok string) (bool, bool) {
				return tok == "true", tok == "true" || tok == "false"
			}), nil
		}
		return false, nil
	}
	switch d := dest.(type) {
	case *[]string:
		return true, scanPGSlice(d, text, func(elem string) (string, error) { return elem, nil })
	case *[]int:
		return true, scanPGIntSlice(d, text, strconv.IntSize)
	case *[]int64:
		return true, scanPGIntSlice(d, text, 64)
	case *[]int32:
		return true, scanPGIntSlice(d, text, 32)
	case *[]int16:
		return true, scanPGIntSlice(d, text, 16)
	case *[]float64:
		return true, scanPGSlice(d, text, func(elem string) (float64, error) { return strconv.ParseFloat(elem, 64) })
	case *[]bool:
		return true, scanPGSlice(d, text, func(elem string) (bool, error) {
			switch strings.ToLower(elem) {
			case "t", "true":
				return true, nil
			case "f", "false":
				return false, nil
			default:
				return false, fmt.Errorf("invalid boolean %q", elem)
			}
		})
	}
	return false, nil
}
`

const timeHelpers = `
type timeScanner struct{ dest *time.Time }

func (s timeScanner) Scan(src any) error {
	if src == nil {
		return fmt.Errorf("time scan: converting NULL to time.Time is unsupported")
	}
	t, err := parseScannedTime(src)
	if err != nil {
		return err
	}
	*s.dest = t
	return nil
}

type optTimeScanner struct{ dest **time.Time }

func (s optTimeScanner) Scan(src any) error {
	if src == nil {
		*s.dest = nil
		return nil
	}
	t, err := parseScannedTime(src)
	if err != nil {
		return err
	}
	*s.dest = &t
	return nil
}

var scannedTimeLayouts = []string{
	"2006-01-02 15:04:05.999999999Z07:00",
	"2006-01-02T15:04:05.999999999Z07:00",
	"2006-01-02 15:04:05.999999999 -0700 MST",
	"2006-01-02 15:04:05.999999999Z07",
	"2006-01-02T15:04:05.999999999Z07",
	"2006-01-02 15:04:05.999999999",
	"2006-01-02T15:04:05.999999999",
	"2006-01-02 15:04",
	"2006-01-02T15:04",
	"2006-01-02",
}

func dec2(a, b byte) int {
	x, y := a-'0', b-'0'
	if x > 9 || y > 9 {
		return -1
	}
	return int(x)*10 + int(y)
}

func parseWallTime[S ~string | ~[]byte](s S) (time.Time, bool) {
	n := len(s)
	if n < 19 || n > 29 || (s[10] != ' ' && s[10] != 'T') || s[4] != '-' || s[7] != '-' || s[13] != ':' || s[16] != ':' {
		return time.Time{}, false
	}
	y1, y2, mon, day := dec2(s[0], s[1]), dec2(s[2], s[3]), dec2(s[5], s[6]), dec2(s[8], s[9])
	hr, mn, sc := dec2(s[11], s[12]), dec2(s[14], s[15]), dec2(s[17], s[18])
	if y1 < 0 || y2 < 0 || mon < 1 || mon > 12 || day < 1 || day > 31 || hr < 0 || hr > 23 || mn < 0 || mn > 59 || sc < 0 || sc > 59 {
		return time.Time{}, false
	}
	nsec := 0
	if n > 19 {
		if s[19] != '.' || n == 20 {
			return time.Time{}, false
		}
		for i, scale := 20, 100000000; i < n; i, scale = i+1, scale/10 {
			d := s[i] - '0'
			if d > 9 {
				return time.Time{}, false
			}
			nsec += int(d) * scale
		}
	}
	t := time.Date(y1*100+y2, time.Month(mon), day, hr, mn, sc, nsec, time.UTC)
	if day > 28 && (int(t.Month()) != mon || t.Day() != day) {
		return time.Time{}, false
	}
	return t, true
}

func parseScannedTime(src any) (time.Time, error) {
	var text string
	switch x := src.(type) {
	case time.Time:
		return x, nil
	case string:
		if t, ok := parseWallTime(x); ok {
			return t, nil
		}
		text = x
	case []byte:
		if t, ok := parseWallTime(x); ok {
			return t, nil
		}
		text = string(x)
	case int64:
		return time.Unix(x, 0).UTC(), nil
	default:
		return time.Time{}, fmt.Errorf("time scan: unsupported source type %T", src)
	}
	text = strings.TrimSpace(text)
	if t, ok := parseWallTime(text); ok {
		return t, nil
	}
	for _, layout := range scannedTimeLayouts {
		if t, err := time.Parse(layout, text); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("time scan: invalid timestamp %q", text)
}
`

const arrayElementHelper = `
func setPGArrayElement(dst reflect.Value, text string) error {
	switch p := dst.Addr().Interface().(type) {
	case *time.Time:
		t, err := parseScannedTime(text)
		if err != nil {
			return fmt.Errorf("list scan: invalid timestamp %q", text)
		}
		*p = t
		return nil
	case *json.RawMessage:
		*p = json.RawMessage(text)
		return nil
	case *[]byte:
		if !strings.HasPrefix(text, "\\x") {
			return fmt.Errorf("list scan: invalid bytea element %q", text)
		}
		data, err := hex.DecodeString(text[2:])
		if err != nil {
			return fmt.Errorf("list scan: %w", err)
		}
		*p = data
		return nil
	}
	switch dst.Kind() {
	case reflect.String:
		dst.SetString(text)
	case reflect.Bool:
		switch strings.ToLower(text) {
		case "t", "true":
			dst.SetBool(true)
		case "f", "false":
			dst.SetBool(false)
		default:
			return fmt.Errorf("list scan: invalid boolean %q", text)
		}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		n, err := strconv.ParseInt(text, 10, dst.Type().Bits())
		if err != nil {
			return fmt.Errorf("list scan: %w", err)
		}
		dst.SetInt(n)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		n, err := strconv.ParseUint(text, 10, dst.Type().Bits())
		if err != nil {
			return fmt.Errorf("list scan: %w", err)
		}
		dst.SetUint(n)
	case reflect.Float32, reflect.Float64:
		f, err := strconv.ParseFloat(text, dst.Type().Bits())
		if err != nil {
			return fmt.Errorf("list scan: %w", err)
		}
		dst.SetFloat(f)
	default:
		return fmt.Errorf("list scan: unsupported element type %s", dst.Type())
	}
	return nil
}
`

// Rows.Scan into *any copies driver-owned []byte, so each map can retain its
// binary values even though the scan destinations are reused across rows.
const mapScanHelper = `
func scanRowsToMaps(rows *sql.Rows) ([]map[string]any, error) {
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	results := []map[string]any{}
	var types []*sql.ColumnType
	values := make([]any, len(cols))
	dest := make([]any, len(cols))
	for i := range values {
		dest[i] = &values[i]
	}
	for rows.Next() {
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		row := make(map[string]any, len(cols))
		for i, col := range cols {
			row[col] = values[i]
			if b, ok := values[i].([]byte); ok {
				if types == nil {
					types, err = rows.ColumnTypes()
					if err != nil {
						return nil, err
					}
				}
				switch strings.ToUpper(types[i].DatabaseTypeName()) {
				case "", "BYTEA", "BINARY", "VARBINARY", "BLOB", "TINYBLOB", "MEDIUMBLOB", "LONGBLOB":
				default:
					row[col] = string(b)
				}
			}
		}
		results = append(results, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return results, nil
}
`

const rawHelpers = `
var rawStructCache sync.Map

type rawFieldInfo struct {
	index  int
	isList bool
}

func rawStructFields(typ reflect.Type) map[string]rawFieldInfo {
	if cached, ok := rawStructCache.Load(typ); ok {
		return cached.(map[string]rawFieldInfo)
	}
	fields := make(map[string]rawFieldInfo, typ.NumField()*2)
	for i := 0; i < typ.NumField(); i++ {
		field := typ.Field(i)
		if field.PkgPath != "" {
			continue
		}
		dbName, _, _ := strings.Cut(field.Tag.Get("db"), ",")
		if dbName == "-" {
			continue
		}
		ft := field.Type
		info := rawFieldInfo{
			index:  i,
			isList: ft.Kind() == reflect.Slice && ft.Elem().Kind() != reflect.Uint8,
		}
		if dbName != "" {
			fields[dbName] = info
		}
		fields[field.Name] = info
	}
	rawStructCache.Store(typ, fields)
	return fields
}

func scanRowsToStructs[T any](rows *sql.Rows, dialect string) ([]T, error) {
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}

	var zero T
	typ := reflect.TypeOf(zero)
	if typ == nil {
		return nil, fmt.Errorf("Raw: destination type must be a struct, got <nil>")
	}
	if typ.Kind() != reflect.Struct {
		return nil, fmt.Errorf("Raw: destination type must be a struct, got %s", typ.Kind())
	}

	fieldByColumn := rawStructFields(typ)
	results := []T{}
	dest := make([]any, len(cols))
	var item *T
	var discard any
	var fresh bool
	for rows.Next() {
		if item == nil || fresh {
			item = new(T)
			value := reflect.ValueOf(item).Elem()
			for i, col := range cols {
				info, ok := fieldByColumn[col]
				if !ok {
					dest[i] = &discard
					continue
				}
				ptr := value.Field(info.index).Addr().Interface()
				switch p := ptr.(type) {
				case *time.Time:
					dest[i] = timeScanner{p}
				case **time.Time:
					dest[i] = optTimeScanner{p}
				case **string:
					dest[i] = optStringScanner{p}
				case sql.Scanner:
					// Scanners can retain their own storage.
					fresh = true
					dest[i] = p
				default:
					if info.isList {
						dest[i] = listScanner{dialect, ptr}
					} else {
						dest[i] = ptr
					}
				}
			}
		} else {
			*item = zero
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		results = append(results, *item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return results, nil
}
`

const likeHelper = `
func formatLikePattern(operator string, value any) string {
	s, ok := value.(string)
	if !ok {
		s = fmt.Sprint(value)
	}
	var b strings.Builder
	b.Grow(len(s) + 6)
	if operator != "STARTS_WITH" {
		b.WriteByte('%')
	}
	start := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '\\' || c == '%' || c == '_' {
			if i > start {
				b.WriteString(s[start:i])
			}
			b.WriteByte('\\')
			b.WriteByte(c)
			start = i + 1
		}
	}
	if start < len(s) {
		b.WriteString(s[start:])
	}
	if operator != "ENDS_WITH" {
		b.WriteByte('%')
	}
	return b.String()
}
`

const rawMethods = `
// Raw executes a custom SELECT query and scans rows into T using db tags.
func Raw[T any](ctx context.Context, c *Client, query string, args ...any) ([]T, error) {
	rows, err := c.executor.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, c.dbError(err)
	}
	defer finishRows(&rows)
	results, err := scanRowsToStructs[T](rows, c.dialect)
	if err != nil {
		return nil, c.dbError(err)
	}
	if err := finishRows(&rows); err != nil {
		return nil, c.dbError(err)
	}
	return results, nil
}

// RawRows executes a custom SELECT query and returns row maps keyed by column name.
func (c *Client) RawRows(ctx context.Context, query string, args ...any) ([]map[string]any, error) {
	rows, err := c.executor.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, c.dbError(err)
	}
	defer finishRows(&rows)
	results, err := scanRowsToMaps(rows)
	if err != nil {
		return nil, c.dbError(err)
	}
	if err := finishRows(&rows); err != nil {
		return nil, c.dbError(err)
	}
	return results, nil
}

// RawExec executes custom SQL and returns affected rows.
func (c *Client) RawExec(ctx context.Context, query string, args ...any) (int64, error) {
	result, err := c.executor.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, c.dbError(err)
	}
	n, err := result.RowsAffected()
	return n, c.dbError(err)
}
`

// emitClient directly emits gofmt-formatted client/client.go.
func emitClient(metas []*modelMeta, includes map[string][]includeSpec, baseImport, dialect string, p generationPlan) []byte {
	hasModels := len(metas) > 0

	est := 4096
	if hasModels {
		est = 48000
		if !p.split {
			for _, mm := range metas {
				est += 42000 + len(mm.fields)*450 + len(includes[mm.model.Name])*1200
			}
		}
	}
	w := newCodeWriter(est)

	w.line("// Code generated by GCORM. DO NOT EDIT.")
	w.line("package client")
	w.line("")
	w.line("import (")
	w.line("\t\"context\"")
	if p.cuid {
		w.line("\tcryptorand \"crypto/rand\"")
	}
	w.line("\t\"database/sql\"")
	if hasModels {
		if p.lists {
			w.line("\t\"database/sql/driver\"")
		}
		if p.cuid {
			w.line("\t\"encoding/binary\"")
		}
		if p.scanLists() {
			w.line("\t\"encoding/hex\"")
		}
		if p.scanLists() || p.targets != nil {
			w.line("\t\"encoding/json\"")
		}
		if !p.split || p.Upsert || p.GroupBy || p.targets != nil {
			w.line("\t\"errors\"")
		}
	}
	w.line("\t\"fmt\"")
	if hasModels {
		if p.variableBulk {
			w.line("\t\"math/bits\"")
		}
		if p.cuid {
			w.line("\t\"os\"")
		}
		w.line("\t\"reflect\"")
		if !p.split || p.Upsert || p.wide || p.targets != nil || p.GroupBy {
			w.line("\t\"slices\"")
		}
		w.line("\t\"strconv\"")
		w.line("\t\"strings\"")
		if p.Raw || p.cuid {
			w.line("\t\"sync\"")
		}
	}
	w.line("\t\"sync/atomic\"")
	if hasModels {
		w.line("\t\"time\"")
		if p.lists || p.targets != nil {
			w.line("\t\"unicode/utf8\"")
		}
		if p.typedInt64In() {
			w.line("\t\"weak\"")
		}
		if !p.split || p.Upsert || p.Locking {
			w.line("")
		}
		if !p.split {
			w.str("\t\"")
			w.str(baseImport)
			w.line("/model\"")
		}
		if !p.split || p.Upsert || p.Locking {
			w.str("\t\"")
			w.str(baseImport)
			w.line("/query\"")
		}
	}
	w.line(")")

	if hasModels {
		w.line("")
		w.line("type querier interface {")
		w.line("\tExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)")
		w.line("\tQueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)")
		w.line("\tQueryRowContext(ctx context.Context, query string, args ...any) *sql.Row")
		w.line("}")
	}

	w.line("")
	w.line("// Client is the main entry point for database operations.")
	w.line("type Client struct {")
	maxClientField := 2 // "db", "tx"
	if hasModels {
		maxClientField = len("errorHandler")
		for _, mm := range metas {
			maxClientField = max(maxClientField, utf8.RuneCountInString(mm.model.Name))
		}
	}
	w.byte('\t')
	w.padded("db", maxClientField)
	w.line("*sql.DB")
	w.byte('\t')
	w.padded("tx", maxClientField)
	w.line("*clientTx")
	if hasModels {
		w.byte('\t')
		w.padded("executor", maxClientField)
		w.line("querier")
		w.byte('\t')
		w.padded("dialect", maxClientField)
		w.line("string")
		w.byte('\t')
		w.padded("sqliteLimit", maxClientField)
		w.line("int")
		w.byte('\t')
		w.padded("errorHandler", maxClientField)
		w.line("func(error) error")
		if p.typedInt64In() {
			w.byte('\t')
			w.padded("inArgs", maxClientField)
			w.line("*atomic.Pointer[int64Bindings]")
		}
		for _, mm := range metas {
			w.byte('\t')
			w.padded(mm.model.Name, maxClientField)
			w.str(mm.model.Name)
			w.line("Actions")
		}
	}
	w.line("}")

	w.line("")
	w.line("type clientTx struct {")
	w.line("\tsqlTx      *sql.Tx")
	w.line("\tsavepoints atomic.Int64")
	w.line("\topts       sql.TxOptions")
	w.line("}")

	w.line("")
	w.line("// New creates a new Client from a database connection.")
	if hasModels {
		w.line("func New(db *sql.DB, opts ...Option) *Client {")
		w.str("\tc := &Client{db: db, executor: db, dialect: ")
		w.quoted(dialect)
		w.line("}")
		w.line("\tfor _, opt := range opts {")
		w.line("\t\topt(c)")
		w.line("\t}")
		if p.typedInt64In() {
			w.str(initInt64Bindings)
		}
		for _, mm := range metas {
			w.str("\tc.")
			w.str(mm.model.Name)
			w.str(" = ")
			w.str(mm.model.Name)
			w.line("Actions{client: c}")
		}
		w.line("\treturn c")
		w.line("}")
		p.emitHelpers(&w, metas)
	} else {
		w.line("func New(db *sql.DB) *Client {")
		w.line("\tc := &Client{db: db}")
		w.line("\treturn c")
		w.line("}")
		w.line("")
		w.line("// Close closes the underlying database connection.")
		w.line("func (c *Client) Close() error {")
		w.line("\treturn c.db.Close()")
		w.line("}")
		w.line("")
		w.line("// DB returns the underlying *sql.DB.")
		w.line("func (c *Client) DB() *sql.DB {")
		w.line("\treturn c.db")
		w.line("}")
	}

	// Tx, TxWithOptions, withTx, savepointTx
	w.line("")
	w.line("// Tx commits on success and rolls back on error. Nested calls use savepoints.")
	w.line("func (c *Client) Tx(ctx context.Context, fn func(tx *Client) error) error {")
	w.line("\treturn c.TxWithOptions(ctx, nil, fn)")
	w.line("}")

	w.line("")
	w.line("// TxWithOptions rejects options that conflict with the enclosing transaction.")
	w.line("func (c *Client) TxWithOptions(ctx context.Context, opts *sql.TxOptions, fn func(tx *Client) error) error {")
	w.line("\tif c.tx != nil && opts != nil && (opts.ReadOnly != c.tx.opts.ReadOnly || opts.Isolation != sql.LevelDefault && opts.Isolation != c.tx.opts.Isolation) {")
	w.line("\t\treturn fmt.Errorf(\"a savepoint cannot change transaction options\")")
	w.line("\t}")
	w.line("\treturn c.runTx(ctx, opts, func(state *clientTx) error {")
	w.line("\t\treturn fn(c.withTx(state))")
	w.line("\t})")
	w.line("}")

	w.line("")
	w.line("func (c *Client) runTx(ctx context.Context, opts *sql.TxOptions, fn func(*clientTx) error) error {")
	w.line("\tif c.tx != nil {")
	w.line("\t\treturn c.savepointTx(ctx, fn)")
	w.line("\t}")
	w.line("\tsqlTx, err := c.db.BeginTx(ctx, opts)")
	w.line("\tif err != nil {")
	if hasModels {
		w.line("\t\treturn c.dbError(err)")
	} else {
		w.line("\t\treturn err")
	}
	w.line("\t}")
	w.line("\tstate := &clientTx{sqlTx: sqlTx}")
	w.line("\tif opts != nil {")
	w.line("\t\tstate.opts = *opts")
	w.line("\t}")
	w.line("\tcompleted := false")
	w.line("\tdefer func() {")
	w.line("\t\tif !completed {")
	w.line("\t\t\t_ = sqlTx.Rollback()")
	w.line("\t\t}")
	w.line("\t}()")
	w.line("\tif err := fn(state); err != nil {")
	w.line("\t\tcompleted = true")
	w.line("\t\t_ = sqlTx.Rollback()")
	w.line("\t\treturn err")
	w.line("\t}")
	w.line("\tcompleted = true")
	if hasModels {
		w.line("\treturn c.dbError(sqlTx.Commit())")
	} else {
		w.line("\treturn sqlTx.Commit()")
	}
	w.line("}")

	w.line("")
	w.line("func (c *Client) withTx(state *clientTx) *Client {")
	if hasModels {
		w.line("\ttxClient := new(Client)")
		w.line("\t*txClient = *c")
		w.line("\ttxClient.tx = state")
		w.line("\ttxClient.executor = c.observe(state.sqlTx)")
		for _, mm := range metas {
			w.str("\ttxClient.")
			w.str(mm.model.Name)
			w.str(" = ")
			w.str(mm.model.Name)
			w.line("Actions{client: txClient}")
		}
	} else {
		w.line("\ttxClient := &Client{db: c.db, tx: state}")
	}
	w.line("\treturn txClient")
	w.line("}")

	w.line("")
	w.line("func (c *Client) savepointTx(ctx context.Context, fn func(*clientTx) error) (err error) {")
	w.line("\tspID := c.tx.savepoints.Add(1)")
	w.line("\tname := fmt.Sprintf(\"gco_sp_%d\", spID)")
	exec := "c.tx.sqlTx"
	if hasModels {
		exec = "c.executor"
	}
	w.line("\tif _, err := " + exec + ".ExecContext(ctx, \"SAVEPOINT \"+name); err != nil {")
	if hasModels {
		w.line("\t\treturn c.dbError(err)")
	} else {
		w.line("\t\treturn err")
	}
	w.line("\t}")
	w.line("\tcleanupCtx := context.WithoutCancel(ctx)")
	w.line("\treleased := false")
	w.line("\tdefer func() {")
	w.line("\t\tif released {")
	w.line("\t\t\treturn")
	w.line("\t\t}")
	w.line("\t\t// A canceled or failed RELEASE must undo the nested writes too.")
	w.line("\t\tif _, rbErr := " + exec + ".ExecContext(cleanupCtx, \"ROLLBACK TO SAVEPOINT \"+name); rbErr != nil {")
	// Abort the outer transaction even during panic unwinding.
	w.line("\t\t\t_ = c.tx.sqlTx.Rollback()")
	w.line("\t\t\tif err != nil {")
	if hasModels {
		w.line("\t\t\t\terr = fmt.Errorf(\"%w (rollback to savepoint: %w)\", err, c.dbError(rbErr))")
	} else {
		w.line("\t\t\t\terr = fmt.Errorf(\"%w (rollback to savepoint: %w)\", err, rbErr)")
	}
	w.line("\t\t\t}")
	w.line("\t\t\treturn")
	w.line("\t\t}")
	w.line("\t\t_, _ = " + exec + ".ExecContext(cleanupCtx, \"RELEASE SAVEPOINT \"+name)")
	w.line("\t}()")
	w.line("\tif err := fn(c.tx); err != nil {")
	w.line("\t\treturn err")
	w.line("\t}")
	w.line("\tif _, err := " + exec + ".ExecContext(ctx, \"RELEASE SAVEPOINT \"+name); err != nil {")
	if hasModels {
		w.line("\t\treturn c.dbError(err)")
	} else {
		w.line("\t\treturn err")
	}
	w.line("\t}")
	w.line("\treleased = true")
	w.line("\treturn nil")
	w.line("}")

	if !p.split {
		for _, mm := range metas {
			emitClientModel(&w, mm, includes[mm.model.Name], p)
		}
	}

	return w.buf
}

func emitClientModel(w *codeWriter, mm *modelMeta, incSpecs []includeSpec, p generationPlan) {
	writableQuoteFn, encodeFn := emitModelSQL(w, mm, p)
	emitCreateBuilder(w, mm)
	if p.Bulk {
		emitBulkBuilder(w, mm)
	}
	emitQueryBuilder(w, mm, p, len(incSpecs) > 0)
	emitMutationBuilders(w, mm)
	emitModelReads(w, mm, p, len(incSpecs) > 0)
	if len(incSpecs) > 0 {
		emitIncludes(w, mm, incSpecs)
	}
	if p.targets[mm.model.Name] {
		emitRelationSource(w, mm, incSpecs)
	}
	emitModelLookups(w, mm, len(incSpecs) > 0)
	emitModelWrites(w, mm, p, writableQuoteFn, encodeFn)
	if p.Upsert {
		emitUpsert(w, mm, writableQuoteFn, encodeFn)
	}
	emitDeleteAndCount(w, mm, encodeFn)
	if p.Aggregate {
		emitAggregate(w, mm)
	}
	if p.GroupBy {
		emitGroupBy(w, mm, encodeFn)
	}
}

func emitModelSQL(w *codeWriter, mm *modelMeta, p generationPlan) (string, string) {
	name := mm.model.Name
	hasLists := len(mm.listFields) > 0

	// quoted<Model>Table
	w.str("\nfunc quoted")
	w.str(name)
	w.line("Table(c *Client) string {")
	if mm.model.Schema != "" {
		w.str("\treturn c.pickDialect(")
		w.str(mm.pgTableQuoted)
		w.str(", ")
		w.str(mm.myTableQuoted)
		w.str(", ")
		w.str(mm.sqliteTableQuoted)
		w.line(")")
	} else {
		w.str("\treturn c.pickQuote(")
		w.str(mm.pgTableQuoted)
		w.str(", ")
		w.str(mm.myTableQuoted)
		w.line(")")
	}
	w.line("}")

	w.line("\nconst pg" + name + "Columns = " + mm.pgColumnsCSVQuoted)
	w.line("const my" + name + "Columns = " + mm.myColumnsCSVQuoted)
	w.line("const pg" + name + "Select = " + mm.pgSelectFromQuoted)
	w.line("const my" + name + "Select = " + mm.mySelectFromQuoted)
	if mm.model.Schema != "" {
		w.line("const sqlite" + name + "Select = " + mm.sqliteSelectFromQuoted)
	}

	// quoted<Model>Columns
	w.str("\nfunc quoted")
	w.str(name)
	w.line("Columns(c *Client) string {")
	w.str("\treturn c.pickQuote(")
	w.str("pg" + name + "Columns, my" + name + "Columns")
	w.line(")")
	w.line("}")

	// quote<Model>Field
	w.str("\nfunc quote")
	w.str(name)
	w.line("Field(c *Client, field string) (string, error) {")
	w.line("\tswitch field {")
	for _, fm := range mm.scalarFields {
		w.str("\tcase ")
		w.str(fm.colQuoted)
		w.line(":")
		w.str("\t\treturn c.pickQuote(")
		w.str(fm.pgColQuoted)
		w.str(", ")
		w.str(fm.myColQuoted)
		w.line("), nil")
	}
	w.line("\tdefault:")
	w.str("\t\treturn \"\", fmt.Errorf(\"unknown ")
	w.str(name)
	w.line(" field %q\", field)")
	w.line("\t}")
	w.line("}")

	// quote<Model>WritableField (only emitted when model has generated columns)
	hasGenerated := len(mm.generatedFields) > 0
	writableQuoteFn := "quote" + name + "Field"
	if hasGenerated {
		writableQuoteFn = "quote" + name + "WritableField"
		w.str("\n// quote")
		w.str(name)
		w.line("WritableField quotes a column the client may write.")
		w.str("func quote")
		w.str(name)
		w.line("WritableField(c *Client, field string) (string, error) {")
		w.line("\tswitch field {")
		for _, fm := range mm.generatedFields {
			w.str("\tcase ")
			w.str(fm.colQuoted)
			w.line(":")
			w.str("\t\treturn \"\", fmt.Errorf(\"")
			w.str(name)
			w.line(" field %q is a generated column and cannot be written\", field)")
		}
		w.line("\t}")
		w.str("\treturn quote")
		w.str(name)
		w.line("Field(c, field)")
		w.line("}")
	}

	// encode<Model>Value (only emitted when model has list fields)
	if hasLists {
		w.str("\n// encode")
		w.str(name)
		w.line("Value converts list-field values into dialect-aware SQL values.")
		w.str("func encode")
		w.str(name)
		w.line("Value(c *Client, field string, v any) any {")
		w.line("\tswitch field {")
		w.str("\tcase ")
		for i, fm := range mm.listFields {
			if i > 0 {
				w.str(", ")
			}
			w.str(fm.colQuoted)
		}
		w.line(":")
		w.line("\t\tswitch v.(type) {")
		w.line("\t\tcase nil:")
		w.line("\t\t\treturn v")
		w.line("\t\tcase []string, []int, []int64, []int32, []int16, []float64, []bool:")
		w.line("\t\t\treturn listValue{dialect: c.dialect, list: v}")
		w.line("\t\tdefault:")
		w.line("\t\t\tif reflect.TypeOf(v).Kind() == reflect.Slice {")
		w.line("\t\t\t\treturn listValue{dialect: c.dialect, list: v}")
		w.line("\t\t\t}")
		w.line("\t\t}")
		w.line("\t}")
		w.line("\treturn driverArg(v)")
		w.line("}")
	}

	// fill<Model>CUIDs (only emitted when model has cuid() or @updatedAt fields)
	if mm.hasAutoFill {
		autoExtra := len(mm.cuidFields) + len(mm.updatedAtFields)
		w.str("\nfunc fill")
		w.str(name)
		w.str("CUIDs(sets []query.")
		w.str(name)
		w.str("SetClause) []query.")
		w.str(name)
		w.line("SetClause {")
		w.line("\tout := sets")
		w.line("\tcopied := false")
		for _, fm := range mm.cuidFields {
			w.str("\tif !has")
			w.str(name)
			w.str("Set(out, ")
			w.str(fm.colQuoted)
			w.line(") {")
			w.line("\t\tif !copied {")
			w.str("\t\t\tout = make([]query.")
			w.str(name)
			w.str("SetClause, len(sets), len(sets)+")
			w.int(autoExtra)
			w.line(")")
			w.line("\t\t\tcopy(out, sets)")
			w.line("\t\t\tcopied = true")
			w.line("\t\t}")
			w.str("\t\tout = append(out, query.")
			w.str(name)
			w.str("SetClause{Field: ")
			w.str(fm.colQuoted)
			w.line(", Value: newCUID()})")
			w.line("\t}")
		}
		for _, fm := range mm.updatedAtFields {
			w.str("\tif !has")
			w.str(name)
			w.str("Set(out, ")
			w.str(fm.colQuoted)
			w.line(") {")
			w.line("\t\tif !copied {")
			w.str("\t\t\tout = make([]query.")
			w.str(name)
			w.str("SetClause, len(sets), len(sets)+")
			w.int(autoExtra)
			w.line(")")
			w.line("\t\t\tcopy(out, sets)")
			w.line("\t\t\tcopied = true")
			w.line("\t\t}")
			w.str("\t\tout = append(out, query.")
			w.str(name)
			w.str("SetClause{Field: ")
			w.str(fm.colQuoted)
			w.line(", Value: time.Now().UTC()})")
			w.line("\t}")
		}
		w.line("\treturn out")
		w.line("}")
	}

	if len(mm.updatedAtFields) > 0 {
		w.str("\nfunc fill")
		w.str(name)
		w.str("UpdatedAt(sets []query.")
		w.str(name)
		w.str("SetClause) []query.")
		w.str(name)
		w.line("SetClause {")
		if len(mm.updatedAtFields) == 1 {
			fm := mm.updatedAtFields[0]
			w.str("\tif !has")
			w.str(name)
			w.str("Set(sets, ")
			w.str(fm.colQuoted)
			w.line(") {")
			w.str("\t\tout := make([]query.")
			w.str(name)
			w.line("SetClause, len(sets)+1)")
			w.line("\t\tcopy(out, sets)")
			w.str("\t\tout[len(sets)] = query.")
			w.str(name)
			w.str("SetClause{Field: ")
			w.str(fm.colQuoted)
			w.line(", Value: time.Now().UTC()}")
			w.line("\t\treturn out")
			w.line("\t}")
			w.line("\treturn sets")
		} else {
			w.line("\tout := sets")
			w.line("\tcopied := false")
			for _, fm := range mm.updatedAtFields {
				w.str("\tif !has")
				w.str(name)
				w.str("Set(out, ")
				w.str(fm.colQuoted)
				w.line(") {")
				w.line("\t\tif !copied {")
				w.str("\t\t\tout = make([]query.")
				w.str(name)
				w.str("SetClause, len(sets), len(sets)+")
				w.int(len(mm.updatedAtFields))
				w.line(")")
				w.line("\t\t\tcopy(out, sets)")
				w.line("\t\t\tcopied = true")
				w.line("\t\t}")
				w.str("\t\tout = append(out, query.")
				w.str(name)
				w.str("SetClause{Field: ")
				w.str(fm.colQuoted)
				w.line(", Value: time.Now().UTC()})")
				w.line("\t}")
			}
			w.line("\treturn out")
		}
		w.line("}")
	}

	if mm.hasAutoFill {
		w.str("\nfunc has")
		w.str(name)
		w.str("Set(sets []query.")
		w.str(name)
		w.line("SetClause, field string) bool {")
		w.line("\tfor _, s := range sets {")
		if p.Upsert {
			w.line("\t\tif assignmentField(setData(s)) == field {")
		} else {
			w.line("\t\tif s.Field == field {")
		}
		w.line("\t\t\treturn true")
		w.line("\t\t}")
		w.line("\t}")
		w.line("\treturn false")
		w.line("}")
	}

	// append<Model>Where & append<Model>Condition
	w.str("\nfunc append")
	w.str(name)
	w.str("Where(b *strings.Builder, c *Client, prefix string, wheres []query.")
	w.str(name)
	w.line("WhereClause, argIdx *int, args *[]any) error {")
	encodeFn := "nil"
	if hasLists {
		encodeFn = "encode" + name + "Value"
	}
	w.line("	return appendWheres(b, c, prefix, wheres, argIdx, args, quote" + name + "Field, " + encodeFn + ")")
	w.line("}")

	w.str("\nfunc append")
	w.str(name)
	w.str("Condition(b *strings.Builder, c *Client, w query.")
	w.str(name)
	w.line("WhereClause, argIdx *int, args *[]any) error {")
	w.line("\treturn appendPredicate(b, c, w, argIdx, args, quote" + name + "Field, " + encodeFn + ", false)")
	w.line("}")

	// append<Model>Set
	w.str("\nfunc append")
	w.str(name)
	w.str("Set(b *strings.Builder, c *Client, sets []query.")
	w.str(name)
	w.line("SetClause, argIdx *int, args *[]any, allowExcluded bool) error {")
	w.line("\tfor i, s := range sets {")
	w.line("\t\tif i > 0 {")
	w.line("\t\t\tb.WriteString(\", \")")
	w.line("\t\t}")
	if p.Upsert {
		w.line("\t\tif col, ok := s.Value.(query.ExcludedColumn); ok {")
		w.line("\t\t\tif err := appendExcluded(b, c, col, allowExcluded && s.Field == \"\", " + writableQuoteFn + "); err != nil {")
		w.line("\t\t\t\treturn err")
		w.line("\t\t\t}")
		w.line("\t\t\tcontinue")
		w.line("\t\t}")
	}
	w.str("\t\tfield, err := ")
	w.str(writableQuoteFn)
	w.line("(c, s.Field)")
	w.line("\t\tif err != nil {")
	w.line("\t\t\treturn err")
	w.line("\t\t}")
	w.line("\t\t*argIdx++")
	w.line("\t\tb.WriteString(field)")
	w.line("\t\tb.WriteString(\" = \")")
	w.line("\t\tc.appendPlaceholder(b, *argIdx)")
	if hasLists {
		w.str("\t\t*args = append(*args, encode")
		w.str(name)
		w.line("Value(c, s.Field, s.Value))")
	} else {
		w.line("\t\t*args = append(*args, driverArg(s.Value))")
	}
	w.line("\t}")
	w.line("\treturn nil")
	w.line("}")

	w.str("\nfunc append")
	w.str(name)
	w.str("SingleRowWhere(qb *strings.Builder, c *Client, where query.")
	w.str(name)
	w.line("WhereClause, argIdx *int, args *[]any) error {")
	// Equality on a declared unique column can still match multiple rows
	// with deferred constraints, different collations or implicit conversions.
	// SQLite integer primary keys have no such ambiguity.
	if mm.singlePK != nil && isIntScalar(mm.singlePK.field) {
		w.str("\tif c.dialect == \"sqlite\" && where.Operator == \"=\" && where.Field == ")
		w.str(mm.singlePK.colQuoted)
		w.line(" {")
		w.line("\t\tqb.WriteString(\" WHERE \")")
		w.str("\t\treturn append")
		w.str(name)
		w.line("Condition(qb, c, where, argIdx, args)")
		w.line("\t}")
	}
	w.str("\tprefix := c.pickDialect(")
	w.str(mm.pgSingleRowPrefix)
	w.str(", \" WHERE \", ")
	w.str(mm.sqliteSingleRowPrefix)
	w.line(")")
	w.line("\tqb.WriteString(prefix)")
	hasPK := mm.model.PrimaryKey != nil && len(mm.model.PrimaryKey.Fields) != 0
	if hasPK {
		// A deferred primary key can itself be ambiguous inside a transaction.
		// A second, unlimited scalar lookup raises a cardinality error before
		// mutation if the selected primary key identifies more than one row.
		w.line("\tcheckPK := c.tx != nil && c.dialect == \"postgresql\"")
		w.line("\tif checkPK {")
		w.line("\t\tqb.WriteString(strings.TrimPrefix(prefix, \" WHERE \"))")
		w.line("\t}")
	}
	w.str("\tif err := append")
	w.str(name)
	w.line("Condition(qb, c, where, argIdx, args); err != nil {")
	w.line("\t\treturn err")
	w.line("\t}")
	w.line("\tqb.WriteString(c.pickDialect(\" LIMIT 1 FOR UPDATE)\", \" LIMIT 1\", \" LIMIT 1)\"))")
	if hasPK {
		w.line("\tif checkPK {")
		w.line("\t\tqb.WriteByte(')')")
		w.line("\t}")
	}
	w.line("\treturn nil")
	w.line("}")
	return writableQuoteFn, encodeFn
}

func emitCreateBuilder(w *codeWriter, mm *modelMeta) {
	name := mm.model.Name
	// <Model>Actions & Builders
	w.line("")
	w.str("type ")
	w.str(name)
	w.line("Actions struct{ client *Client }")

	// CreateBuilder
	w.line("")
	w.str("type ")
	w.str(name)
	w.line("CreateBuilder struct {")
	w.str("\taction ")
	w.str(name)
	w.line("Actions")
	w.str("\tsets   []query.")
	w.str(name)
	w.line("SetClause")
	w.line("}")

	w.line("")
	w.str("func (a ")
	w.str(name)
	w.str("Actions) Create() ")
	w.str(name)
	w.str("CreateBuilder")
	w.shortBody("return " + name + "CreateBuilder{action: a}")

	w.line("")
	w.str("func (b ")
	w.str(name)
	w.str("CreateBuilder) Set(sets ...query.")
	w.str(name)
	w.str("SetClause) ")
	w.str(name)
	w.line("CreateBuilder {")
	w.line("\tb.sets = append(slices.Clip(b.sets), sets...)")
	w.line("\treturn b")
	w.line("}")

	w.line("")
	w.str("func (b ")
	w.str(name)
	w.str("CreateBuilder) Do(ctx context.Context) (*model.")
	w.str(name)
	w.line(", error) {")
	w.line("\treturn b.action.CreateOne(ctx, b.sets...)")
	w.line("}")
}

// emitSingleConflictInsert bounds specialization to one short primary key per
// small fixed-width model. All other shapes use the regular batch machinery.
func emitSingleConflictInsert(w *codeWriter, m *modelMeta) {
	pk := m.model.PrimaryKey
	if pk == nil || len(pk.Fields) == 0 || len(pk.Fields) > 4 || len(m.writableFields) > 4 || m.hasAutoFill || !m.fixedBulk() {
		return
	}
	var keys, columns, pgParams, args []string
	for _, key := range pk.Fields {
		for _, f := range m.writableFields {
			if f.field.Name == key {
				keys = append(keys, f.colQuoted)
				columns = append(columns, quotePGIdent(f.colName))
				break
			}
		}
	}
	if len(keys) != len(pk.Fields) {
		return
	}
	for i, f := range m.writableFields {
		pgParams = append(pgParams, "$"+strconv.Itoa(i+1))
		args = append(args, bulkRequiredArgExpr(f, "c.dialect"))
	}
	suffix := ") ON CONFLICT (" + strings.Join(columns, ", ") + ") DO NOTHING"
	sqlitePrefix := m.sqliteInsertQuoted
	if sqlitePrefix == "" {
		sqlitePrefix = m.pgInsertPrefixQuoted
	}
	w.line("\tif len(b.data) == 1 && b.conflictDoNothing && len(b.returningColumns) == 0 && slices.Equal(b.conflictColumns, []string{" + strings.Join(keys, ", ") + "}) {")
	w.line("\t\tc := b.action.client")
	w.line("\t\tvar stmt string")
	w.line("\t\tswitch c.dialect {")
	w.line("\t\tcase \"postgresql\":")
	w.line("\t\t\tstmt = " + m.pgInsertPrefixQuoted + " + " + strconv.Quote("("+strings.Join(pgParams, ", ")+suffix))
	w.line("\t\tcase \"sqlite\":")
	w.line("\t\t\tstmt = " + sqlitePrefix + " + " + strconv.Quote("("+strings.Repeat("?, ", len(args)-1)+"?"+suffix))
	w.line("\t\t}")
	w.line("\t\tif stmt != \"\" {")
	w.line("\t\t\td := &b.data[0]")
	w.line("\t\t\treturn c.execRowsAffected(ctx, \"" + m.model.Name + ".BulkCreate\", stmt, []any{" + strings.Join(args, ", ") + "})")
	w.line("\t\t}")
	w.line("\t}")
}

func emitBulkBuilder(w *codeWriter, mm *modelMeta) {
	name := mm.model.Name
	// CreateManyBuilder
	w.line("")
	w.str("type ")
	w.str(name)
	w.line("CreateManyBuilder struct {")
	w.str("\taction            ")
	w.str(name)
	w.line("Actions")
	w.str("\tdata              []query.")
	w.str(name)
	w.line("CreateInput")
	w.line("\tconflictDoNothing bool")
	w.line("\tconflictColumns   []string")
	w.line("\treturningColumns  []string")
	w.line("\tbatchSize         int")
	w.line("}")

	w.line("")
	w.str("func (a ")
	w.str(name)
	w.str("Actions) BulkCreate(data []query.")
	w.str(name)
	w.str("CreateInput) ")
	w.str(name)
	w.line("CreateManyBuilder {")
	w.str("\treturn ")
	w.str(name)
	w.str("CreateManyBuilder{action: a, data: append([]query.")
	w.str(name)
	w.line("CreateInput(nil), data...)}")
	w.line("}")

	w.line("\n// OnConflictDoNothing makes duplicate rows no-op instead of failing.")
	w.str("func (b ")
	w.str(name)
	w.str("CreateManyBuilder) OnConflictDoNothing(columns ...string) ")
	w.str(name)
	w.line("CreateManyBuilder {")
	w.line("\tb.conflictDoNothing = true")
	w.line("\tb.conflictColumns = slices.Clone(columns)")
	w.line("\treturn b")
	w.line("}")

	w.line("\n// Returning sets the columns returned by DoReturningValues.")
	w.str("func (b ")
	w.str(name)
	w.str("CreateManyBuilder) Returning(columns ...string) ")
	w.str(name)
	w.line("CreateManyBuilder {")
	w.line("\tb.returningColumns = slices.Clone(columns)")
	w.line("\treturn b")
	w.line("}")

	w.line("\n// BatchSize caps rows per statement. Nonpositive values use the dialect limit.")
	w.str("func (b ")
	w.str(name)
	w.str("CreateManyBuilder) BatchSize(n int) ")
	w.str(name)
	w.line("CreateManyBuilder {")
	w.line("\tb.batchSize = n")
	w.line("\treturn b")
	w.line("}")

	// Streaming batch generator for BulkCreate (zero per-row slice allocations).
	emitBulkCreateEachBatch(w, mm)

	w.line("")
	w.str("func (b ")
	w.str(name)
	w.line("CreateManyBuilder) Do(ctx context.Context) (int64, error) {")
	emitSingleConflictInsert(w, mm)
	w.str("\treturn b.action.client.execBulk(ctx, \"")
	w.str(name)
	w.line(".BulkCreate\", len(b.data), b.eachBatch)")
	w.line("}")

	w.line("")
	w.str("func (b ")
	w.str(name)
	w.str("CreateManyBuilder) DoReturning(ctx context.Context) ([]model.")
	w.str(name)
	w.line(", error) {")
	w.line("\tc := b.action.client")
	w.str("\tvar item model.")
	w.line(name)
	w.str("\tscanDest := [...]any{")
	w.str(mm.scanDests)
	w.line("}")
	w.str("\treturn queryBulkReturning(ctx, c, \"")
	w.str(name)
	w.str(".BulkCreate.DoReturning\", len(b.data), b.returningColumns, []string{")
	w.str(mm.scalarColNamesCSV)
	w.str("}, b.eachBatch, func(rows *sql.Rows, out *[]model.")
	w.str(name)
	w.line(") error {")
	w.line("\t\tfor rows.Next() {")
	w.str("\t\t\titem = model.")
	w.str(name)
	w.line("{}")
	w.line("\t\t\tif err := rows.Scan(scanDest[:]...); err != nil {")
	w.line("\t\t\t\treturn err")
	w.line("\t\t\t}")
	w.line("\t\t\t*out = append(*out, item)")
	w.line("\t\t}")
	w.line("\t\treturn nil")
	w.line("\t})")
	w.line("}")

	w.line("")
	w.str("func (b ")
	w.str(name)
	w.line("CreateManyBuilder) DoReturningValues(ctx context.Context) ([]map[string]any, error) {")
	w.str("\treturn b.action.client.queryBulkMaps(ctx, \"")
	w.str(name)
	w.str(".BulkCreate.DoReturningValues\", len(b.data), b.returningColumns, []string{")
	w.str(mm.scalarColNamesCSV)
	w.line("}, b.eachBatch)")
	w.line("}")
}

func emitQueryBuilder(w *codeWriter, mm *modelMeta, p generationPlan, hasIncludes bool) {
	name := mm.model.Name
	// QueryBuilder (typed fields, zero interface boxing!)
	w.line("")
	w.str("type ")
	w.str(name)
	w.line("QueryBuilder struct {")
	w.str("\taction   ")
	w.str(name)
	w.line("Actions")
	w.str("\twheres   []query.")
	w.str(name)
	w.line("WhereClause")
	w.str("\torderBys []query.")
	w.str(name)
	w.line("OrderByClause")
	w.line("\tincludes " + includeType(name, hasIncludes))
	w.line("\ttake     int")
	w.line("\thasTake  bool")
	w.line("\tskip     int")
	w.line("\thasSkip  bool")
	w.line("\tlock     rowLock")
	w.line("}")

	w.line("")
	w.str("func (a ")
	w.str(name)
	w.str("Actions) Query() ")
	w.str(name)
	w.str("QueryBuilder")
	w.shortBody("return " + name + "QueryBuilder{action: a}")

	w.line("")
	w.str("func (b ")
	w.str(name)
	w.str("QueryBuilder) Where(clauses ...query.")
	w.str(name)
	w.str("WhereClause) ")
	w.str(name)
	w.line("QueryBuilder {")
	w.line("\tb.wheres = append(slices.Clip(b.wheres), clauses...)")
	w.line("\treturn b")
	w.line("}")

	w.line("")
	w.str("func (b ")
	w.str(name)
	w.str("QueryBuilder) OrderBy(clause query.")
	w.str(name)
	w.str("OrderByClause) ")
	w.str(name)
	w.line("QueryBuilder {")
	w.line("\tb.orderBys = append(slices.Clip(b.orderBys), clause)")
	w.line("\treturn b")
	w.line("}")

	if p.Relations {
		w.line("")
		w.str("func (b ")
		w.str(name)
		w.str("QueryBuilder) Include(clauses ...query.")
		w.str(name)
		w.str("IncludeClause) ")
		w.str(name)
		w.line("QueryBuilder {")
		if hasIncludes {
			w.line("\tb.includes = addRelations(b.includes, clauses)")
		} else {
			w.line("\tb.includes = append(slices.Clip(b.includes), clauses...)")
		}
		w.line("\treturn b")
		w.line("}")
	}

	w.line("")
	w.str("func (b ")
	w.str(name)
	w.str("QueryBuilder) Take(n int) ")
	w.str(name)
	w.line("QueryBuilder {")
	w.line("\tb.take, b.hasTake = n, true")
	w.line("\treturn b")
	w.line("}")

	w.line("")
	w.str("func (b ")
	w.str(name)
	w.str("QueryBuilder) Skip(n int) ")
	w.str(name)
	w.line("QueryBuilder {")
	w.line("\tb.skip, b.hasSkip = n, true")
	w.line("\treturn b")
	w.line("}")

	if p.Locking {
		w.line("\n// ForUpdate locks selected rows until the transaction ends.")
		w.line("func (b " + name + "QueryBuilder) ForUpdate(policy ...query.LockPolicy) " + name + "QueryBuilder {")
		w.line("\tb.lock = b.lock.forUpdate(policy)")
		w.line("\treturn b")
		w.line("}")
	}

	w.line("")
	w.str("func (b ")
	w.str(name)
	w.str("QueryBuilder) Do(ctx context.Context) ([]model.")
	w.str(name)
	w.line(", error) {")
	w.line("\treturn b.action.findMany(ctx, b.wheres, b.orderBys, b.includes, b.take, b.hasTake, b.skip, b.hasSkip, b.lock)")
	w.line("}")

	w.line("")
	w.str("func (b ")
	w.str(name)
	w.str("QueryBuilder) First(ctx context.Context) (*model.")
	w.str(name)
	w.line(", error) {")
	w.line("\treturn b.action.findFirst(ctx, b.wheres, b.orderBys, b.includes, b.skip, b.hasSkip, b.lock)")
	w.line("}")

	w.line("\n// Count executes the staged query as a COUNT over its WHERE clauses.")
	w.str("func (b ")
	w.str(name)
	w.line("QueryBuilder) Count(ctx context.Context) (int64, error) {")
	if p.Locking {
		w.line("\tif b.lock != 0 {")
		w.line("\t\treturn 0, fmt.Errorf(\"ForUpdate cannot be combined with Count\")")
		w.line("\t}")
	}
	w.line("\treturn b.action.Count(ctx, b.wheres...)")
	w.line("}")
}

func emitMutationBuilders(w *codeWriter, mm *modelMeta) {
	name := mm.model.Name
	// UpdateBuilder
	w.line("")
	w.str("type ")
	w.str(name)
	w.line("UpdateBuilder struct {")
	w.str("\taction ")
	w.str(name)
	w.line("Actions")
	w.str("\twheres updateList[query.")
	w.str(name)
	w.line("WhereClause]")
	w.str("\tsets   updateList[query.")
	w.str(name)
	w.line("SetClause]")
	w.line("}")

	w.line("")
	w.str("func (a ")
	w.str(name)
	w.str("Actions) Update() ")
	w.str(name)
	w.str("UpdateBuilder")
	w.shortBody("return " + name + "UpdateBuilder{action: a}")

	w.line("")
	w.str("func (b ")
	w.str(name)
	w.str("UpdateBuilder) Where(clauses ...query.")
	w.str(name)
	w.str("WhereClause) ")
	w.str(name)
	w.line("UpdateBuilder {")
	w.line("\tb.wheres.add(clauses)")
	w.line("\treturn b")
	w.line("}")

	w.line("")
	w.str("func (b ")
	w.str(name)
	w.str("UpdateBuilder) Set(sets ...query.")
	w.str(name)
	w.str("SetClause) ")
	w.str(name)
	w.line("UpdateBuilder {")
	w.line("\tb.sets.add(sets)")
	w.line("\treturn b")
	w.line("}")

	w.line("")
	w.str("func (b ")
	w.str(name)
	w.str("UpdateBuilder) Do(ctx context.Context) (*model.")
	w.str(name)
	w.line(", error) {")
	w.line("\twheres := b.wheres.values()")
	w.line("\tif len(wheres) == 0 {")
	w.str("\t\treturn nil, fmt.Errorf(\"")
	w.str(name)
	w.line(".Update.Do: no where clause provided\")")
	w.line("\t}")
	w.line("\twhere := wheres[0]")
	w.line("\tif len(wheres) > 1 {")
	w.str("\t\twhere = query.")
	w.str(name)
	w.line(".AND(wheres...)")
	w.line("\t}")
	w.line("\treturn b.action.UpdateOne(ctx, where, b.sets.values()...)")
	w.line("}")

	w.line("")
	w.str("func (b ")
	w.str(name)
	w.line("UpdateBuilder) DoMany(ctx context.Context) (int64, error) {")
	w.line("\treturn b.action.UpdateMany(ctx, b.wheres.values(), b.sets.values()...)")
	w.line("}")

	// DeleteBuilder
	w.line("")
	w.str("type ")
	w.str(name)
	w.line("DeleteBuilder struct {")
	w.str("\taction ")
	w.str(name)
	w.line("Actions")
	w.str("\twheres []query.")
	w.str(name)
	w.line("WhereClause")
	w.line("}")

	w.line("")
	w.str("func (a ")
	w.str(name)
	w.str("Actions) Delete() ")
	w.str(name)
	w.str("DeleteBuilder")
	w.shortBody("return " + name + "DeleteBuilder{action: a}")

	w.line("")
	w.str("func (b ")
	w.str(name)
	w.str("DeleteBuilder) Where(clauses ...query.")
	w.str(name)
	w.str("WhereClause) ")
	w.str(name)
	w.line("DeleteBuilder {")
	w.line("\tb.wheres = append(slices.Clip(b.wheres), clauses...)")
	w.line("\treturn b")
	w.line("}")

	w.line("")
	w.str("func (b ")
	w.str(name)
	w.str("DeleteBuilder) Do(ctx context.Context) (*model.")
	w.str(name)
	w.line(", error) {")
	w.line("\tif len(b.wheres) == 0 {")
	w.str("\t\treturn nil, fmt.Errorf(\"")
	w.str(name)
	w.line(".Delete.Do: no where clause provided\")")
	w.line("\t}")
	w.line("\twhere := b.wheres[0]")
	w.line("\tif len(b.wheres) > 1 {")
	w.str("\t\twhere = query.")
	w.str(name)
	w.line(".AND(b.wheres...)")
	w.line("\t}")
	w.line("\treturn b.action.DeleteOne(ctx, where)")
	w.line("}")

	w.line("")
	w.str("func (b ")
	w.str(name)
	w.line("DeleteBuilder) DoMany(ctx context.Context) (int64, error) {")
	w.line("\treturn b.action.DeleteMany(ctx, b.wheres...)")
	w.line("}")
}

func emitModelReads(w *codeWriter, mm *modelMeta, p generationPlan, hasIncludes bool) {
	name := mm.model.Name
	// FindMany & findMany
	w.line("")
	w.str("func (a ")
	w.str(name)
	w.str("Actions) FindMany(ctx context.Context, opts ...query.")
	w.str(name)
	w.str("QueryOption) ([]model.")
	w.str(name)
	w.line(", error) {")
	w.str("\tcfg := query.Apply")
	w.str(name)
	w.line("Options(opts)")
	w.line("\ttake, hasTake := optInt(cfg.Take)")
	w.line("\tskip, hasSkip := optInt(cfg.Skip)")
	w.line("\treturn a.findMany(ctx, cfg.Wheres, cfg.OrderBys, " + includeOptions(hasIncludes) + ", take, hasTake, skip, hasSkip, 0)")
	w.line("}")

	w.str("\nfunc (a ")
	w.str(name)
	w.str("Actions) buildSelect(wheres []query.")
	w.str(name)
	w.str("WhereClause, orderBys []query.")
	w.str(name)
	w.line("OrderByClause, take int, hasTake bool, skip int, hasSkip bool, lock rowLock, includes int) (string, []any, error) {")
	w.line("\tvar qb strings.Builder")
	// A single boolean group can contain several bound predicates. Reserve
	// a small buffer for them without walking the predicate tree twice.
	w.line("\tcapacity := len(wheres)")
	w.line("\tif capacity == 1 && (wheres[0].Field == \"__OR__\" || wheres[0].Field == \"__AND__\") {")
	w.line("\t\tcapacity = 4")
	w.line("\t\tqb.Grow(" + strconv.Itoa(mm.pgSelectLen+96) + ")")
	w.line("\t} else {")
	w.line("\t\tqb.Grow(" + strconv.Itoa(mm.pgSelectLen+64) + ")")
	w.line("\t}")
	if mm.model.Schema == "" {
		w.line("\tqb.WriteString(a.client.pickQuote(pg" + name + "Select, my" + name + "Select))")
	} else {
		w.line("\tqb.WriteString(a.client.pickDialect(pg" + name + "Select, my" + name + "Select, sqlite" + name + "Select))")
	}
	w.line("\targIdx := 0")
	w.line("\tvar args []any")
	w.line("\tif len(wheres) > 0 {")
	w.line("\t\targs = make([]any, 0, capacity)")
	w.line("\t}")
	w.str("\tif err := append")
	w.str(name)
	w.line("Where(&qb, a.client, \" WHERE \", wheres, &argIdx, &args); err != nil {")
	w.line("\t\treturn \"\", nil, err")
	w.line("\t}")
	w.line("\tif err := appendOrderBy(&qb, a.client, orderBys, quote" + name + "Field, take, skip); err != nil {")
	w.line("\t\treturn \"\", nil, err")
	w.line("\t}")
	w.line("\tappendLimitOffset(&qb, a.client.dialect, take, hasTake, skip, hasSkip)")
	if p.Locking {
		w.line("\tif lock != 0 {")
		w.line("\t\tclause, err := a.client.lockClause(lock, includes)")
		w.line("\t\tif err != nil {")
		w.line("\t\t\treturn \"\", nil, err")
		w.line("\t\t}")
		w.line("\t\tqb.WriteString(clause)")
		w.line("\t}")
	}
	w.line("\treturn qb.String(), args, nil")
	w.line("}")

	w.str("\nfunc (a ")
	w.str(name)
	w.str("Actions) findMany(ctx context.Context, wheres []query.")
	w.str(name)
	w.str("WhereClause, orderBys []query.")
	w.str(name)
	w.str("OrderByClause, includes " + includeType(name, hasIncludes) + ", take int, hasTake bool, skip int, hasSkip bool, lock rowLock) ([]model.")
	w.str(name)
	w.line(", error) {")
	w.line("\tq, args, err := a.buildSelect(wheres, orderBys, take, hasTake, skip, hasSkip, lock, len(includes))")
	w.line("\tif err != nil {")
	w.str("\t\treturn nil, fmt.Errorf(\"")
	w.str(name)
	w.line(".FindMany: %w\", err)")
	w.line("\t}")
	w.line("\trows, err := a.client.executor.QueryContext(ctx, q, args...)")
	w.line("\tif err != nil {")
	w.str("\t\treturn nil, fmt.Errorf(\"")
	w.str(name)
	w.line(".FindMany: %w\", a.client.dbError(err))")
	w.line("\t}")
	w.line("\tdefer finishRows(&rows)")
	w.str("\tresults := []model.")
	w.str(name)
	w.line("{}")
	w.str("\tvar item model.")
	w.line(name)
	w.str("\tscanDest := [...]any{")
	w.str(mm.scanDestsClient)
	w.line("}")
	w.line("\tfor rows.Next() {")
	w.line("\t\tif len(results) == 1 && hasTake && take > 1 && cap(results) < take {")
	w.str("\t\t\tgrown := make([]model.")
	w.str(name)
	w.line(", 1, min(take, 256))")
	w.line("\t\t\tgrown[0] = results[0]")
	w.line("\t\t\tresults = grown")
	w.line("\t\t}")
	w.str("\t\titem = model.")
	w.str(name)
	w.line("{}")
	w.line("\t\tif err := rows.Scan(scanDest[:]...); err != nil {")
	w.str("\t\t\treturn nil, fmt.Errorf(\"")
	w.str(name)
	w.line(".FindMany scan: %w\", a.client.dbError(err))")
	w.line("\t\t}")
	w.line("\t\tresults = append(results, item)")
	w.line("\t}")
	w.line("\tif err := finishRows(&rows); err != nil {")
	w.str("\t\treturn nil, fmt.Errorf(\"")
	w.str(name)
	w.line(".FindMany: %w\", a.client.dbError(err))")
	w.line("\t}")
	if hasIncludes {
		w.line("\tif len(includes) > 0 && len(results) > 0 {")
		w.line("\t\tif err := a.loadIncludes(ctx, results, includes); err != nil {")
		w.str("\t\t\treturn nil, fmt.Errorf(\"")
		w.str(name)
		w.line(".FindMany include: %w\", err)")
		w.line("\t\t}")
		w.line("\t}")
	} else if p.Relations {
		w.line("\tif len(includes) > 0 && len(results) > 0 {")
		w.line("\t\treturn nil, fmt.Errorf(\"" + name + ".FindMany include: %w\", fmt.Errorf(\"unsupported include relation %q on " + name + "\", includes[0].Relation))")
		w.line("\t}")
	}
	w.line("\treturn results, nil")
	w.line("}")

	w.str("\nfunc (a ")
	w.str(name)
	w.str("Actions) queryOne(ctx context.Context, op, q string, notFoundNil bool, args ...any) (*model.")
	w.str(name)
	w.line(", error) {")
	w.str("\tvar item model.")
	w.line(name)
	w.str("\tif err := a.client.executor.QueryRowContext(ctx, q, args...).Scan(")
	w.str(mm.scanDestsClient)
	w.line("); err != nil {")
	w.line("\t\tif notFoundNil && errors.Is(err, sql.ErrNoRows) {")
	w.line("\t\t\treturn nil, nil")
	w.line("\t\t}")
	w.line("\t\treturn nil, fmt.Errorf(\"%s: %w\", op, a.client.dbError(err))")
	w.line("\t}")
	w.line("\treturn &item, nil")
	w.line("}")

	w.str("\nfunc (a ")
	w.str(name)
	w.str("Actions) execReturningOne(ctx context.Context, op string, qb *strings.Builder, args []any) (*model.")
	w.str(name)
	w.line(", error) {")
	w.line("\tif a.client.dialect == \"postgresql\" || a.client.dialect == \"sqlite\" {")
	w.str("\t\twritePair(qb, \" RETURNING \", quoted")
	w.str(name)
	w.line("Columns(a.client))")
	w.line("\t\treturn a.queryOne(ctx, op, qb.String(), true, args...)")
	w.line("\t}")
	w.line("\tif _, err := a.client.executor.ExecContext(ctx, qb.String(), args...); err != nil {")
	w.line("\t\treturn nil, fmt.Errorf(\"%s: %w\", op, a.client.dbError(err))")
	w.line("\t}")
	w.line("\treturn nil, nil")
	w.line("}")

	// findFirst fast path (uses QueryRowContext directly when no includes are requested)
	w.str("\nfunc (a ")
	w.str(name)
	w.str("Actions) findFirst(ctx context.Context, wheres []query.")
	w.str(name)
	w.str("WhereClause, orderBys []query.")
	w.str(name)
	w.str("OrderByClause, includes " + includeType(name, hasIncludes) + ", skip int, hasSkip bool, lock rowLock) (*model.")
	w.str(name)
	w.line(", error) {")
	if p.Relations {
		w.line("\tif len(includes) > 0 {")
		w.line("\t\tresults, err := a.findMany(ctx, wheres, orderBys, includes, 1, true, skip, hasSkip, lock)")
		w.line("\t\tif err != nil {")
		w.line("\t\t\treturn nil, err")
		w.line("\t\t}")
		w.line("\t\tif len(results) == 0 {")
		w.str("\t\t\treturn nil, fmt.Errorf(\"")
		w.str(name)
		w.line(".FindFirst: %w\", a.client.dbError(sql.ErrNoRows))")
		w.line("\t\t}")
		w.line("\t\treturn &results[0], nil")
		w.line("\t}")
	}
	w.line("\tq, args, err := a.buildSelect(wheres, orderBys, 1, true, skip, hasSkip, lock, len(includes))")
	w.line("\tif err != nil {")
	w.str("\t\treturn nil, fmt.Errorf(\"")
	w.str(name)
	w.line(".FindFirst: %w\", err)")
	w.line("\t}")
	w.str("\treturn a.queryOne(ctx, \"")
	w.str(name)
	w.line(".FindFirst\", q, false, args...)")
	w.line("}")
}

func emitModelLookups(w *codeWriter, mm *modelMeta, hasIncludes bool) {
	name := mm.model.Name
	// FindFirst
	w.line("")
	w.str("func (a ")
	w.str(name)
	w.str("Actions) FindFirst(ctx context.Context, opts ...query.")
	w.str(name)
	w.str("QueryOption) (*model.")
	w.str(name)
	w.line(", error) {")
	w.str("\tcfg := query.Apply")
	w.str(name)
	w.line("Options(opts)")
	w.line("\tskip, hasSkip := optInt(cfg.Skip)")
	w.line("\treturn a.findFirst(ctx, cfg.Wheres, cfg.OrderBys, " + includeOptions(hasIncludes) + ", skip, hasSkip, 0)")
	w.line("}")

	// FindUnique
	w.line("")
	w.str("func (a ")
	w.str(name)
	w.str("Actions) FindUnique(ctx context.Context, where query.")
	w.str(name)
	w.str("WhereClause) (*model.")
	w.str(name)
	w.line(", error) {")
	if mm.pgPKWhereQuoted != "" {
		sqliteSel := "pg" + name + "Select"
		if mm.model.Schema != "" {
			sqliteSel = "sqlite" + name + "Select"
		}
		w.str("\tif where.Operator == \"=\" && where.Field == ")
		w.str(mm.singlePK.colQuoted)
		w.line(" {")
		w.line("\t\treturn a.queryOne(ctx, \"" + name + ".FindUnique\", a.client.pickDialect(pg" + name + "Select+" + mm.pgPKWhereQuoted + ", my" + name + "Select+" + mm.myPKWhereQuoted + ", " + sqliteSel + "+" + mm.sqlitePKWhereQuoted + "), false, driverArg(where.Value))")
		w.line("\t}")
	}
	w.line("\tvar qb strings.Builder")
	w.line("\tqb.Grow(" + strconv.Itoa(mm.pgSelectLen+48) + ")")
	if mm.model.Schema == "" {
		w.line("\tqb.WriteString(a.client.pickQuote(pg" + name + "Select, my" + name + "Select))")
	} else {
		w.line("\tqb.WriteString(a.client.pickDialect(pg" + name + "Select, my" + name + "Select, sqlite" + name + "Select))")
	}
	w.line("\tqb.WriteString(\" WHERE \")")
	w.line("\targIdx := 0")
	w.line("\targs := make([]any, 0, 2)")
	w.str("\tif err := append")
	w.str(name)
	w.line("Condition(&qb, a.client, where, &argIdx, &args); err != nil {")
	w.str("\t\treturn nil, fmt.Errorf(\"")
	w.str(name)
	w.line(".FindUnique: %w\", err)")
	w.line("\t}")
	w.line("\tqb.WriteString(\" LIMIT 1\")")
	w.str("\treturn a.queryOne(ctx, \"")
	w.str(name)
	w.line(".FindUnique\", qb.String(), false, args...)")
	w.line("}")
}

func emitModelWrites(w *codeWriter, mm *modelMeta, p generationPlan, writableQuoteFn, encodeFn string) {
	name := mm.model.Name
	hasLists := len(mm.listFields) > 0
	// CreateOne
	w.str("\n// CreateOne creates a single ")
	w.str(name)
	w.line(" record. Missing cuid() and @updatedAt")
	w.line("// fields are populated client-side; omitted defaulted columns use the database DEFAULT.")
	w.str("func (a ")
	w.str(name)
	w.str("Actions) CreateOne(ctx context.Context, sets ...query.")
	w.str(name)
	w.str("SetClause) (*model.")
	w.str(name)
	w.line(", error) {")
	w.line("\tif len(sets) == 0 {")
	w.str("\t\treturn nil, fmt.Errorf(\"")
	w.str(name)
	w.line(".CreateOne: no fields provided\")")
	w.line("\t}")
	if mm.hasAutoFill {
		w.str("\tsets = fill")
		w.str(name)
		w.line("CUIDs(sets)")
	}
	w.line("\tvar qb strings.Builder")
	w.line("\tqb.Grow(" + strconv.Itoa(len(mm.pgTableQuoted)+len(mm.pgColumnsCSVQuoted)+96) + ")")
	w.str("\twritePair(&qb, \"INSERT INTO \", quoted")
	w.str(name)
	w.line("Table(a.client))")
	w.line("\tqb.WriteString(\" (\")")
	w.line("\tvals := make([]any, len(sets))")
	w.line("\tfor i, s := range sets {")
	w.line("\t\tif i > 0 {")
	w.line("\t\t\tqb.WriteString(\", \")")
	w.line("\t\t}")
	if p.Upsert {
		w.line("\t\tif _, excluded := s.Value.(query.ExcludedColumn); excluded {")
		w.line("\t\t\treturn nil, fmt.Errorf(\"SetExcluded cannot be used in INSERT\")")
		w.line("\t\t}")
	}
	w.str("\t\tfield, err := ")
	w.str(writableQuoteFn)
	w.line("(a.client, s.Field)")
	w.line("\t\tif err != nil {")
	w.str("\t\t\treturn nil, fmt.Errorf(\"")
	w.str(name)
	w.line(".CreateOne: %w\", err)")
	w.line("\t\t}")
	w.line("\t\tqb.WriteString(field)")
	if hasLists {
		w.str("\t\tvals[i] = encode")
		w.str(name)
		w.line("Value(a.client, s.Field, s.Value)")
	} else {
		w.line("\t\tvals[i] = driverArg(s.Value)")
	}
	w.line("\t}")
	w.line("\ta.client.appendValuesPlaceholders(&qb, len(sets))")
	w.line("\tif a.client.dialect == \"postgresql\" || a.client.dialect == \"sqlite\" {")
	w.str("\t\twritePair(&qb, \" RETURNING \", quoted")
	w.str(name)
	w.line("Columns(a.client))")
	w.str("\t\treturn a.queryOne(ctx, \"")
	w.str(name)
	w.line(".CreateOne\", qb.String(), false, vals...)")
	w.line("\t}")
	w.line("\tres, err := a.client.executor.ExecContext(ctx, qb.String(), vals...)")
	w.line("\tif err != nil {")
	w.str("\t\treturn nil, fmt.Errorf(\"")
	w.str(name)
	w.line(".CreateOne: %w\", a.client.dbError(err))")
	w.line("\t}")
	if mm.singlePK != nil {
		w.line("\tfor _, s := range sets {")
		w.str("\t\tif s.Field == ")
		w.str(mm.singlePK.colQuoted)
		w.line(" && s.Value != nil {")
		if autoIntKey(mm.singlePK.field) {
			w.line("\t\t\tif s.Value == " + mm.singlePK.setGoType + "(0) {")
			w.line("\t\t\t\tid, err := res.LastInsertId()")
			w.line("\t\t\t\tif err != nil {")
			w.line("\t\t\t\t\treturn nil, fmt.Errorf(\"" + name + ".CreateOne last insert id: %w\", a.client.dbError(err))")
			w.line("\t\t\t\t}")
			w.line("\t\t\t\ts.Value = id")
			w.line("\t\t\t}")
		}
		w.str("\t\t\treturn a.FindUnique(ctx, query.")
		w.str(name)
		w.str("WhereClause{Field: ")
		w.str(mm.singlePK.colQuoted)
		w.line(", Operator: \"=\", Value: s.Value})")
		w.line("\t\t}")
		w.line("\t}")
		if isIntScalar(mm.singlePK.field) {
			w.line("\tif id, idErr := res.LastInsertId(); idErr == nil && id > 0 {")
			w.str("\t\treturn a.FindUnique(ctx, query.")
			w.str(name)
			w.str("WhereClause{Field: ")
			w.str(mm.singlePK.colQuoted)
			w.line(", Operator: \"=\", Value: id})")
			w.line("\t}")
		} else {
			w.line("\t_ = res")
		}
	} else {
		w.line("\t_ = res")
	}
	w.line("\treturn nil, nil")
	w.line("}")

	if p.Bulk {
		// CreateMany
		w.line("")
		w.str("func (a ")
		w.str(name)
		w.str("Actions) CreateMany(ctx context.Context, data []query.")
		w.str(name)
		w.line("CreateInput) (int64, error) {")
		w.line("\treturn a.BulkCreate(data).Do(ctx)")
		w.line("}")
	}

	// UpdateOne
	w.str("\n// UpdateOne updates at most one ")
	w.str(name)
	w.line(" record matching the where clause.")
	w.str("func (a ")
	w.str(name)
	w.str("Actions) UpdateOne(ctx context.Context, where query.")
	w.str(name)
	w.str("WhereClause, sets ...query.")
	w.str(name)
	w.str("SetClause) (*model.")
	w.str(name)
	w.line(", error) {")
	w.line("\tif len(sets) == 0 {")
	w.str("\t\treturn nil, fmt.Errorf(\"")
	w.str(name)
	w.line(".UpdateOne: no fields to update\")")
	w.line("\t}")
	if len(mm.updatedAtFields) > 0 {
		w.str("\tsets = fill")
		w.str(name)
		w.line("UpdatedAt(sets)")
	}
	w.line("\tvar qb strings.Builder")
	w.line("\tqb.Grow(" + strconv.Itoa(160+len(mm.pgColumnsCSVQuoted)) + ")")
	w.str("\twritePair(&qb, \"UPDATE \", quoted")
	w.str(name)
	w.line("Table(a.client))")
	w.line("\tqb.WriteString(\" SET \")")
	w.line("\targIdx := 0")
	w.line("\targs := make([]any, 0, len(sets)+2)")
	w.str("\tif err := append")
	w.str(name)
	w.line("Set(&qb, a.client, sets, &argIdx, &args, false); err != nil {")
	w.str("\t\treturn nil, fmt.Errorf(\"")
	w.str(name)
	w.line(".UpdateOne: %w\", err)")
	w.line("\t}")
	w.str("\tif err := append")
	w.str(name)
	w.line("SingleRowWhere(&qb, a.client, where, &argIdx, &args); err != nil {")
	w.str("\t\treturn nil, fmt.Errorf(\"")
	w.str(name)
	w.line(".UpdateOne: %w\", err)")
	w.line("\t}")
	w.str("\treturn a.execReturningOne(ctx, \"")
	w.str(name)
	w.line(".UpdateOne\", &qb, args)")
	w.line("}")

	// UpdateMany
	w.line("")
	w.str("func (a ")
	w.str(name)
	w.str("Actions) UpdateMany(ctx context.Context, wheres []query.")
	w.str(name)
	w.str("WhereClause, sets ...query.")
	w.str(name)
	w.line("SetClause) (int64, error) {")
	w.line("\tif len(sets) == 0 {")
	w.str("\t\treturn 0, fmt.Errorf(\"")
	w.str(name)
	w.line(".UpdateMany: no fields to update\")")
	w.line("\t}")
	if len(mm.updatedAtFields) > 0 {
		w.str("\tsets = fill")
		w.str(name)
		w.line("UpdatedAt(sets)")
	} else {
		emitSingleFieldUpdate(w, mm, p.Upsert)
	}
	w.line("\tvar qb strings.Builder")
	// The two-bind UPDATE needs 33 bytes beyond the table and raw field
	// names for keywords, quotes and placeholders. Longer shapes can grow.
	w.line("\ttable := quoted" + name + "Table(a.client)")
	w.line("\tif len(sets) == 1 && len(wheres) == 1 && wheres[0].Operator == \"=\" && len(table)+len(sets[0].Field)+len(wheres[0].Field) <= 31 {")
	w.line("\t\tqb.Grow(64)")
	w.line("\t} else {")
	w.line("\t\tqb.Grow(128)")
	w.line("\t}")
	w.line("\twritePair(&qb, \"UPDATE \", table)")
	w.line("\tqb.WriteString(\" SET \")")
	w.line("\targIdx := 0")
	w.line("\targs := make([]any, 0, len(sets)+len(wheres))")
	w.str("\tif err := append")
	w.str(name)
	w.line("Set(&qb, a.client, sets, &argIdx, &args, false); err != nil {")
	w.str("\t\treturn 0, fmt.Errorf(\"")
	w.str(name)
	w.line(".UpdateMany: %w\", err)")
	w.line("\t}")
	w.line("\treturn execMany(ctx, a.client, \"" + name + ".UpdateMany\", &qb, wheres, argIdx, args, quote" + name + "Field, " + encodeFn + ")")
	w.line("}")
}

// Precompute one statement per dialect only when there is a single writable
// non-key column. Wider models keep the general path to bound source size.
func emitSingleFieldUpdate(w *codeWriter, m *modelMeta, upsert bool) {
	key := m.singlePK
	if key == nil || key.isList || strings.HasPrefix(key.colName, "__") {
		return
	}
	var value *fieldMeta
	for _, f := range m.writableFields {
		if f != key {
			if value != nil || f.isList {
				return
			}
			value = f
		}
	}
	if value == nil {
		return
	}
	statement := func(table, col, pk, first, second string) string {
		return strconv.Quote("UPDATE " + table + " SET " + col + " = " + first + " WHERE " + pk + " = " + second)
	}
	table := quotePGIdent(m.tableName)
	pgTable := table
	if m.model.Schema != "" {
		pgTable = quotePGIdent(m.model.Schema) + "." + table
	}
	col, pk := quotePGIdent(value.colName), quotePGIdent(key.colName)
	pg := statement(pgTable, col, pk, "$1", "$2")
	my := statement(quoteMySQLIdent(m.tableName), quoteMySQLIdent(value.colName), quoteMySQLIdent(key.colName), "?", "?")
	sqlite := statement(table, col, pk, "?", "?")
	guard := ""
	if upsert {
		guard = "_, excluded := sets[0].Value.(query.ExcludedColumn); !excluded && "
	}
	w.line("\tif " + guard + "len(sets) == 1 && len(wheres) == 1 && sets[0].Field == " + value.colQuoted + " && wheres[0].Field == " + key.colQuoted + " && wheres[0].Operator == \"=\" {")
	w.line("\t\tvar stmt string")
	w.line("\t\tswitch a.client.dialect {")
	w.line("\t\tcase \"postgresql\":")
	w.line("\t\t\tstmt = " + pg)
	w.line("\t\tcase \"mysql\":")
	w.line("\t\t\tstmt = " + my)
	w.line("\t\tcase \"sqlite\":")
	w.line("\t\t\tstmt = " + sqlite)
	w.line("\t\t}")
	w.line("\t\tif stmt != \"\" {")
	w.line("\t\t\treturn a.client.execRowsAffected(ctx, \"" + m.model.Name + ".UpdateMany\", stmt, []any{driverArg(sets[0].Value), driverArg(wheres[0].Value)})")
	w.line("\t\t}")
	w.line("\t}")
}

func emitUpsert(w *codeWriter, mm *modelMeta, writableQuoteFn, encodeFn string) {
	name := mm.model.Name
	lower := mm.lowerName
	hasLists := len(mm.listFields) > 0
	w.line("\nvar " + lower + "UpsertKeys = " + upsertKeyLiterals(mm.model))
	// UpsertOne
	w.str("\n// UpsertOne creates or updates a single ")
	w.str(name)
	w.line(" record. where must be an")
	w.line("// equality or AND of equalities matching a unique key in create. update cannot")
	w.line("// change that key. An empty update returns the existing row on conflict.")
	w.str("func (a ")
	w.str(name)
	w.str("Actions) UpsertOne(ctx context.Context, where query.")
	w.str(name)
	w.str("WhereClause, create []query.")
	w.str(name)
	w.str("SetClause, update []query.")
	w.str(name)
	w.str("SetClause) (*model.")
	w.str(name)
	w.line(", error) {")
	w.line("\treturn a.upsertOne(ctx, where, create, update, nil, nil)")
	w.line("}")
	w.line("\n// UpsertOneExec returns affected rows without reading back the model.")
	params := "(ctx context.Context, where query." + name + "WhereClause, create, update []query." + name + "SetClause"
	w.line("func (a " + name + "Actions) UpsertOneExec" + params + ") (int64, error) {")
	w.line("\tvar n int64")
	w.line("\tif _, err := a.upsertOne(ctx, where, create, update, nil, &n); err != nil {")
	w.line("\t\treturn 0, err")
	w.line("\t}")
	w.line("\treturn n, nil")
	w.line("}")
	w.line("\n// UpsertOneIf inserts or conditionally updates. A skipped write returns nil, false, nil.")
	params += ", condition "
	w.line("func (a " + name + "Actions) UpsertOneIf" + params + "query." + name + "WhereClause) (*model." + name + ", bool, error) {")
	w.line("\titem, err := a.upsertOne(ctx, where, create, update, &condition, nil)")
	w.line("\treturn item, item != nil && err == nil, err")
	w.line("}")
	w.line("\nfunc (a " + name + "Actions) upsertOne" + params + "*query." + name + "WhereClause, affected *int64) (*model." + name + ", error) {")
	w.line("\tif len(create) == 0 {")
	w.str("\t\treturn nil, fmt.Errorf(\"")
	w.str(name)
	w.line(".UpsertOne: no create fields provided\")")
	w.line("\t}")
	if mm.hasAutoFill {
		w.str("\tcreate = fill")
		w.str(name)
		w.line("CUIDs(create)")
	}
	if len(mm.updatedAtFields) > 0 {
		w.line("\tif len(update) > 0 {")
		w.str("\t\tupdate = fill")
		w.str(name)
		w.line("UpdatedAt(update)")
		w.line("\t}")
	}
	w.line("\targIdx := len(create)")
	w.line("\tvar qb strings.Builder")
	w.line("\tqb.Grow(" + strconv.Itoa(len(mm.pgTableQuoted)+len(mm.pgColumnsCSVQuoted)+160) + ")")
	w.str("\twritePair(&qb, \"INSERT INTO \", quoted")
	w.str(name)
	w.line("Table(a.client))")
	// SQLite resolves the proposed row name case-insensitively, even when quoted.
	if strings.EqualFold(mm.tableName, "excluded") {
		w.line("\tif a.client.dialect != \"mysql\" {")
	} else {
		w.line("\tif condition != nil && a.client.dialect != \"mysql\" {")
	}
	w.line("\t\tqb.WriteString(\" AS gco_target\")")
	w.line("\t}")
	w.line("\tqb.WriteString(\" (\")")
	w.line("\targs := make([]any, 0, len(create)+len(update)+2)")
	w.line("\tfor i, s := range create {")
	w.line("\t\tif i > 0 {")
	w.line("\t\t\tqb.WriteString(\", \")")
	w.line("\t\t}")
	w.line("\t\tif _, excluded := s.Value.(query.ExcludedColumn); excluded {")
	w.line("\t\t\treturn nil, fmt.Errorf(\"SetExcluded cannot be used in INSERT\")")
	w.line("\t\t}")
	w.str("\t\tfield, err := ")
	w.str(writableQuoteFn)
	w.line("(a.client, s.Field)")
	w.line("\t\tif err != nil {")
	w.str("\t\t\treturn nil, fmt.Errorf(\"")
	w.str(name)
	w.line(".UpsertOne: %w\", err)")
	w.line("\t\t}")
	w.line("\t\tqb.WriteString(field)")
	if hasLists {
		w.str("\t\targs = append(args, encode")
		w.str(name)
		w.line("Value(a.client, s.Field, s.Value))")
	} else {
		w.line("\t\targs = append(args, driverArg(s.Value))")
	}
	w.line("\t}")
	w.line("\ta.client.appendValuesPlaceholders(&qb, len(create))")
	w.line("\tvar target *strings.Builder")
	w.line("\tif a.client.dialect != \"mysql\" {")
	w.line("\t\tqb.WriteString(\" ON CONFLICT (\")")
	w.line("\t\ttarget = &qb")
	w.line("\t}")
	w.line("\tvar conflictN int")
	w.line("\tif err := appendConflictCols(target, a.client, where, quote" + name + "Field, nil, &conflictN); err != nil {")
	w.line("\t\treturn nil, err")
	w.line("\t}")
	w.line("\tif err := checkUpsertTarget(where, create, update, condition != nil, " + lower + "UpsertKeys); err != nil {")
	w.line("\t\treturn nil, fmt.Errorf(\"" + name + ".UpsertOne: %w\", err)")
	w.line("\t}")
	w.line("\tif a.client.dialect == \"mysql\" {")
	w.line("\t\tvar guard string")
	w.line("\t\tvar guardArgs []any")
	w.line("\t\tif condition != nil {")
	w.line("\t\t\tvar err error")
	w.line("\t\t\tguard, guardArgs, err = upsertGuard(a.client, *condition, len(update), quote" + name + "Field, " + encodeFn + ")")
	w.line("\t\t\tif err != nil {")
	w.line("\t\t\t\treturn nil, err")
	w.line("\t\t\t}")
	w.line("\t\t}")
	w.line("\t\tvar ub strings.Builder")
	w.line("\t\tupdateArgs := make([]any, 0, len(update))")
	w.str("\t\tif err := append")
	w.str(name)
	w.line("Set(&ub, a.client, update, &argIdx, &updateArgs, false); err != nil {")
	w.str("\t\t\treturn nil, fmt.Errorf(\"")
	w.str(name)
	w.line(".UpsertOne: %w\", err)")
	w.line("\t\t}")
	w.line("\t\tvar wb strings.Builder")
	w.line("\t\tkeyArgs := make([]any, 0, 2)")
	w.str("\t\tif err := append")
	w.str(name)
	w.line("Condition(&wb, a.client, where, &argIdx, &keyArgs); err != nil {")
	w.line("\t\t\treturn nil, err")
	w.line("\t\t}")
	zeroAuto := "false"
	if column := mysqlAutoColumn(mm.model); column != "" {
		zeroAuto = "zeroAuto"
		w.line("\t\tzeroAuto, err := zeroAutoKey(where, " + column + ")")
		w.line("\t\tif err != nil {")
		w.line("\t\t\treturn nil, fmt.Errorf(\"" + name + ".UpsertOne: %w\", err)")
		w.line("\t\t}")
	}
	w.line("\t\tvar item model." + name)
	w.str("\t\tapplied, err := a.client.mysqlUpsert(ctx, quoted" + name + "Table(a.client), quoted" + name + "Columns(a.client), qb.String(), ub.String(), wb.String(), args, updateArgs, keyArgs, guard, guardArgs, " + zeroAuto + ", affected")
	if mm.scanDestsClient != "" {
		w.str(", ")
		w.str(mm.scanDestsClient)
	}
	w.line(")")
	w.line("\t\tif err != nil {")
	w.line("\t\t\treturn nil, fmt.Errorf(\"" + name + ".UpsertOne: %w\", err)")
	w.line("\t\t}")
	w.line("\t\tif !applied || affected != nil {")
	w.line("\t\t\treturn nil, nil")
	w.line("\t\t}")
	w.line("\t\treturn &item, nil")
	w.line("\t}")
	w.line("\tif condition != nil {")
	w.line("\t\tif err := checkUpsertIf(a.client.dialect, len(update)); err != nil {")
	w.line("\t\t\treturn nil, err")
	w.line("\t\t}")
	w.line("\t}")
	w.line("\tif len(update) > 0 {")
	w.line("\t\tqb.WriteString(\") DO UPDATE SET \")")
	w.str("\t\tif err := append")
	w.str(name)
	w.line("Set(&qb, a.client, update, &argIdx, &args, true); err != nil {")
	w.str("\t\t\treturn nil, fmt.Errorf(\"")
	w.str(name)
	w.line(".UpsertOne: %w\", err)")
	w.line("\t\t}")
	w.line("\t\tif condition != nil {")
	w.line("\t\t\tqb.WriteString(\" WHERE \")")
	w.line("\t\t\tif err := appendPredicate(&qb, a.client, *condition, &argIdx, &args, quote" + name + "Field, " + encodeFn + ", true); err != nil {")
	w.line("\t\t\t\treturn nil, fmt.Errorf(\"UpsertOneIf: %w\", err)")
	w.line("\t\t\t}")
	w.line("\t\t}")
	w.line("\t} else {")
	w.line("\t\tqb.WriteString(\") DO NOTHING\")")
	w.line("\t}")
	w.line("\tif affected != nil {")
	w.line("\t\treturn nil, a.client.execUpsert(ctx, \"" + name + ".UpsertOneExec\", qb.String(), args, affected)")
	w.line("\t}")
	w.line("\tif a.client.dialect == \"postgresql\" || a.client.dialect == \"sqlite\" {")
	w.str("\t\titem, err := a.execReturningOne(ctx, \"")
	w.str(name)
	w.line(".UpsertOne\", &qb, args)")
	w.line("\t\tif err != nil {")
	w.line("\t\t\treturn nil, err")
	w.line("\t\t}")
	w.line("\t\tif item != nil || condition != nil {")
	w.line("\t\t\treturn item, nil")
	w.line("\t\t}")
	w.line("\t\tif len(update) > 0 {")
	w.str("\t\t\treturn nil, fmt.Errorf(\"")
	w.str(name)
	w.line(".UpsertOne: %w\", a.client.dbError(sql.ErrNoRows))")
	w.line("\t\t}")
	w.line("\t\texisting, findErr := a.FindUnique(ctx, where)")
	w.line("\t\tif findErr != nil {")
	w.str("\t\t\treturn nil, fmt.Errorf(\"")
	w.str(name)
	w.line(".UpsertOne: load existing row: %w\", findErr)")
	w.line("\t\t}")
	w.line("\t\treturn existing, nil")
	w.line("\t}")
	w.line("\tif _, err := a.client.executor.ExecContext(ctx, qb.String(), args...); err != nil {")
	w.str("\t\treturn nil, fmt.Errorf(\"")
	w.str(name)
	w.line(".UpsertOne: %w\", a.client.dbError(err))")
	w.line("\t}")
	w.line("\treturn a.FindUnique(ctx, where)")
	w.line("}")
}

func emitDeleteAndCount(w *codeWriter, mm *modelMeta, encodeFn string) {
	name := mm.model.Name
	// DeleteOne
	w.str("\n// DeleteOne deletes at most one ")
	w.str(name)
	w.line(" record matching the where clause.")
	w.str("func (a ")
	w.str(name)
	w.str("Actions) DeleteOne(ctx context.Context, where query.")
	w.str(name)
	w.str("WhereClause) (*model.")
	w.str(name)
	w.line(", error) {")
	w.line("\tvar qb strings.Builder")
	w.line("\tqb.Grow(" + strconv.Itoa(128+len(mm.pgColumnsCSVQuoted)) + ")")
	w.str("\twritePair(&qb, \"DELETE FROM \", quoted")
	w.str(name)
	w.line("Table(a.client))")
	w.line("\targIdx := 0")
	w.line("\targs := make([]any, 0, 2)")
	w.str("\tif err := append")
	w.str(name)
	w.line("SingleRowWhere(&qb, a.client, where, &argIdx, &args); err != nil {")
	w.str("\t\treturn nil, fmt.Errorf(\"")
	w.str(name)
	w.line(".DeleteOne: %w\", err)")
	w.line("\t}")
	w.str("\treturn a.execReturningOne(ctx, \"")
	w.str(name)
	w.line(".DeleteOne\", &qb, args)")
	w.line("}")

	// DeleteMany
	w.line("")
	w.str("func (a ")
	w.str(name)
	w.str("Actions) DeleteMany(ctx context.Context, wheres ...query.")
	w.str(name)
	w.line("WhereClause) (int64, error) {")
	w.line("\tvar qb strings.Builder")
	w.str("\twritePair(&qb, \"DELETE FROM \", quoted")
	w.str(name)
	w.line("Table(a.client))")
	w.line("\treturn execMany(ctx, a.client, \"" + name + ".DeleteMany\", &qb, wheres, 0, nil, quote" + name + "Field, " + encodeFn + ")")
	w.line("}")

	// Count
	w.line("")
	w.str("func (a ")
	w.str(name)
	w.str("Actions) Count(ctx context.Context, wheres ...query.")
	w.str(name)
	w.line("WhereClause) (int64, error) {")
	w.line("\tvar qb strings.Builder")
	w.str("\twritePair(&qb, \"SELECT COUNT(*) FROM \", quoted")
	w.str(name)
	w.line("Table(a.client))")
	w.line("\targIdx := 0")
	w.line("\tvar args []any")
	w.str("\tif err := append")
	w.str(name)
	w.line("Where(&qb, a.client, \" WHERE \", wheres, &argIdx, &args); err != nil {")
	w.str("\t\treturn 0, fmt.Errorf(\"")
	w.str(name)
	w.line(".Count: %w\", err)")
	w.line("\t}")
	w.str("\treturn a.client.queryCount(ctx, \"")
	w.str(name)
	w.line(".Count\", qb.String(), args)")
	w.line("}")
}

func emitAggregate(w *codeWriter, mm *modelMeta) {
	name := mm.model.Name
	// Aggregate & AggregateWhere
	w.line("")
	w.str("func (a ")
	w.str(name)
	w.str("Actions) Aggregate(ctx context.Context, opts ...query.")
	w.str(name)
	w.str("AggregateOption) (*query.")
	w.str(name)
	w.line("AggregateResult, error) {")
	w.line("\treturn a.AggregateWhere(ctx, nil, opts...)")
	w.line("}")

	w.line("\n// AggregateWhere filters rows before aggregation. AVG/SUM use float64. MIN/MAX preserve Bytes.")
	w.str("func (a ")
	w.str(name)
	w.str("Actions) AggregateWhere(ctx context.Context, wheres []query.")
	w.str(name)
	w.str("WhereClause, opts ...query.")
	w.str(name)
	w.str("AggregateOption) (*query.")
	w.str(name)
	w.line("AggregateResult, error) {")
	w.line("\tvar qb strings.Builder")
	w.line("\tqb.Grow(32)")
	w.line("\tqb.WriteString(\"SELECT COUNT(*)\")")
	w.line("\tfns, aggFields, err := appendAggregates(&qb, a.client, opts, quote" + name + "Field)")
	w.line("\tif err != nil {")
	w.line("\t\treturn nil, err")
	w.line("\t}")
	w.str("\twritePair(&qb, \" FROM \", quoted")
	w.str(name)
	w.line("Table(a.client))")
	w.line("\targIdx := 0")
	w.line("\tvar args []any")
	w.str("\tif err := append")
	w.str(name)
	w.line("Where(&qb, a.client, \" WHERE \", wheres, &argIdx, &args); err != nil {")
	w.str("\t\treturn nil, fmt.Errorf(\"")
	w.str(name)
	w.line(".Aggregate: %w\", err)")
	w.line("\t}")
	w.str("\tcount, avg, sum, minVals, maxVals, err := a.client.scanAggregate(ctx, \"")
	w.str(name)
	w.line(".Aggregate\", qb.String(), args, fns, aggFields, " + binaryColumns(mm.model) + ")")
	w.line("\tif err != nil {")
	w.line("\t\treturn nil, err")
	w.line("\t}")
	w.str("\treturn &query.")
	w.str(name)
	w.line("AggregateResult{Count: count, Avg: avg, Sum: sum, Min: minVals, Max: maxVals}, nil")
	w.line("}")
}

func emitGroupBy(w *codeWriter, mm *modelMeta, encodeFn string) {
	name := mm.model.Name
	w.line("\n// ScanGroupCounts scans each group into dest before calling visit with COUNT(*).")
	w.line("func (a " + name + "Actions) ScanGroupCounts(ctx context.Context, fields []string, wheres []query." + name + "WhereClause, dest []any, visit func(int64) error) error {")
	w.line("\treturn scanGroupCounts(ctx, a.client, quoted" + name + "Table(a.client), fields, wheres, dest, visit, quote" + name + "Field, " + encodeFn + ")")
	w.line("}")
	// GroupBy & GroupByWhere
	w.line("")
	w.str("func (a ")
	w.str(name)
	w.str("Actions) GroupBy(ctx context.Context, fields []string, opts ...query.")
	w.str(name)
	w.str("AggregateOption) ([]query.")
	w.str(name)
	w.line("GroupByResult, error) {")
	w.line("\treturn a.GroupByWhere(ctx, fields, nil, opts...)")
	w.line("}")

	w.line("")
	w.str("func (a ")
	w.str(name)
	w.str("Actions) GroupByWhere(ctx context.Context, fields []string, wheres []query.")
	w.str(name)
	w.str("WhereClause, opts ...query.")
	w.str(name)
	w.str("AggregateOption) ([]query.")
	w.str(name)
	w.line("GroupByResult, error) {")
	w.line("\tvar qb strings.Builder")
	w.line("\tgroupFields, err := appendGroupFields(&qb, a.client, fields, quote" + name + "Field)")
	w.line("\tif err != nil {")
	w.line("\t\treturn nil, err")
	w.line("\t}")
	w.line("\tfns, aggFields, err := appendAggregates(&qb, a.client, opts, quote" + name + "Field)")
	w.line("\tif err != nil {")
	w.line("\t\treturn nil, err")
	w.line("\t}")
	w.str("\twritePair(&qb, \" FROM \", quoted")
	w.str(name)
	w.line("Table(a.client))")
	w.line("\targIdx := 0")
	w.line("\tvar args []any")
	w.str("\tif err := append")
	w.str(name)
	w.line("Where(&qb, a.client, \" WHERE \", wheres, &argIdx, &args); err != nil {")
	w.str("\t\treturn nil, fmt.Errorf(\"")
	w.str(name)
	w.line(".GroupBy: %w\", err)")
	w.line("\t}")
	w.line("\twritePair(&qb, \" GROUP BY \", groupFields)")
	w.str("\tresults := []query.")
	w.str(name)
	w.line("GroupByResult{}")
	w.str("\tif err := a.client.scanGroupBy(ctx, \"")
	w.str(name)
	w.line(".GroupBy\", qb.String(), args, fields, fns, aggFields, " + binaryColumns(mm.model) + ", func(group map[string]any, count int64, avg, sum map[string]*float64, minVals, maxVals map[string]any) {")
	w.str("\t\tresults = append(results, query.")
	w.str(name)
	w.line("GroupByResult{Group: group, Count: count, Avg: avg, Sum: sum, Min: minVals, Max: maxVals})")
	w.line("\t}); err != nil {")
	w.line("\t\treturn nil, err")
	w.line("\t}")
	w.line("\treturn results, nil")
	w.line("}")
}

func emitBulkKeyTime(w *codeWriter, fm *fieldMeta) {
	nt := fm.field.NativeType
	if nt != nil && len(nt.Args) == 1 {
		if precision, err := strconv.Atoi(nt.Args[0]); err == nil && precision >= 0 && precision <= 6 {
			w.line("\ttime" + fm.goName + " := bulkKeyTime(ctx, time.Second/1" + strings.Repeat("0", precision) + ")")
			return
		}
	}
	// The default MySQL mapping is DATETIME(3). Explicit DATETIME and
	// TIMESTAMP without precision use whole seconds.
	mysql := "time.Millisecond"
	if nt != nil && (nt.Name == "DateTime" || nt.Name == "Timestamp") {
		mysql = "time.Second"
	}
	step := "step" + fm.goName
	w.line("\t" + step + " := time.Microsecond")
	w.line("\tif c.dialect == \"mysql\" {")
	w.line("\t\t" + step + " = " + mysql)
	w.line("\t}")
	w.line("\ttime" + fm.goName + " := bulkKeyTime(ctx, " + step + ")")
}

// Only server defaults can change a row's INSERT column or placeholder list.
func (m *modelMeta) fixedBulk() bool {
	for _, f := range m.writableFields {
		if f.hasDBDefault && !f.isCUID && !f.isUpdatedAt {
			return false
		}
	}
	return len(m.writableFields) != 0
}

func emitFixedBulk(w *codeWriter, m *modelMeta) {
	width := len(m.writableFields)
	row := "(" + strings.Repeat("?, ", width-1) + "?)"
	if m.model.Schema == "" {
		w.line("\tprefix := c.pickQuote(" + m.pgInsertPrefixQuoted + ", " + m.myInsertPrefixQuoted + ")")
	} else {
		w.line("\tprefix := c.pickDialect(" + m.pgInsertPrefixQuoted + ", " + m.myInsertPrefixQuoted + ", " + m.sqliteInsertQuoted + ")")
	}
	w.line("\tsuffix := c.bulkInsertSuffix(" + m.firstMyWritableQuoted + ", b.conflictDoNothing, b.conflictColumns, returningColumns)")
	w.line("\treturn c.fixedBulk(len(b.data), " + strconv.Itoa(width) + ", b.batchSize, prefix, " + strconv.Quote(row) + ", suffix, func(args []any, i int) []any {")
	w.line("\t\td := &b.data[i]")
	w.str("\t\treturn append(args")
	for _, f := range m.writableFields {
		w.str(", " + bulkRequiredArgExpr(f, "c.dialect"))
	}
	w.line(")")
	w.line("\t}, fn)")
	w.line("}")
}

// emitBulkCreateEachBatch emits a streaming batch generator for BulkCreate
// that writes directly from CreateInput structs into a reused SQL builder and
// argument slice, avoiding intermediate [][]any / [][]bool per-row allocations.
func emitBulkCreateEachBatch(w *codeWriter, mm *modelMeta) {
	name := mm.model.Name
	wCount := len(mm.writableFields)

	w.str("\nfunc (b ")
	w.str(name)
	w.line("CreateManyBuilder) eachBatch(ctx context.Context, returningColumns []string, fn func(q string, args []any) error) error {")
	w.line("\tc := b.action.client")
	sharedTime := false
	for _, fm := range mm.updatedAtFields {
		if !fm.keyTimestamp {
			sharedTime = true
			continue
		}
		emitBulkKeyTime(w, fm)
	}
	if sharedTime {
		w.line("\tvar batchNow any")
	}
	if wCount == 0 {
		w.str("\ttable := quoted")
		w.str(name)
		w.line("Table(c)")
		w.line("\tvar q string")
		w.line("\tswitch c.dialect {")
		w.line("\tcase \"sqlite\":")
		w.line("\t\tvar err error")
		w.line("\t\tq, err = sqliteDefaultInsert(table, " + strconv.Quote(sqliteRowID(mm.model)) + ", c.bulkInsertSuffix(\"\", b.conflictDoNothing, b.conflictColumns, returningColumns), b.conflictDoNothing)")
		w.line("\t\tif err != nil {")
		w.line("\t\t\treturn err")
		w.line("\t\t}")
		w.line("\tcase \"mysql\":")
		w.line("\t\tq = \"INSERT INTO \" + table + \" () VALUES ()\" + c.bulkInsertSuffix(\"\", b.conflictDoNothing, b.conflictColumns, returningColumns)")
		w.line("\tdefault:")
		w.line("\t\tq = \"INSERT INTO \" + table + \" DEFAULT VALUES\" + c.bulkInsertSuffix(\"\", b.conflictDoNothing, b.conflictColumns, returningColumns)")
		w.line("\t}")
		w.line("\tfor range b.data {")
		w.line("\t\tif err := fn(q, nil); err != nil {")
		w.line("\t\t\treturn err")
		w.line("\t\t}")
		w.line("\t}")
		w.line("\treturn nil")
		w.line("}")
		return
	}

	if mm.fixedBulk() {
		emitFixedBulk(w, mm)
		return
	}

	// SQLite branch: group consecutive rows sharing the same provided-column bitmask.
	w.line("\tif c.dialect == \"sqlite\" {")
	if wCount <= 64 {
		w.str("\t\tpgCols := []string{")
		for i, fm := range mm.writableFields {
			if i > 0 {
				w.str(", ")
			}
			w.str(fm.pgColQuoted)
		}
		w.line("}")
		var alwaysMask uint64
		for i, fm := range mm.writableFields {
			if !fm.hasDBDefault || fm.isCUID || fm.isUpdatedAt {
				alwaysMask |= 1 << uint(i)
			}
		}
		w.line("\t\tmaskAt := func(r int) uint64 {")
		w.line("\t\t\td := &b.data[r]")
		w.str("\t\t\tmask := uint64(")
		w.str(strconv.FormatUint(alwaysMask, 10))
		w.line(")")
		for i, fm := range mm.writableFields {
			if fm.hasDBDefault && !fm.isCUID && !fm.isUpdatedAt {
				w.str("\t\t\tif d.")
				w.str(fm.goName)
				w.line(" != nil {")
				w.str("\t\t\t\tmask |= 1 << ")
				w.int(i)
				w.byte('\n')
				w.line("\t\t\t}")
			}
		}
		if alwaysMask == (uint64(1)<<uint(wCount))-1 {
			w.line("\t\t\t_ = d")
		}
		w.line("\t\t\treturn mask")
		w.line("\t\t}")
		w.line("\t\twriteRow := func(qb *strings.Builder, args []any, r int, mask uint64) []any {")
		w.line("\t\t\td := &b.data[r]")
		w.line("\t\t\tfirst := true")
		for i, fm := range mm.writableFields {
			if fm.hasDBDefault && !fm.isCUID && !fm.isUpdatedAt {
				w.str("\t\t\tif mask&(1<<")
				w.int(i)
				w.line(") != 0 {")
				w.str("\t\t\t\targs, first = appendSQLiteVal(qb, args, first, ")
				w.str(bulkDefaultArgExpr(fm, "\"sqlite\""))
				w.line(")")
				w.line("\t\t\t}")
			} else {
				w.str("\t\t\targs, first = appendSQLiteVal(qb, args, first, ")
				w.str(bulkRequiredArgExpr(fm, "\"sqlite\""))
				w.line(")")
			}
		}
		w.line("\t\t\t_ = first")
		w.line("\t\t\treturn args")
		w.line("\t\t}")
		w.str("\t\treturn c.sqliteBulkBatches(len(b.data), quoted")
		w.str(name)
		w.line("Table(c), " + strconv.Quote(sqliteRowID(mm.model)) + ", pgCols, b.batchSize, b.conflictDoNothing, b.conflictColumns, returningColumns, maskAt, writeRow, fn)")
	} else {
		w.line("\t\trows := make([][]any, len(b.data))")
		w.line("\t\tprovided := make([][]bool, len(b.data))")
		w.line("\t\tfor i, d := range b.data {")
		w.line("\t\t\tvalues := make([]any, " + strconv.Itoa(wCount) + ")")
		w.line("\t\t\tset := make([]bool, " + strconv.Itoa(wCount) + ")")
		for i, fm := range mm.writableFields {
			idx := strconv.Itoa(i)
			assign := "values[" + idx + "], set[" + idx + "] = "
			if fm.hasDBDefault && !fm.isCUID && !fm.isUpdatedAt {
				value := "*d." + fm.goName
				if fm.isList {
					value = "listValue{dialect: c.dialect, list: " + value + "}"
				}
				w.line("\t\t\tif d." + fm.goName + " != nil {")
				w.line("\t\t\t\t" + assign + value + ", true")
				w.line("\t\t\t}")
			} else {
				w.line("\t\t\t" + assign + bulkRequiredArgExpr(fm, "c.dialect") + ", true")
			}
		}
		w.line("\t\t\trows[i], provided[i] = values, set")
		w.line("\t\t}")
		w.str("\t\tcolumns := []string{")
		w.str(mm.writableColNamesCSV)
		w.line("}")
		w.str("\t\tstmts, err := c.buildBulkInsert(quoted")
		w.str(name)
		w.line("Table(c), " + strconv.Quote(sqliteRowID(mm.model)) + ", columns, rows, provided, b.batchSize, b.conflictDoNothing, b.conflictColumns, returningColumns)")
		w.line("\t\tif err != nil {")
		w.line("\t\t\treturn err")
		w.line("\t\t}")
		w.line("\t\tfor _, stmt := range stmts {")
		w.line("\t\t\tif err := fn(stmt.query, stmt.args); err != nil {")
		w.line("\t\t\t\treturn err")
		w.line("\t\t\t}")
		w.line("\t\t}")
		w.line("\t\treturn nil")
	}
	w.line("\t}")

	// PostgreSQL / MySQL branch: pre-computed INSERT prefix + single reused builder & args slice.
	w.str("\tprefix := c.pickQuote(")
	w.str(mm.pgInsertPrefixQuoted)
	w.str(", ")
	w.str(mm.myInsertPrefixQuoted)
	w.line(")")
	w.str("\tsuffix := c.bulkInsertSuffix(")
	w.str(mm.firstMyWritableQuoted)
	w.line(", b.conflictDoNothing, b.conflictColumns, returningColumns)")
	w.line("\treturn c.standardBulkBatches(len(b.data), " + strconv.Itoa(wCount) + ", prefix, suffix, b.batchSize, func(qb *strings.Builder, argIdx int, args []any, r int) (int, []any) {")
	w.line("\t\td := &b.data[r]")
	for i, fm := range mm.writableFields {
		comma := "false"
		if i > 0 {
			comma = "true"
		}
		if fm.hasDBDefault && !fm.isCUID && !fm.isUpdatedAt {
			w.str("\t\tif d.")
			w.str(fm.goName)
			w.line(" == nil {")
			if i > 0 {
				w.line("\t\t\tqb.WriteString(\", DEFAULT\")")
			} else {
				w.line("\t\t\tqb.WriteString(\"DEFAULT\")")
			}
			w.line("\t\t} else {")
			w.str("\t\t\targIdx, args = c.appendBulkVal(qb, ")
			w.str(comma)
			w.str(", argIdx, args, ")
			w.str(bulkDefaultArgExpr(fm, "c.dialect"))
			w.line(")")
			w.line("\t\t}")
		} else {
			w.str("\t\targIdx, args = c.appendBulkVal(qb, ")
			w.str(comma)
			w.str(", argIdx, args, ")
			w.str(bulkRequiredArgExpr(fm, "c.dialect"))
			w.line(")")
		}
	}
	w.line("\t\treturn argIdx, args")
	w.line("\t}, fn)")
	w.line("}")
}

func bulkDefaultArgExpr(fm *fieldMeta, dialectExpr string) string {
	switch {
	case fm.isList:
		return "listValue{dialect: " + dialectExpr + ", list: *d." + fm.goName + "}"
	case fm.field.Type == ir.FieldKindScalar && (fm.field.ScalarType == "Int" || fm.field.ScalarType == "SmallInt"):
		return "int64(*d." + fm.goName + ")"
	case fm.field.Type == ir.FieldKindEnum:
		return "string(*d." + fm.goName + ")"
	default:
		return "*d." + fm.goName
	}
}

func bulkRequiredArgExpr(fm *fieldMeta, dialectExpr string) string {
	switch {
	case fm.isCUID:
		if fm.field.IsOptional {
			return "resolveOptCUID(d." + fm.goName + ")"
		}
		return "resolveCUID(d." + fm.goName + ")"
	case fm.keyTimestamp:
		return "time" + fm.goName + "(d." + fm.goName + ")"
	case fm.isUpdatedAt:
		return "resolveUpdatedAtAny(d." + fm.goName + ", &batchNow)"
	case fm.isList:
		return "listValue{dialect: " + dialectExpr + ", list: d." + fm.goName + "}"
	case fm.createGoType == "int" || fm.createGoType == "int16":
		return "int64(d." + fm.goName + ")"
	case fm.field.Type == ir.FieldKindEnum && !strings.HasPrefix(fm.createGoType, "*"):
		return "string(d." + fm.goName + ")"
	case fm.createGoType == "*string" || fm.createGoType == "*int" || fm.createGoType == "*int64" || fm.createGoType == "*bool":
		return "driverArg(d." + fm.goName + ")"
	default:
		return "d." + fm.goName
	}
}

const bindLimitHelper = `
func (c *Client) quoteIdentifier(name string) string {
	if c.dialect == "mysql" {
		return "\x60" + strings.ReplaceAll(name, "\x60", "\x60\x60") + "\x60"
	}
	return "\"" + strings.ReplaceAll(name, "\"", "\"\"") + "\""
}
` + maxBindParamsHelper

const sqliteLimitOption = `// WithSQLiteMaxBindParams lowers the SQLite bulk and relation batch limit.
func WithSQLiteMaxBindParams(n int) Option {
	return func(c *Client) { c.sqliteLimit = n }
}

`

const maxBindParamsHelper = `
func (c *Client) maxBindParams() int {
	if c.dialect == "sqlite" {
		if n := c.sqliteLimit; n > 0 && n < 32766 {
			return n
		}
		return 32766
	}
	return 65535
}
`

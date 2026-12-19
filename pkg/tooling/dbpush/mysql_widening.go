package dbpush

import (
	"database/sql"
	"strconv"
	"strings"

	"github.com/arsfy/gcorm/pkg/schema/ir"
	"github.com/arsfy/gcorm/pkg/tooling/migrate"
)

// Keep narrower SQL types distinct from the defaults used by GCORM.
var mysqlTypeNames = map[string]string{
	"tinyint": "TinyInt", "smallint": "SmallInt", "mediumint": "MediumInt", "int": "Int", "bigint": "BigInt",
	"float": "Float", "double": "Double", "decimal": "Decimal",
	"date": "Date", "time": "Time", "datetime": "DateTime", "timestamp": "Timestamp",
	"varchar": "VarChar", "char": "Char",
	"tinytext": "TinyText", "text": "Text", "mediumtext": "MediumText", "longtext": "LongText",
	"tinyblob": "TinyBlob", "blob": "Blob", "mediumblob": "MediumBlob", "longblob": "LongBlob",
}

var mysqlIntegerWidths = map[string]int{"TinyInt": 8, "SmallInt": 16, "MediumInt": 24, "Int": 32, "BigInt": 64}

func mysqlDeclaredType(columnType string) *ir.NativeType {
	lower := strings.ToLower(strings.TrimSpace(columnType))
	unsigned := strings.HasSuffix(lower, " unsigned")
	base, args, hasArgs := strings.Cut(strings.TrimSuffix(lower, " unsigned"), "(")
	name := mysqlTypeNames[base]
	if name == "" || hasArgs && !strings.HasSuffix(args, ")") {
		return nil
	}
	if mysqlIntegerWidths[name] != 0 {
		// Integer display widths do not change the stored range.
		if unsigned {
			name = "Unsigned" + name
		}
		return &ir.NativeType{Name: name}
	}
	if unsigned {
		return nil // Unsigned floating point and decimal are not modeled.
	}
	nt := &ir.NativeType{Name: name}
	if hasArgs {
		nt.Args = strings.Split(strings.TrimSuffix(args, ")"), ",")
		for i := range nt.Args {
			nt.Args[i] = strings.TrimSpace(nt.Args[i])
		}
	}
	return nt
}

func mysqlNativeType(columnType, scalar string) *ir.NativeType {
	nt := mysqlDeclaredType(columnType)
	if nt == nil {
		return nil
	}
	switch scalar {
	case "Int", "SmallInt", "BigInt":
		if nt.Name == scalar {
			return nil
		}
	case "Float":
		if nt.Name == "Double" && len(nt.Args) == 0 {
			return nil
		}
	case "DateTime":
		if strings.EqualFold(columnType, "datetime(3)") {
			return nil
		}
	case "Decimal":
		if strings.EqualFold(columnType, "decimal(65,30)") {
			return nil
		}
	case "String":
		if strings.EqualFold(columnType, "varchar(255)") {
			return nil
		}
	case "Bytes":
		if nt.Name == "LongBlob" {
			return nil
		}
	case "Boolean", "UUID":
		return nil
	}
	return nt
}

// Match explicit annotations even when they spell the scalar's default SQL type.
func applyMySQLColumnType(f *ir.Field, columnType string, target *ir.Field) {
	f.NativeType = mysqlNativeType(columnType, f.ScalarType)
	if target == nil || target.Type != ir.FieldKindScalar || target.NativeType == nil {
		return
	}
	actual := mysqlDeclaredType(columnType)
	if actual == nil {
		return
	}
	expected := mysqlDeclaredType(migrate.DDLGenerator{Dialect: "mysql"}.NativeTypeSQL(target.NativeType))
	if expected != nil && actual.Name == expected.Name && mysqlTypeArgsEqual(actual, expected) {
		f.NativeType, f.ScalarType = target.NativeType, target.ScalarType
	} else if actual.Name == "VarChar" && target.NativeType.Name == "VarChar" {
		f.NativeType = actual
	}
}

func mysqlTypeArgsEqual(a, b *ir.NativeType) bool {
	switch a.Name {
	case "Decimal":
		p, s, ok := mysqlDecimalBounds(a)
		q, t, valid := mysqlDecimalBounds(b)
		return ok && valid && p == q && s == t
	case "DateTime", "Timestamp", "Time":
		return mysqlTimePrecision(a) == mysqlTimePrecision(b)
	}
	return strings.Join(a.Args, ",") == strings.Join(b.Args, ",")
}

func mysqlStorageType(f *ir.Field) *ir.NativeType {
	if f.NativeType != nil {
		return f.NativeType
	}
	switch f.ScalarType {
	case "Float":
		return &ir.NativeType{Name: "Double"}
	case "Bytes":
		return &ir.NativeType{Name: "LongBlob"}
	case "DateTime":
		return &ir.NativeType{Name: "DateTime", Args: []string{"3"}}
	case "Decimal":
		return &ir.NativeType{Name: "Decimal", Args: []string{"65", "30"}}
	}
	return &ir.NativeType{Name: f.ScalarType}
}

func mysqlDecimalBounds(nt *ir.NativeType) (int, int, bool) {
	if len(nt.Args) == 0 {
		return 10, 0, true
	}
	p, s, ok := decimalBounds(nt)
	return p, s, ok && p <= 65 && s <= 30 && s <= p
}

func mysqlTimePrecision(nt *ir.NativeType) int {
	if len(nt.Args) == 0 {
		return 0
	}
	p, err := strconv.Atoi(nt.Args[0])
	if len(nt.Args) != 1 || err != nil || p < 0 || p > 6 {
		return -1
	}
	return p
}

func mysqlTypeWidening(from, to *ir.Field) bool {
	old, next := mysqlStorageType(from), mysqlStorageType(to)
	oldBase, oldUnsigned := strings.CutPrefix(old.Name, "Unsigned")
	newBase, newUnsigned := strings.CutPrefix(next.Name, "Unsigned")
	if bits := mysqlIntegerWidths[oldBase]; bits > 0 {
		// A wider signed type also contains the entire smaller unsigned range.
		return mysqlIntegerWidths[newBase] > bits && (oldUnsigned || !newUnsigned)
	}
	if from.ScalarType != to.ScalarType {
		return false
	}
	switch old.Name {
	case "Float":
		return next.Name == "Double" && len(old.Args) == 0 && len(next.Args) == 0
	case "Decimal":
		if next.Name != "Decimal" {
			return false
		}
		p, s, ok := mysqlDecimalBounds(old)
		q, t, valid := mysqlDecimalBounds(next)
		return ok && valid && decimalWidens(p, s, q, t)
	case "DateTime", "Timestamp", "Time":
		p := mysqlTimePrecision(old)
		return next.Name == old.Name && p >= 0 && mysqlTimePrecision(next) > p
	}
	return mysqlLobWidens(old.Name, next.Name, "Text") || mysqlLobWidens(old.Name, next.Name, "Blob")
}

func mysqlLobWidens(old, next, family string) bool {
	switch old {
	case "Tiny" + family:
		return next == family || next == "Medium"+family || next == "Long"+family
	case family:
		return next == "Medium"+family || next == "Long"+family
	case "Medium" + family:
		return next == "Long"+family
	}
	return false
}

// MySQL MODIFY replaces the entire definition. Require review if attributes
// that GCORM does not render could be lost during an otherwise safe change.
type mysqlColumnReviews map[*ir.Field]string

func (reviews mysqlColumnReviews) modifiedColumns(cs *migrate.Changeset) []string {
	var risks []string
	for _, c := range cs.Changes {
		switch c.Type {
		case migrate.AlterType, migrate.AlterNull:
			if name, ok := reviews[c.OldField]; ok {
				risks = append(risks, "  - MODIFY "+name+" [unmodeled column attributes]")
			}
		case migrate.AlterEnum:
			for field, name := range reviews {
				if field.Type == ir.FieldKindEnum && field.EnumType == c.Model {
					risks = append(risks, "  - MODIFY "+name+" [enum column requires review]")
				}
			}
		}
	}
	return risks
}

func mysqlUnmodeledColumn(columnType, extra string, def sql.NullString, f *ir.Field) bool {
	switch strings.ToLower(extra) {
	case "", "auto_increment":
	case "default_generated":
		if f.Default == nil || !f.Default.IsFunction || f.Default.FuncName != "now" {
			return true
		}
	default:
		return true
	}
	if def.Valid && strings.TrimSpace(def.String) == "" {
		return true
	}
	if f.Type == ir.FieldKindEnum {
		return false
	}
	if columnType == "json" {
		return false
	}
	nt := mysqlDeclaredType(columnType)
	return nt == nil || (nt.Name == "Double" || nt.Name == "Float") && len(nt.Args) > 0
}

func sameMySQLEnumLabels(e *ir.Enum, labels []string) bool {
	if len(e.Values) != len(labels) {
		return false
	}
	for i, v := range e.Values {
		label := v.DBName
		if label == "" {
			label = v.Name
		}
		if labels[i] != label {
			return false
		}
	}
	return true
}

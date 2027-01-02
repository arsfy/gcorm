package dialect

import (
	"context"
	"database/sql"
	"database/sql/driver"
	stderrors "errors"
	"reflect"
	"strconv"
	"strings"

	"github.com/arsfy/gcorm/pkg/runtime"
	gcoerr "github.com/arsfy/gcorm/pkg/runtime/errors"
	"github.com/arsfy/gcorm/pkg/runtime/sqlbuilder"
)

// MySQL implements the runtime.Dialect interface for MySQL databases.
type MySQL struct{}

func (MySQL) Name() string { return "mysql" }

func (MySQL) Placeholder(_ int) string { return "?" }

func (MySQL) QuoteIdent(parts ...string) string {
	return sqlbuilder.QuoteIdent("mysql", parts...)
}

func (MySQL) SupportsReturning() bool { return false }

func (MySQL) SupportsSchemas() bool { return true }

func (MySQL) RewriteLimitOffset(limit, offset *int) string {
	var sb strings.Builder
	if limit != nil {
		sb.WriteString("LIMIT ")
		sb.WriteString(strconv.Itoa(*limit))
	} else if offset != nil {
		// MySQL does not allow OFFSET without LIMIT. The documented maximum
		// unsigned BIGINT value represents an effectively unbounded limit.
		sb.WriteString("LIMIT 18446744073709551615")
	}
	if offset != nil {
		if sb.Len() > 0 {
			sb.WriteByte(' ')
		}
		sb.WriteString("OFFSET ")
		sb.WriteString(strconv.Itoa(*offset))
	}
	return sb.String()
}

// User signals and invalid CHECK definitions are not row violations,
// even if a wrapper adds text like "constraint failed".
func skipMySQLFallback(code uint16) bool {
	switch code {
	case 1644, 3814, 3820, 3822:
		return true
	}
	return false
}

func (MySQL) ClassifyError(err error) *runtime.DBError {
	if err == nil {
		return nil
	}

	if stderrors.Is(err, sql.ErrNoRows) {
		return gcoerr.Wrap(err, gcoerr.CodeNotFound, "record not found")
	}
	if stderrors.Is(err, context.DeadlineExceeded) {
		return gcoerr.Wrap(err, gcoerr.CodeTimeout, "query timeout")
	}
	if stderrors.Is(err, driver.ErrBadConn) {
		return gcoerr.Wrap(err, gcoerr.CodeConnectionError, "connection error")
	}

	// Prefer structured MySQL driver error numbers (*mysql.MySQLError.Number)
	// without importing a specific MySQL driver into pkg/runtime/dialect.
	driverCode, driverMsg, hasDriver := mysqlErrorFromDriver(err)
	if hasDriver {
		if skipMySQLFallback(driverCode) {
			return nil
		}
		if classified := classifyMySQLCode(err, driverCode, driverMsg); classified != nil {
			return classified
		}
		return classifyMySQLMessage(err, driverMsg)
	}

	msg := err.Error()
	if code, ok := extractMySQLErrorNumber(msg); ok {
		if skipMySQLFallback(code) {
			return nil
		}
		if classified := classifyMySQLCode(err, code, msg); classified != nil {
			return classified
		}
	}

	return classifyMySQLMessage(err, msg)
}

func classifyMySQLMessage(err error, original string) *runtime.DBError {
	msg := maskMySQLQuotes(original)
	switch {
	case containsAny(msg, "duplicate entry"):
		e := gcoerr.Wrap(err, gcoerr.CodeUniqueViolation, "unique constraint violated")
		if k := extractBetweenQuotes(original, "for key"); k != "" {
			e = e.WithMeta("constraint", k)
		}
		return e

	case containsAny(msg, "foreign key constraint fails"):
		e := gcoerr.Wrap(err, gcoerr.CodeForeignKeyViolation, "foreign key constraint violated")
		if c := extractBetweenQuotes(original, "constraint"); c != "" {
			e = e.WithMeta("constraint", c)
		}
		return e

	case containsAny(msg, "cannot be null"):
		return gcoerr.Wrap(err, gcoerr.CodeNotNullViolation, "not-null constraint violated")

	case mysqlCheckViolation(msg):
		return gcoerr.Wrap(err, gcoerr.CodeCheckViolation, "check constraint violated")

	case containsAny(msg, "deadlock found when trying to get lock", "deadlock detected"):
		return gcoerr.Wrap(err, gcoerr.CodeDeadlock, "deadlock detected")

	case containsAny(msg, "lock wait timeout"):
		return gcoerr.Wrap(err, gcoerr.CodeTimeout, "lock wait timeout")

	case containsAny(msg, "data too long"):
		return gcoerr.Wrap(err, gcoerr.CodeDataTruncation, "data truncation")

	case containsAny(msg, "out of range value"):
		return gcoerr.Wrap(err, gcoerr.CodeNumericOutOfRange, "numeric value out of range")

	case containsAny(msg, "incorrect integer value", "incorrect datetime value", "incorrect string value"):
		return gcoerr.Wrap(err, gcoerr.CodeInvalidTextRepresentation, "invalid input value")

	case containsAny(msg, "mysql server has gone away", "can't connect to mysql server", "can't connect to local mysql server", "lost connection to mysql server"):
		return gcoerr.Wrap(err, gcoerr.CodeConnectionError, "connection error")
	}

	return nil
}

func mysqlCheckViolation(msg string) bool {
	_, rest, ok := strings.Cut(strings.ToLower(msg), "check constraint ")
	if !ok {
		return false
	}
	rest = strings.TrimSpace(rest)
	if len(rest) > 0 && strings.ContainsRune("'`\"", rune(rest[0])) {
		_, rest, ok = strings.Cut(rest[1:], rest[:1])
		if !ok {
			return false
		}
		rest = strings.TrimSpace(rest)
	}
	return strings.HasPrefix(rest, "is violated") || strings.HasPrefix(rest, "violated") ||
		strings.HasPrefix(rest, "violation") || strings.HasPrefix(rest, "failed")
}

func mysqlErrorFromDriver(err error) (uint16, string, bool) {
	var code uint16
	var msg string
	found := walkErrorChain(err, func(e error) bool {
		rv := reflect.Indirect(reflect.ValueOf(e))
		if rv.Kind() != reflect.Struct {
			return false
		}

		// Number and Message alone are common on application errors. Match
		// the driver's declared fields, even when SQLState is all zeros.
		number, ok := mysqlErrorField(rv, "Number", reflect.TypeFor[uint16]())
		if !ok || number.Uint() == 0 {
			return false
		}
		if _, ok := mysqlErrorField(rv, "SQLState", reflect.TypeFor[[5]byte]()); !ok {
			return false
		}
		message, ok := mysqlErrorField(rv, "Message", reflect.TypeFor[string]())
		if !ok {
			return false
		}
		code, msg = uint16(number.Uint()), message.String()
		return true
	})
	return code, msg, found
}

func mysqlErrorField(v reflect.Value, name string, typ reflect.Type) (reflect.Value, bool) {
	f, ok := v.Type().FieldByName(name)
	if !ok || !f.IsExported() || len(f.Index) != 1 || f.Type != typ {
		return reflect.Value{}, false
	}
	return v.Field(f.Index[0]), true
}

func classifyMySQLCode(err error, code uint16, msg string) *runtime.DBError {
	switch code {
	case 1062:
		e := gcoerr.Wrap(err, gcoerr.CodeUniqueViolation, "unique constraint violated")
		if k := extractBetweenQuotes(msg, "for key"); k != "" {
			e = e.WithMeta("constraint", k)
		}
		return e
	case 1451, 1452:
		e := gcoerr.Wrap(err, gcoerr.CodeForeignKeyViolation, "foreign key constraint violated")
		if c := extractBetweenQuotes(msg, "constraint"); c != "" {
			e = e.WithMeta("constraint", c)
		}
		return e
	case 1048, 1364:
		return gcoerr.Wrap(err, gcoerr.CodeNotNullViolation, "not-null constraint violated")
	case 4025:
		// MariaDB uses a different number from MySQL. Require its
		// constraint diagnostic too, since server error numbers overlap.
		text := strings.ToLower(maskMySQLQuotes(msg))
		if !strings.Contains(text, "constraint ") || !strings.Contains(text, " failed for ") {
			return nil
		}
		fallthrough
	case 3819:
		return gcoerr.Wrap(err, gcoerr.CodeCheckViolation, "check constraint violated")
	case 1213:
		return gcoerr.Wrap(err, gcoerr.CodeDeadlock, "deadlock detected")
	case 1205, 1317, 3024:
		return gcoerr.Wrap(err, gcoerr.CodeTimeout, "lock wait timeout")
	case 1406:
		return gcoerr.Wrap(err, gcoerr.CodeDataTruncation, "data truncation")
	case 1264, 1690:
		return gcoerr.Wrap(err, gcoerr.CodeNumericOutOfRange, "numeric value out of range")
	case 1292, 1366:
		return gcoerr.Wrap(err, gcoerr.CodeInvalidTextRepresentation, "invalid input value")
	case 1040, 1045, 2002, 2003, 2006, 2013:
		return gcoerr.Wrap(err, gcoerr.CodeConnectionError, "connection error")
	default:
		return nil
	}
}

// Quoted values and identifiers can themselves contain error messages.
func maskMySQLQuotes(s string) string {
	var b strings.Builder
	start := 0
	for i := 0; i < len(s); i++ {
		q := s[i]
		if q != '\'' && q != '"' && q != '`' {
			continue
		}
		// Preserve contractions such as "can't connect".
		if q == '\'' && i > 0 && (s[i-1] >= 'a' && s[i-1] <= 'z' || s[i-1] >= 'A' && s[i-1] <= 'Z') {
			continue
		}
		b.WriteString(s[start:i])
		b.WriteByte(' ')
		for i++; i < len(s); i++ {
			if s[i] == '\\' && i+1 < len(s) {
				i++
			} else if s[i] == q {
				if i+1 == len(s) || s[i+1] != q {
					break
				}
				i++
			}
		}
		start = min(i+1, len(s))
	}
	if start == 0 {
		return s
	}
	b.WriteString(s[start:])
	return b.String()
}

// extractMySQLErrorNumber parses MySQL driver error prefixes such as
// "Error 1062: ..." or "Error 1062 (23000): ...", avoiding false positives on
// arbitrary numbers embedded in user data or identifiers.
func extractMySQLErrorNumber(msg string) (uint16, bool) {
	lower := asciiLower(maskMySQLQuotes(msg))
	offset := 0
	for {
		idx := strings.Index(lower[offset:], "error ")
		if idx < 0 {
			return 0, false
		}
		pos := offset + idx + len("error ")
		if pos > len("error ") {
			prev := lower[pos-len("error ")-1]
			if (prev >= 'a' && prev <= 'z') || (prev >= '0' && prev <= '9') || prev == '_' {
				offset = pos
				continue
			}
		}
		start := pos
		for pos < len(lower) && lower[pos] >= '0' && lower[pos] <= '9' {
			pos++
		}
		if pos > start && pos-start <= 5 && pos < len(lower) && (lower[pos] == ':' || lower[pos] == ' ') {
			if n, err := strconv.ParseUint(lower[start:pos], 10, 16); err == nil {
				return uint16(n), true
			}
		}
		offset = pos
	}
}

func (MySQL) TypeMapping(schemaType string, isOptional bool) string {
	var t string
	switch schemaType {
	case "String":
		t = "VARCHAR(191)"
	case "Int":
		t = "INTEGER"
	case "SmallInt":
		t = "SMALLINT"
	case "BigInt":
		t = "BIGINT"
	case "Float":
		t = "DOUBLE"
	case "Decimal":
		t = "DECIMAL"
	case "Boolean":
		t = "BOOLEAN"
	case "DateTime":
		t = "DATETIME(3)"
	case "Bytes":
		t = "LONGBLOB"
	case "Json":
		t = "JSON"
	case "UUID":
		t = "VARCHAR(36)"
	default:
		t = "VARCHAR(191)"
	}
	return t
}

func (MySQL) DefaultValueExpression(funcName string, args []string) string {
	switch funcName {
	case "uuid":
		return "(UUID())"
	case "now":
		return "NOW(3)"
	case "autoincrement":
		return "AUTO_INCREMENT"
	case "cuid":
		// cuid() values are generated client-side; the column has no
		// database default.
		return ""
	case "dbgenerated":
		return dbGeneratedDefaultExpression(args)
	default:
		return functionCallExpression(funcName, args)
	}
}

func (MySQL) SupportsFeature(feature runtime.Feature) bool {
	switch feature {
	case runtime.FeatureJSON,
		runtime.FeatureCascadeDelete,
		runtime.FeatureSerialType,
		runtime.FeatureUpsert,
		runtime.FeatureSchemas:
		return true
	case runtime.FeatureReturning,
		runtime.FeatureUUID,
		runtime.FeatureArrays,
		runtime.FeatureEnumType,
		runtime.FeatureIdentityColumn,
		runtime.FeaturePartialIndex:
		return false
	default:
		return false
	}
}

// Compile-time check.
var _ runtime.Dialect = MySQL{}

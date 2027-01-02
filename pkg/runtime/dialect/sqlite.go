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

// SQLite implements the runtime.Dialect interface for SQLite databases.
type SQLite struct{}

func (SQLite) Name() string { return "sqlite" }

func (SQLite) Placeholder(_ int) string { return "?" }

func (SQLite) QuoteIdent(parts ...string) string {
	return sqlbuilder.QuoteIdent("sqlite", parts...)
}

func (SQLite) SupportsReturning() bool { return false }

func (SQLite) SupportsSchemas() bool { return false }

func (SQLite) RewriteLimitOffset(limit, offset *int) string {
	var sb strings.Builder
	if limit != nil {
		sb.WriteString("LIMIT ")
		sb.WriteString(strconv.Itoa(*limit))
	}
	if offset != nil {
		if sb.Len() > 0 {
			sb.WriteByte(' ')
		}
		// SQLite requires LIMIT before OFFSET; use -1 for unbounded.
		if limit == nil {
			sb.WriteString("LIMIT -1 ")
		}
		sb.WriteString("OFFSET ")
		sb.WriteString(strconv.Itoa(*offset))
	}
	return sb.String()
}

func (SQLite) ClassifyError(err error) *runtime.DBError {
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

	msg := err.Error()

	// Code() alone is also common on business errors. Recognize the
	// driver without pulling SQLite into every runtime user's binary.
	var classified *runtime.DBError
	walkErrorChain(err, func(e error) bool {
		v := reflect.Indirect(reflect.ValueOf(e))
		if !v.IsValid() || v.Kind() != reflect.Struct || v.Type().Name() != "Error" {
			return false
		}
		var code int
		switch v.Type().PkgPath() {
		case "modernc.org/sqlite":
			coder, ok := e.(interface{ Code() int })
			if !ok {
				return false
			}
			code = coder.Code()
		case "github.com/mattn/go-sqlite3":
			base, ext := v.FieldByName("Code"), v.FieldByName("ExtendedCode")
			if !base.CanInt() || !ext.CanInt() {
				return false
			}
			code = int(ext.Int())
			if code == 0 {
				code = int(base.Int())
			}
		default:
			return false
		}
		msg = e.Error()
		classified = classifySQLiteCode(err, code, msg)
		return true
	})
	if classified != nil {
		return classified
	}

	switch {
	case containsAny(msg, "unique constraint failed", "primary key constraint failed"):
		return wrapSQLiteUnique(err, msg)

	case containsAny(msg, "foreign key constraint failed"):
		return gcoerr.Wrap(err, gcoerr.CodeForeignKeyViolation, "foreign key constraint violated")

	case containsAny(msg, "not null constraint failed"):
		return gcoerr.Wrap(err, gcoerr.CodeNotNullViolation, "not-null constraint violated")

	case containsAny(msg, "check constraint failed"):
		return gcoerr.Wrap(err, gcoerr.CodeCheckViolation, "check constraint violated")

	case containsAny(msg, "database is locked", "database table is locked"):
		return gcoerr.Wrap(err, gcoerr.CodeDeadlock, "database locked")

	case containsAny(msg, "interrupted"):
		return gcoerr.Wrap(err, gcoerr.CodeTimeout, "query interrupted")

	case containsAny(msg, "disk i/o error", "unable to open database"):
		return gcoerr.Wrap(err, gcoerr.CodeConnectionError, "connection error")
	}

	return nil
}

func classifySQLiteCode(err error, code int, msg string) *runtime.DBError {
	switch code {
	case 2067, 1555: // SQLITE_CONSTRAINT_UNIQUE, SQLITE_CONSTRAINT_PRIMARYKEY
		return wrapSQLiteUnique(err, msg)
	case 787: // SQLITE_CONSTRAINT_FOREIGNKEY
		return gcoerr.Wrap(err, gcoerr.CodeForeignKeyViolation, "foreign key constraint violated")
	case 1299: // SQLITE_CONSTRAINT_NOTNULL
		return gcoerr.Wrap(err, gcoerr.CodeNotNullViolation, "not-null constraint violated")
	case 275: // SQLITE_CONSTRAINT_CHECK
		return gcoerr.Wrap(err, gcoerr.CodeCheckViolation, "check constraint violated")
	}
	switch code & 0xFF {
	case 5, 6: // SQLITE_BUSY, SQLITE_LOCKED
		return gcoerr.Wrap(err, gcoerr.CodeDeadlock, "database locked")
	case 9: // SQLITE_INTERRUPT
		return gcoerr.Wrap(err, gcoerr.CodeTimeout, "query interrupted")
	case 10, 14: // SQLITE_IOERR, SQLITE_CANTOPEN
		return gcoerr.Wrap(err, gcoerr.CodeConnectionError, "connection error")
	default:
		return nil
	}
}

func wrapSQLiteUnique(err error, msg string) *runtime.DBError {
	e := gcoerr.Wrap(err, gcoerr.CodeUniqueViolation, "unique constraint violated")
	// SQLite format: "UNIQUE constraint failed: table.column"
	if idx := strings.Index(msg, "UNIQUE constraint failed:"); idx >= 0 {
		detail := strings.TrimSpace(msg[idx+len("UNIQUE constraint failed:"):])
		if detail != "" {
			e = e.WithMeta("constraint", detail)
		}
	}
	return e
}

func (SQLite) TypeMapping(schemaType string, isOptional bool) string {
	var t string
	switch schemaType {
	case "String":
		t = "TEXT"
	case "Int":
		t = "INTEGER"
	case "SmallInt":
		t = "INTEGER"
	case "BigInt":
		t = "INTEGER"
	case "Float":
		t = "REAL"
	case "Decimal":
		t = "TEXT"
	case "Boolean":
		t = "INTEGER"
	case "DateTime":
		t = "DATETIME"
	case "Bytes":
		t = "BLOB"
	case "Json":
		t = "TEXT"
	case "UUID":
		t = "TEXT"
	default:
		t = "TEXT"
	}
	return t
}

func (SQLite) DefaultValueExpression(funcName string, args []string) string {
	switch funcName {
	case "uuid":
		return "(lower(hex(randomblob(4))) || '-' || lower(hex(randomblob(2))) || '-4' || substr(lower(hex(randomblob(2))),2) || '-' || substr('89ab',abs(random()) % 4 + 1,1) || substr(lower(hex(randomblob(2))),2) || '-' || lower(hex(randomblob(6))))"
	case "now":
		return "(datetime('now'))"
	case "autoincrement":
		return "AUTOINCREMENT"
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

func (SQLite) SupportsFeature(feature runtime.Feature) bool {
	switch feature {
	case runtime.FeatureCascadeDelete,
		runtime.FeaturePartialIndex,
		runtime.FeatureUpsert:
		return true
	case runtime.FeatureReturning,
		runtime.FeatureSchemas,
		runtime.FeatureJSON,
		runtime.FeatureUUID,
		runtime.FeatureArrays,
		runtime.FeatureEnumType,
		runtime.FeatureSerialType,
		runtime.FeatureIdentityColumn:
		return false
	default:
		return false
	}
}

// Compile-time check.
var _ runtime.Dialect = SQLite{}

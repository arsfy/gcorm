package dialect

import (
	"errors"
	"fmt"
	"testing"

	"github.com/go-sql-driver/mysql"

	gcoerr "github.com/arsfy/gcorm/pkg/runtime/errors"
)

type numberedOrderError struct {
	Number  uint16
	Message string
	cause   error
}

func (e numberedOrderError) Error() string { return e.Message }
func (e numberedOrderError) Unwrap() error { return e.cause }

func TestMySQLClassifyErrorIgnoresBusinessNumbers(t *testing.T) {
	base := errors.New("invalid order")
	for _, err := range []error{
		struct {
			error
			Number int
		}{base, 1062},
		&numberedOrderError{Number: 1213, Message: "order rejected"},
		struct {
			error
			Number   uint16
			Message  string
			SQLState string
		}{base, 1062, "invalid order", "23000"},
		struct {
			error
			Number   uint16
			SQLState [5]byte
		}{base, 1213, [5]byte{}},
		struct {
			error
			Number   int
			SQLState [5]byte
			Message  string
		}{base, 1062, [5]byte{}, "invalid order"},
	} {
		if got := (MySQL{}).ClassifyError(fmt.Errorf("checkout: %w", err)); got != nil {
			t.Errorf("classified %T as %v", err, got.Code)
		}
	}
}

func TestMySQLClassifyErrorFindsDriverInChain(t *testing.T) {
	// The wrapper hides the driver's text, so only structured matching works.
	driverErr := &mysql.MySQLError{Number: 1062, Message: "conflict for key 'users.email'"}
	err := errors.Join(errors.New("checkout"), numberedOrderError{1213, "order rejected", fmt.Errorf("insert: %w", driverErr)})
	got := MySQL{}.ClassifyError(err)
	if got == nil || got.Code != gcoerr.CodeUniqueViolation || got.Meta["constraint"] != "users.email" || got.Cause != err {
		t.Fatalf("unexpected classification: %+v", got)
	}
}

func TestMySQLSignalIsNotAConstraintError(t *testing.T) {
	for _, err := range []error{
		&mysql.MySQLError{Number: 1644, Message: "order closed"},
		fmt.Errorf("checkout: %w", &mysql.MySQLError{Number: 1644, Message: "duplicate entry"}),
		errors.New("Error 1644 (45000): check constraint violated"),
	} {
		if got := (MySQL{}).ClassifyError(err); got != nil {
			t.Errorf("ClassifyError(%v) = %v, want nil", err, got)
		}
	}
}

func TestMySQLCheckDefinitionErrors(t *testing.T) {
	for code, msg := range map[uint16]string{
		3814: "An expression of a check constraint 'positive' contains disallowed function: rand.",
		3820: "Check constraint 'positive' refers to non-existing column 'price'.",
		3822: "Duplicate check constraint name 'positive'.",
	} {
		e := &mysql.MySQLError{Number: code, Message: msg}
		for _, err := range []error{e, errors.New(e.Error()), fmt.Errorf("adding constraint failed: %w", e), errors.New("adding constraint failed: " + e.Error())} {
			if got := (MySQL{}).ClassifyError(err); got != nil {
				t.Errorf("ClassifyError(%v) = %v, want nil", err, got)
			}
		}
	}
}

func TestMySQLClassifyErrorMessageFallback(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want gcoerr.ErrorCode
	}{
		{"driver timeout", &mysql.MySQLError{Number: 60000, Message: "Lock wait timeout exceeded"}, gcoerr.CodeTimeout},
		{"named check", errors.New("Check constraint 'positive' violated"), gcoerr.CodeCheckViolation},
		{"check failure", errors.New("Check constraint 'positive' is violated."), gcoerr.CodeCheckViolation},
		{"hidden driver message", numberedOrderError{Message: "save failed", cause: &mysql.MySQLError{Number: 60000, Message: "Deadlock detected"}}, gcoerr.CodeDeadlock},
		{"text with SQLSTATE", errors.New("insert: Error 60000 (23000): Duplicate entry 'a' for key 'users.email'"), gcoerr.CodeUniqueViolation},
		{"mapped driver code wins", &mysql.MySQLError{Number: 1213, Message: "Lock wait timeout exceeded"}, gcoerr.CodeDeadlock},
		{"mapped text code wins", errors.New("Error 1205: deadlock detected"), gcoerr.CodeTimeout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := MySQL{}.ClassifyError(tc.err)
			if got == nil || got.Code != tc.want || got.Cause != tc.err {
				t.Fatalf("ClassifyError(%v) = %+v, want %v with original cause", tc.err, got, tc.want)
			}
			if tc.want == gcoerr.CodeUniqueViolation && got.Meta["constraint"] != "users.email" {
				t.Fatalf("lost constraint metadata: %v", got.Meta)
			}
		})
	}
	if got := (MySQL{}).ClassifyError(&mysql.MySQLError{Number: 60000, Message: "unknown failure"}); got != nil {
		t.Fatalf("unexpected classification: %+v", got)
	}
}

func TestMySQLDriverFieldsAreNotPromoted(t *testing.T) {
	type wrapper struct{ *mysql.MySQLError }
	for _, err := range []error{wrapper{}, wrapper{&mysql.MySQLError{Number: 1213}}} {
		if _, _, ok := mysqlErrorFromDriver(err); ok {
			t.Fatal("accepted fields from embedded driver error")
		}
	}
}

func TestMySQLClassificationIgnoresWrapperAndQuotedText(t *testing.T) {
	for _, code := range []uint16{1146, 1054, 1051} {
		e := &mysql.MySQLError{Number: code, Message: "Unknown column 'cannot be null'"}
		for _, prefix := range []string{"Error 1062: conflict", "cannot be null"} {
			if got := (MySQL{}).ClassifyError(fmt.Errorf("%s: %w", prefix, e)); got != nil {
				t.Errorf("code %d, wrapper %q: %+v", code, prefix, got)
			}
		}
	}
	for _, msg := range []string{"column 'Error 1062: duplicate entry'", "value \"Error 1213: deadlock detected\"", "table `Error 1062: abc`", "value 'it''s Error 1062: x'", "value 'it\\'s Error 1062: x'"} {
		if got := (MySQL{}).ClassifyError(errors.New(msg)); got != nil {
			t.Errorf("classified %q as %+v", msg, got)
		}
		if n, ok := extractMySQLErrorNumber(msg + " Error 1205: timeout"); !ok || n != 1205 {
			t.Errorf("error after %q = %d, %t", msg, n, ok)
		}
	}
}

func TestMySQLMissingRequiredField(t *testing.T) {
	const msg = "Field 'name' doesn't have a default value"
	for _, err := range []error{
		fmt.Errorf("Error 1062: %w", &mysql.MySQLError{Number: 1364, Message: msg}),
		errors.New("Error 1364 (HY000): " + msg),
	} {
		if got := (MySQL{}).ClassifyError(err); got == nil || got.Code != gcoerr.CodeNotNullViolation || got.Cause != err {
			t.Fatalf("ClassifyError(%v) = %+v", err, got)
		}
	}
}

func TestMySQLUppercaseContractions(t *testing.T) {
	for _, prefix := range []string{"CAN'T", "DOESN'T", "Can't"} {
		if n, ok := extractMySQLErrorNumber(prefix + " run 'Error 1062: text' Error 1213: deadlock"); !ok || n != 1213 {
			t.Fatal(prefix, n, ok)
		}
	}
}

func TestMariaDBCheckViolation(t *testing.T) {
	e := &mysql.MySQLError{Number: 4025, Message: "CONSTRAINT `qty` failed for `db`.`items`"}
	if got := (MySQL{}).ClassifyError(e); got == nil || got.Code != gcoerr.CodeCheckViolation {
		t.Fatal(got)
	}
	e.Message = "unrelated server error"
	if got := (MySQL{}).ClassifyError(e); got != nil {
		t.Fatal(got)
	}
}

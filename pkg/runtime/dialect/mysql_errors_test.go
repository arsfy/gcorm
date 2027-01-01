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

func TestMySQLDriverFieldsAreNotPromoted(t *testing.T) {
	type wrapper struct{ *mysql.MySQLError }
	for _, err := range []error{wrapper{}, wrapper{&mysql.MySQLError{Number: 1213}}} {
		if _, _, ok := mysqlErrorFromDriver(err); ok {
			t.Fatal("accepted fields from embedded driver error")
		}
	}
}

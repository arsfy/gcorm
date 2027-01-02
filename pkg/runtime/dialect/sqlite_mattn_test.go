//go:build cgo

package dialect

import (
	"fmt"
	"testing"

	gcoerr "github.com/arsfy/gcorm/pkg/runtime/errors"
	sqlite3 "github.com/mattn/go-sqlite3"
)

func TestSQLiteMattnCodes(t *testing.T) {
	for _, tc := range []struct {
		e    error
		want gcoerr.ErrorCode
	}{
		{sqlite3.Error{Code: sqlite3.ErrConstraint, ExtendedCode: sqlite3.ErrConstraintUnique}, gcoerr.CodeUniqueViolation},
		{&sqlite3.Error{Code: sqlite3.ErrBusy}, gcoerr.CodeDeadlock},
	} {
		err := fmt.Errorf("outer: %w", tc.e)
		if got := (SQLite{}).ClassifyError(err); got == nil || got.Code != tc.want || got.Cause != err {
			t.Fatalf("%v: %+v", err, got)
		}
	}
}

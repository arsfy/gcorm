package dbpush

import (
	"strconv"

	"github.com/arsfy/gcorm/pkg/schema/ir"
)

// The caller has already excluded arrays and non-scalar fields.
func postgresPrecisionWidening(from, to *ir.Field) bool {
	if from.ScalarType != to.ScalarType {
		return false
	}
	old, next := from.NativeType, to.NativeType
	switch from.ScalarType {
	case "Float":
		return old != nil && old.Name == "Float4" && len(old.Args) == 0 &&
			(next == nil || next.Name == "Float8" && len(next.Args) == 0)
	case "Decimal":
		p, s, ok := decimalBounds(old)
		if !ok {
			return false
		}
		if next != nil && next.Name == "Decimal" && len(next.Args) == 0 {
			return true // Unconstrained NUMERIC.
		}
		q, t, ok := decimalBounds(next)
		return ok && decimalWidens(p, s, q, t)
	case "DateTime":
		if old == nil || len(old.Args) != 1 {
			return false
		}
		switch old.Name {
		case "Time", "Timestamp", "Timestamptz":
		default:
			return false
		}
		p, err := strconv.Atoi(old.Args[0])
		if err != nil || p < 0 || p >= 6 {
			return false
		}
		if next == nil {
			return old.Name == "Timestamptz" // Default DateTime DDL.
		}
		if next.Name != old.Name || len(next.Args) > 1 {
			return false
		}
		if len(next.Args) == 0 {
			return true // No explicit precision retains up to six digits.
		}
		q, err := strconv.Atoi(next.Args[0])
		return err == nil && p < q && q <= 6
	}
	return false
}

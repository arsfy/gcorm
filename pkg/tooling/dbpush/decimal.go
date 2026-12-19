package dbpush

import (
	"strconv"

	"github.com/arsfy/gcorm/pkg/schema/ir"
)

// Increasing scale alone can reduce the available integer digits.
func decimalWidens(p, s, q, t int) bool {
	return q > p && t >= s && q-t >= p-s
}

func decimalBounds(nt *ir.NativeType) (precision, scale int, ok bool) {
	if nt == nil {
		return 65, 30, true // Default Decimal DDL.
	}
	if nt.Name != "Decimal" || len(nt.Args) < 1 || len(nt.Args) > 2 {
		return 0, 0, false
	}
	p, err := strconv.Atoi(nt.Args[0])
	if err != nil || p < 1 || p > 1000 {
		return 0, 0, false
	}
	if len(nt.Args) == 2 {
		scale, err = strconv.Atoi(nt.Args[1])
		if err != nil || scale < 0 || scale > 1000 {
			return 0, 0, false
		}
	}
	return p, scale, true
}

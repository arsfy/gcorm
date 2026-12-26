package pgsql

import "testing"

func TestExpressionBoundaries(t *testing.T) {
	for _, sql := range []string{`id > 0 AND n IN (';','it''s ok')`, `"odd;)" = $q$;)$q$`, `x = E'it\'s;'`} {
		if err := CheckExpression(sql); err != nil {
			t.Error(err)
		}
	}
	for _, sql := range []string{"id > 1; SELECT 2", "true) OR (false", "x --", "('foo'", "$x$;", "'x", "/* /* */", "\x00", "x=E'\\"} {
		if err := CheckExpression(sql); err == nil {
			t.Errorf("accepted %s", sql)
		}
	}
}

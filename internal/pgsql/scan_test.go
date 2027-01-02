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

func TestEscapeStringContinuation(t *testing.T) {
	const src = "E'first' -- comment\r\n" + `'it\'s; \x41\101'
'\n', '\n'
'\t'`
	want := []string{"first", "it's; AA", "\n", ",", `\n`, `\t`}
	i := 0
	err := Scan(src, func(tok Token) error {
		if tok.Comment {
			return nil
		}
		got, err := tok.StringValue()
		if err != nil {
			return err
		}
		if i >= len(want) || got != want[i] || tok.Continued != (i == 1 || i == 2 || i == 5) {
			t.Fatalf("fragment %d: %#v decoded as %q", i, tok, got)
		}
		i++
		return nil
	})
	if err != nil || i != len(want) {
		t.Fatalf("decoded %d fragments: %v", i, err)
	}
}

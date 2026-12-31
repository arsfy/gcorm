package client

import (
	"strings"
	"testing"
)

func BenchmarkGeneratedJSONLists(b *testing.B) {
	cases := []struct {
		name string
		text string
		dest any
	}{
		{"Tags", `["go","orm","mysql"]`, new([]string)},
		{"Ints", "[-32768,0,1,2,3,4,32767]", new([]int16)},
		{"Floats", "[-1.5,0,1.25e+3,null,5.1,1e-6]", new([]float64)},
		{"Unicode", `["数据","пример","tag"]`, new([]string)},
		{"Large", `["tag","` + strings.Repeat("x", 512<<10) + `"]`, new([]string)},
	}
	for _, c := range cases {
		b.Run(c.name, func(b *testing.B) {
			scan := listScanner{dialect: "sqlite", dest: c.dest}
			b.ReportAllocs()
			for b.Loop() {
				if err := scan.Scan(c.text); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

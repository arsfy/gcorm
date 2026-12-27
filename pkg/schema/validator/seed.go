package validator

import (
	"fmt"

	"github.com/arsfy/gcorm/internal/pgsql"
	"github.com/arsfy/gcorm/pkg/schema/ast"
)

func (v *validator) validateSeeds(ds *ast.DocumentSet) {
	names := map[string]bool{}
	functions := map[string]bool{}
	for _, doc := range ds.Documents {
		for _, f := range doc.Functions {
			functions[f.Name] = true
		}
	}
	dependency := func(name string) bool { return v.typeKinds[name] == "model" || functions[name] }
	for _, doc := range ds.Documents {
		for _, d := range doc.Seeds {
			if v.provider != "" && v.provider != "postgresql" {
				v.addError(d.Span.Start, "seed is only supported by postgresql")
			}
			if names[d.Name] || v.typeKinds[d.Name] != "" || functions[d.Name] {
				v.addError(d.Span.Start, "duplicate seed logical name "+d.Name)
			}
			names[d.Name] = true
			seen := map[string]bool{}
			for _, e := range d.Entries {
				if seen[e.Key] {
					v.addError(e.Span.Start, "duplicate seed option "+e.Key)
				}
				seen[e.Key] = true
				switch e.Key {
				case "mode":
					mode, ok := e.Value.(ast.Identifier)
					if !ok || mode.Name != "Once" && mode.Name != "Idempotent" {
						v.addError(e.Span.Start, "seed mode must be Once or Idempotent")
					}
				case "source":
					s, ok := e.Value.(ast.StringLiteral)
					if !ok || s.Source == "" {
						v.addError(e.Span.Start, "seed source must use sqlFile()")
						continue
					}
					if _, err := pgsql.SeedStatements(s.Value); err != nil {
						v.addError(e.Span.Start, fmt.Sprintf("seed %s (%s): %v", d.Name, s.Source, err))
					}
				case "dependsOn":
				default:
					v.addError(e.Span.Start, "unknown seed option "+e.Key)
				}
			}
			if !seen["mode"] || !seen["source"] {
				v.addError(d.Span.Start, "seed requires mode and source")
			}
			v.validateDependencies(d, func(id ast.Identifier) {
				if !dependency(id.Name) {
					v.addError(id.Span.Start, "unknown seed dependency "+id.Name)
				}
			})
		}
	}
}

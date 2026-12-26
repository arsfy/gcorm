package ir

import "github.com/arsfy/gcorm/pkg/schema/ast"

// Seed is trusted initialization DML. Only source metadata enters the
// migration manifest. Executable SQL is captured in up.sql.
type Seed struct {
	Name       string
	Mode       string
	Source     string
	Checksum   string
	DependsOn  []string `json:",omitempty"`
	Statements []string `json:"-"`
	Span       ast.Span
}

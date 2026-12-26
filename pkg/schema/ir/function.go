package ir

import (
	"strings"

	"github.com/arsfy/gcorm/pkg/schema/ast"
)

// Function is a managed PostgreSQL routine. Name is the logical name used
// by dependencies. PostgreSQL identifies overloads by input types alone.
type Function struct {
	Name               string
	Schema             string
	DBName             string
	Parameters         []Parameter
	Returns            string
	Language           string
	Body               string
	Source             string   `json:",omitempty"`
	DependsOn          []string `json:",omitempty"`
	Span               ast.Span
	ExternalDependents bool   `json:"-"`
	External           bool   `json:"-"`
	Unsupported        string `json:"-"`
	OID                int64  `json:"-"`
}

type Parameter struct {
	Name string
	Type string
}

func (f *Function) InputTypes() string {
	types := make([]string, len(f.Parameters))
	for i, p := range f.Parameters {
		types[i] = p.Type
	}
	return strings.Join(types, ", ")
}

func (f *Function) Key() string {
	return f.Schema + "\x00" + f.DBName + "\x00" + f.InputTypes()
}

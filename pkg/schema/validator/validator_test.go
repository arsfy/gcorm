package validator

import (
	"strings"
	"testing"

	"github.com/arsfy/gcorm/pkg/schema/ast"
)

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

func pos(line, col int) ast.Position {
	return ast.Position{Line: line, Column: col}
}

func span(line, col int) ast.Span {
	return ast.Span{Start: pos(line, col)}
}

func strLit(s string) ast.StringLiteral {
	return ast.StringLiteral{Value: s}
}

func numLit(s string) ast.NumberLiteral {
	return ast.NumberLiteral{Value: s}
}

func boolLit(b bool) ast.BooleanLiteral {
	return ast.BooleanLiteral{Value: b}
}

func ident(name string) ast.Identifier {
	return ast.Identifier{Name: name}
}

func funcCall(name string, args ...ast.Expression) ast.FunctionCall {
	return ast.FunctionCall{Name: name, Args: args}
}

func arrayLit(elems ...ast.Expression) ast.ArrayLiteral {
	return ast.ArrayLiteral{Elements: elems}
}

func posArg(val ast.Expression) ast.AttributeArg {
	return ast.AttributeArg{Value: val}
}

func namedArg(name string, val ast.Expression) ast.AttributeArg {
	return ast.AttributeArg{Name: name, Value: val}
}

func requireNoErrors(t *testing.T, r *ValidationResult) {
	t.Helper()
	if r.HasErrors() {
		var msgs []string
		for _, e := range r.Errors {
			msgs = append(msgs, e.Error())
		}
		t.Fatalf("unexpected errors:\n  %s", strings.Join(msgs, "\n  "))
	}
}

func requireErrors(t *testing.T, r *ValidationResult, substr string) {
	t.Helper()
	if !r.HasErrors() {
		t.Fatal("expected errors but got none")
	}
	for _, e := range r.Errors {
		if strings.Contains(e.Message, substr) {
			return
		}
	}
	var msgs []string
	for _, e := range r.Errors {
		msgs = append(msgs, e.Message)
	}
	t.Fatalf("expected error containing %q, got:\n  %s", substr, strings.Join(msgs, "\n  "))
}

func requireWarnings(t *testing.T, r *ValidationResult, substr string) {
	t.Helper()
	for _, w := range r.Warnings {
		if strings.Contains(w.Message, substr) {
			return
		}
	}
	t.Fatalf("expected warning containing %q, got none", substr)
}

// validDatasource returns a datasource with valid provider and url.
func validDatasource() ast.DatasourceDecl {
	return ast.DatasourceDecl{
		Name: "db",
		Entries: []ast.ConfigEntry{
			{Key: "provider", Value: strLit("postgresql")},
			{Key: "url", Value: strLit("postgres://localhost/test")},
		},
	}
}

// ---------------------------------------------------------------------------
// Tests
// ---------------------------------------------------------------------------

func TestValidSimpleSchema(t *testing.T) {
	doc := &ast.Document{
		Datasources: []ast.DatasourceDecl{validDatasource()},
		Models: []ast.ModelDecl{{
			Name: "User",
			Fields: []ast.FieldDecl{
				{Name: "id", Type: ast.FieldType{Name: "Int"}, Attributes: []ast.Attribute{{Name: "id"}}},
				{Name: "email", Type: ast.FieldType{Name: "String"}},
			},
		}},
		Enums: []ast.EnumDecl{{
			Name:   "Role",
			Values: []ast.EnumValue{{Name: "ADMIN"}, {Name: "USER"}},
		}},
	}
	r := Validate(doc)
	requireNoErrors(t, r)
}

func TestDuplicateModelNames(t *testing.T) {
	doc := &ast.Document{
		Models: []ast.ModelDecl{
			{Name: "User", Fields: []ast.FieldDecl{{Name: "id", Type: ast.FieldType{Name: "Int"}}}},
			{Name: "User", Fields: []ast.FieldDecl{{Name: "id", Type: ast.FieldType{Name: "Int"}}}, Span: ast.Span{Start: pos(5, 1)}},
		},
	}
	r := Validate(doc)
	requireErrors(t, r, "duplicate model name")
}

func TestDuplicateFieldNames(t *testing.T) {
	doc := &ast.Document{
		Models: []ast.ModelDecl{{
			Name: "User",
			Fields: []ast.FieldDecl{
				{Name: "email", Type: ast.FieldType{Name: "String"}},
				{Name: "email", Type: ast.FieldType{Name: "String"}, Span: span(3, 3)},
			},
		}},
	}
	r := Validate(doc)
	requireErrors(t, r, "duplicate field name")
}

func TestInvalidFieldType(t *testing.T) {
	doc := &ast.Document{
		Models: []ast.ModelDecl{{
			Name: "Foo",
			Fields: []ast.FieldDecl{
				{Name: "id", Type: ast.FieldType{Name: "Int"}},
				{Name: "bar", Type: ast.FieldType{Name: "UnknownType", Span: span(3, 10)}},
			},
		}},
	}
	r := Validate(doc)
	requireErrors(t, r, "unknown type")
}

func TestSmallIntIsValidScalar(t *testing.T) {
	doc := &ast.Document{
		Models: []ast.ModelDecl{{
			Name: "Metric",
			Fields: []ast.FieldDecl{
				{Name: "id", Type: ast.FieldType{Name: "Int"}},
				{Name: "bucket", Type: ast.FieldType{Name: "SmallInt"}},
			},
		}},
	}
	r := Validate(doc)
	requireNoErrors(t, r)
}

func TestMultipleDatasources(t *testing.T) {
	doc := &ast.Document{
		Datasources: []ast.DatasourceDecl{
			{Name: "db1", Entries: []ast.ConfigEntry{{Key: "url", Value: strLit("x")}}},
			{Name: "db2", Entries: []ast.ConfigEntry{{Key: "url", Value: strLit("y")}}, Span: span(5, 1)},
		},
	}
	r := Validate(doc)
	requireErrors(t, r, "multiple datasource blocks")
}

func TestInvalidProvider(t *testing.T) {
	doc := &ast.Document{
		Datasources: []ast.DatasourceDecl{{
			Name: "db",
			Entries: []ast.ConfigEntry{
				{Key: "provider", Value: strLit("mongodb"), Span: span(2, 3)},
				{Key: "url", Value: strLit("x")},
			},
		}},
	}
	r := Validate(doc)
	requireErrors(t, r, "invalid provider")
}

func TestMissingDatasourceURL(t *testing.T) {
	doc := &ast.Document{
		Datasources: []ast.DatasourceDecl{{
			Name: "db",
			Entries: []ast.ConfigEntry{
				{Key: "provider", Value: strLit("postgresql")},
			},
		}},
	}
	r := Validate(doc)
	requireErrors(t, r, "requires a \"url\" entry")
}

func TestIdOnMultipleFields(t *testing.T) {
	doc := &ast.Document{
		Models: []ast.ModelDecl{{
			Name: "User",
			Fields: []ast.FieldDecl{
				{Name: "id", Type: ast.FieldType{Name: "Int"}, Attributes: []ast.Attribute{{Name: "id"}}},
				{Name: "uuid", Type: ast.FieldType{Name: "String"}, Attributes: []ast.Attribute{{Name: "id"}}},
			},
		}},
	}
	r := Validate(doc)
	requireErrors(t, r, "@id on multiple fields")
}

func TestModelLevelIdWithArray(t *testing.T) {
	doc := &ast.Document{
		Models: []ast.ModelDecl{{
			Name: "CompositeKey",
			Fields: []ast.FieldDecl{
				{Name: "tenantId", Type: ast.FieldType{Name: "String"}},
				{Name: "itemId", Type: ast.FieldType{Name: "String"}},
			},
			Attributes: []ast.Attribute{{
				Name:         "id",
				IsModelLevel: true,
				Args:         []ast.AttributeArg{posArg(arrayLit(ident("tenantId"), ident("itemId")))},
			}},
		}},
	}
	r := Validate(doc)
	requireNoErrors(t, r)
}

func TestDefaultWithWrongArgCount(t *testing.T) {
	doc := &ast.Document{
		Models: []ast.ModelDecl{{
			Name: "Foo",
			Fields: []ast.FieldDecl{
				{
					Name: "name",
					Type: ast.FieldType{Name: "String"},
					Attributes: []ast.Attribute{
						{Name: "default", Span: span(2, 20)},
					},
				},
			},
		}},
	}
	r := Validate(doc)
	requireErrors(t, r, "@default requires exactly one argument")
}

func TestListDefaultAllowsEmptyArray(t *testing.T) {
	doc := &ast.Document{
		Models: []ast.ModelDecl{{
			Name: "KeySet",
			Fields: []ast.FieldDecl{
				{Name: "id", Type: ast.FieldType{Name: "Int"}},
				{
					Name: "sshkeys",
					Type: ast.FieldType{Name: "BigInt", IsList: true},
					Attributes: []ast.Attribute{{
						Name: "default",
						Args: []ast.AttributeArg{posArg(arrayLit())},
					}},
				},
			},
		}},
	}
	r := Validate(doc)
	requireNoErrors(t, r)
}

func TestListDefaultValidatesElementTypes(t *testing.T) {
	doc := &ast.Document{
		Models: []ast.ModelDecl{{
			Name: "KeySet",
			Fields: []ast.FieldDecl{
				{Name: "id", Type: ast.FieldType{Name: "Int"}},
				{
					Name: "sshkeys",
					Type: ast.FieldType{Name: "BigInt", IsList: true},
					Attributes: []ast.Attribute{{
						Name: "default",
						Args: []ast.AttributeArg{posArg(arrayLit(strLit("bad")))},
					}},
				},
			},
		}},
	}
	r := Validate(doc)
	requireErrors(t, r, "must be numbers")
}

func TestUpdatedAtOnNonDateTime(t *testing.T) {
	doc := &ast.Document{
		Models: []ast.ModelDecl{{
			Name: "Foo",
			Fields: []ast.FieldDecl{
				{
					Name: "name",
					Type: ast.FieldType{Name: "String"},
					Attributes: []ast.Attribute{
						{Name: "updatedAt", Span: span(2, 20)},
					},
				},
			},
		}},
	}
	r := Validate(doc)
	requireErrors(t, r, "@updatedAt is only valid on DateTime")
}

func TestRelationMissingFieldsReferences(t *testing.T) {
	doc := &ast.Document{
		Models: []ast.ModelDecl{
			{
				Name: "Post",
				Fields: []ast.FieldDecl{
					{Name: "id", Type: ast.FieldType{Name: "Int"}},
					{
						Name: "author",
						Type: ast.FieldType{Name: "User"},
						Attributes: []ast.Attribute{
							{Name: "relation", Span: span(4, 20)},
						},
					},
				},
			},
			{
				Name: "User",
				Fields: []ast.FieldDecl{
					{Name: "id", Type: ast.FieldType{Name: "Int"}},
				},
			},
		},
	}
	r := Validate(doc)
	requireErrors(t, r, "@relation requires a \"fields\" argument")
	requireErrors(t, r, "@relation requires a \"references\" argument")
}

func TestRelationOnScalarField(t *testing.T) {
	doc := &ast.Document{
		Models: []ast.ModelDecl{
			{
				Name: "Post",
				Fields: []ast.FieldDecl{
					{Name: "id", Type: ast.FieldType{Name: "Int"}},
					{
						Name: "authorId",
						Type: ast.FieldType{Name: "Int"},
						Attributes: []ast.Attribute{
							{
								Name: "relation",
								Args: []ast.AttributeArg{
									namedArg("fields", arrayLit(ident("authorId"))),
									namedArg("references", arrayLit(ident("id"))),
								},
								Span: span(3, 20),
							},
						},
					},
				},
			},
		},
	}
	r := Validate(doc)
	requireErrors(t, r, "@relation is only valid on fields with a model type")
}

func TestEnumDuplicateValues(t *testing.T) {
	doc := &ast.Document{
		Enums: []ast.EnumDecl{{
			Name: "Role",
			Values: []ast.EnumValue{
				{Name: "ADMIN"},
				{Name: "ADMIN", Span: span(4, 3)},
			},
		}},
	}
	r := Validate(doc)
	requireErrors(t, r, "duplicate enum value")
}

func TestModelNameLowercase(t *testing.T) {
	doc := &ast.Document{
		Models: []ast.ModelDecl{{
			Name:   "user",
			Fields: []ast.FieldDecl{{Name: "id", Type: ast.FieldType{Name: "Int"}}},
		}},
	}
	r := Validate(doc)
	requireErrors(t, r, "must start with an uppercase letter")
}

func TestFieldNameUppercase(t *testing.T) {
	doc := &ast.Document{
		Models: []ast.ModelDecl{{
			Name: "User",
			Fields: []ast.FieldDecl{
				{Name: "Id", Type: ast.FieldType{Name: "Int"}, Span: span(2, 3)},
			},
		}},
	}
	r := Validate(doc)
	requireErrors(t, r, "must start with a lowercase letter")
}

func TestUnicodeNamingUsesFirstRune(t *testing.T) {
	t.Run("uppercase model and enum with lowercase field", func(t *testing.T) {
		doc := &ast.Document{
			Models: []ast.ModelDecl{{
				Name: "Πρόσωπο",
				Fields: []ast.FieldDecl{{
					Name: "α",
					Type: ast.FieldType{Name: "Int"},
				}},
			}},
			Enums: []ast.EnumDecl{{
				Name:   "Ρόλος",
				Values: []ast.EnumValue{{Name: "ADMIN"}},
			}},
		}
		requireNoErrors(t, Validate(doc))
	})

	t.Run("lowercase model", func(t *testing.T) {
		doc := &ast.Document{Models: []ast.ModelDecl{{
			Name:   "πρόσωπο",
			Fields: []ast.FieldDecl{{Name: "id", Type: ast.FieldType{Name: "Int"}}},
		}}}
		requireErrors(t, Validate(doc), "must start with an uppercase letter")
	})

	t.Run("lowercase enum", func(t *testing.T) {
		doc := &ast.Document{Enums: []ast.EnumDecl{{
			Name:   "ρόλος",
			Values: []ast.EnumValue{{Name: "ADMIN"}},
		}}}
		requireErrors(t, Validate(doc), "must start with an uppercase letter")
	})
}

func TestModelEnumTypeNameConflict(t *testing.T) {
	model := ast.ModelDecl{
		Name:   "Role",
		Fields: []ast.FieldDecl{{Name: "id", Type: ast.FieldType{Name: "Int"}}},
	}
	enum := ast.EnumDecl{
		Name:   "Role",
		Values: []ast.EnumValue{{Name: "ADMIN"}},
	}

	t.Run("single document", func(t *testing.T) {
		r := Validate(&ast.Document{
			Models: []ast.ModelDecl{model},
			Enums:  []ast.EnumDecl{enum},
		})
		requireErrors(t, r, "both a model and an enum")
	})

	t.Run("document set", func(t *testing.T) {
		r := ValidateDocumentSet(&ast.DocumentSet{Documents: []*ast.Document{
			{Models: []ast.ModelDecl{model}},
			{Enums: []ast.EnumDecl{enum}},
		}})
		requireErrors(t, r, "both a model and an enum")
	})
}

func TestBuiltInScalarTypeNameConflict(t *testing.T) {
	t.Run("model", func(t *testing.T) {
		doc := &ast.Document{Models: []ast.ModelDecl{{
			Name:   "String",
			Fields: []ast.FieldDecl{{Name: "id", Type: ast.FieldType{Name: "Int"}}},
		}}}
		requireErrors(t, Validate(doc), `model name "String" conflicts with built-in scalar type`)
	})

	t.Run("enum", func(t *testing.T) {
		doc := &ast.Document{Enums: []ast.EnumDecl{{
			Name:   "Int",
			Values: []ast.EnumValue{{Name: "ONE"}},
		}}}
		requireErrors(t, Validate(doc), `enum name "Int" conflicts with built-in scalar type`)
	})
}

func TestIndexWithFieldReferences(t *testing.T) {
	doc := &ast.Document{
		Models: []ast.ModelDecl{{
			Name: "User",
			Fields: []ast.FieldDecl{
				{Name: "id", Type: ast.FieldType{Name: "Int"}},
				{Name: "email", Type: ast.FieldType{Name: "String"}},
			},
			Attributes: []ast.Attribute{{
				Name:         "index",
				IsModelLevel: true,
				Args:         []ast.AttributeArg{posArg(arrayLit(ident("email")))},
			}},
		}},
	}
	r := Validate(doc)
	requireNoErrors(t, r)
}

func TestIndexWithPredicateAndColumnOptions(t *testing.T) {
	doc := &ast.Document{
		Models: []ast.ModelDecl{{
			Name: "Dataset",
			Fields: []ast.FieldDecl{
				{Name: "id", Type: ast.FieldType{Name: "Int"}},
				{Name: "status", Type: ast.FieldType{Name: "Int"}},
				{Name: "publishedAt", Type: ast.FieldType{Name: "DateTime", IsOptional: true}},
			},
			Attributes: []ast.Attribute{{
				Name:         "index",
				IsModelLevel: true,
				Args: []ast.AttributeArg{
					posArg(arrayLit(ident("status"), ident("publishedAt"))),
					namedArg("name", strLit("IDX_DATASETS_ACTIVE")),
					namedArg("where", strLit("status = 1 AND published_at IS NOT NULL")),
					namedArg("sort", arrayLit(ident("Desc"), ident("Asc"))),
					namedArg("nulls", arrayLit(ident("Last"), ident("Last"))),
					namedArg("opclass", arrayLit(strLit("int8_ops"), strLit("timestamptz_ops"))),
					namedArg("collate", arrayLit(strLit("pg_catalog.default"), strLit("pg_catalog.default"))),
				},
			}},
		}},
	}
	r := Validate(doc)
	requireNoErrors(t, r)
}

func TestIndexAndUniqueExpressions(t *testing.T) {
	model := ast.ModelDecl{
		Name:   "User",
		Fields: []ast.FieldDecl{{Name: "email", Type: ast.FieldType{Name: "String"}}},
		Attributes: []ast.Attribute{
			{Name: "index", IsModelLevel: true, Args: []ast.AttributeArg{
				posArg(arrayLit(ident("email"))),
				namedArg("name", strLit("idx_users_email_ci")),
				namedArg("expression", strLit("lower(email)")),
			}},
			{Name: "unique", IsModelLevel: true, Args: []ast.AttributeArg{
				posArg(arrayLit(ident("email"))),
				namedArg("name", strLit("uq_users_email_ci")),
				namedArg("expression", strLit("lower(email)")),
			}},
		},
	}
	requireNoErrors(t, Validate(&ast.Document{Models: []ast.ModelDecl{model}}))

	model.Attributes[0].Args[2] = namedArg("expression", ident("email"))
	requireErrors(t, Validate(&ast.Document{Models: []ast.ModelDecl{model}}), "values must be strings")

	model.Attributes[0].Args[2] = namedArg("expression", strLit(""))
	requireErrors(t, Validate(&ast.Document{Models: []ast.ModelDecl{model}}), "at least one non-empty expression")
}

func TestIndexOptionLengthValidation(t *testing.T) {
	doc := &ast.Document{
		Models: []ast.ModelDecl{{
			Name: "User",
			Fields: []ast.FieldDecl{
				{Name: "id", Type: ast.FieldType{Name: "Int"}},
				{Name: "email", Type: ast.FieldType{Name: "String"}},
			},
			Attributes: []ast.Attribute{{
				Name:         "index",
				IsModelLevel: true,
				Args: []ast.AttributeArg{
					posArg(arrayLit(ident("id"), ident("email"))),
					namedArg("sort", arrayLit(ident("Asc"), ident("Desc"), ident("Asc"))),
				},
			}},
		}},
	}
	r := Validate(doc)
	requireErrors(t, r, "expected 1 or 2")
}

func TestIndexOptionValueValidation(t *testing.T) {
	doc := &ast.Document{
		Models: []ast.ModelDecl{{
			Name: "User",
			Fields: []ast.FieldDecl{
				{Name: "id", Type: ast.FieldType{Name: "Int"}},
			},
			Attributes: []ast.Attribute{{
				Name:         "index",
				IsModelLevel: true,
				Args: []ast.AttributeArg{
					posArg(arrayLit(ident("id"))),
					namedArg("sort", arrayLit(ident("Sideways"))),
				},
			}},
		}},
	}
	r := Validate(doc)
	requireErrors(t, r, "Asc or Desc")
}

func TestValidateDocumentSetCrossFileReferences(t *testing.T) {
	ds := &ast.DocumentSet{
		Documents: []*ast.Document{
			{
				Datasources: []ast.DatasourceDecl{validDatasource()},
				Models: []ast.ModelDecl{{
					Name: "User",
					Fields: []ast.FieldDecl{
						{Name: "id", Type: ast.FieldType{Name: "Int"}, Attributes: []ast.Attribute{{Name: "id"}}},
						{Name: "email", Type: ast.FieldType{Name: "String"}},
					},
				}},
			},
			{
				Models: []ast.ModelDecl{{
					Name: "Post",
					Fields: []ast.FieldDecl{
						{Name: "id", Type: ast.FieldType{Name: "Int"}, Attributes: []ast.Attribute{{Name: "id"}}},
						{Name: "title", Type: ast.FieldType{Name: "String"}},
						{
							Name: "author",
							Type: ast.FieldType{Name: "User"},
							Attributes: []ast.Attribute{{
								Name: "relation",
								Args: []ast.AttributeArg{
									namedArg("fields", arrayLit(ident("authorId"))),
									namedArg("references", arrayLit(ident("id"))),
								},
							}},
						},
						{Name: "authorId", Type: ast.FieldType{Name: "Int"}},
					},
				}},
			},
		},
		Files: []string{"schema.prisma", "post.prisma"},
	}
	r := ValidateDocumentSet(ds)
	requireNoErrors(t, r)
}

func TestValidateDocumentSetMissingType(t *testing.T) {
	ds := &ast.DocumentSet{
		Documents: []*ast.Document{
			{
				Models: []ast.ModelDecl{{
					Name: "Post",
					Fields: []ast.FieldDecl{
						{Name: "id", Type: ast.FieldType{Name: "Int"}},
						{Name: "author", Type: ast.FieldType{Name: "MissingModel", Span: span(3, 10)}},
					},
				}},
			},
		},
		Files: []string{"post.prisma"},
	}
	r := ValidateDocumentSet(ds)
	requireErrors(t, r, "unknown type")
}

func TestErrorsForUnknownDatasourceConfigKeys(t *testing.T) {
	doc := &ast.Document{
		Datasources: []ast.DatasourceDecl{{
			Name: "db",
			Entries: []ast.ConfigEntry{
				{Key: "provider", Value: strLit("postgresql")},
				{Key: "url", Value: strLit("x")},
				{Key: "customThing", Value: strLit("y"), Span: span(4, 3)},
			},
		}},
	}
	r := Validate(doc)
	requireErrors(t, r, "unknown datasource config key")
}

func TestRejectsInvalidConstraintRelationAndDefaultEdges(t *testing.T) {
	doc := &ast.Document{Datasources: []ast.DatasourceDecl{validDatasource()}, Models: []ast.ModelDecl{
		{Name: "User", Fields: []ast.FieldDecl{{Name: "id", Type: ast.FieldType{Name: "Int"}, Attributes: []ast.Attribute{{Name: "id"}}}}},
		{Name: "Post", Fields: []ast.FieldDecl{
			{Name: "id", Type: ast.FieldType{Name: "Int"}, Attributes: []ast.Attribute{{Name: "uniqe"}}},
			{Name: "userId", Type: ast.FieldType{Name: "String"}, Attributes: []ast.Attribute{{Name: "default", Args: []ast.AttributeArg{posArg(funcCall("anything"))}}}},
			{Name: "user", Type: ast.FieldType{Name: "User"}, Attributes: []ast.Attribute{{Name: "relation", Args: []ast.AttributeArg{namedArg("fields", arrayLit(ident("userId"))), namedArg("references", arrayLit(ident("id"), ident("id"))), namedArg("onDelete", ident("Explode"))}}}},
		}, Attributes: []ast.Attribute{{Name: "id", Args: []ast.AttributeArg{posArg(arrayLit())}}, {Name: "unique", Args: []ast.AttributeArg{posArg(arrayLit(ident("missing"), ident("missing")))}}}},
	}}
	r := Validate(doc)
	for _, want := range []string{"unknown field attribute", "unknown default function", "fields must not be empty", "unknown field", "duplicate field", "same length", "invalid referential action"} {
		requireErrors(t, r, want)
	}
}

func TestRejectsMalformedDatasource(t *testing.T) {
	doc := &ast.Document{Datasources: []ast.DatasourceDecl{{Name: "db", Entries: []ast.ConfigEntry{
		{Key: "provider", Value: ident("postgresql")}, {Key: "url", Value: funcCall("env", strLit("A"), strLit("B"))}, {Key: "url", Value: strLit("x")}, {Key: "schema", Value: strLit("public")}, {Key: "schemas", Value: arrayLit(strLit("public"), strLit("public"))},
	}}}}
	r := Validate(doc)
	for _, want := range []string{"provider must be a string", "duplicate datasource config key", `env("NAME")`, "mutually exclusive", "duplicate datasource schema"} {
		requireErrors(t, r, want)
	}
}

func TestPostgresIndexOwnershipDefaultScope(t *testing.T) {
	for _, settings := range []string{"", "  schemas = [\"public\",\"aux\"]\n"} {
		src := datasourceBlock("postgresql", settings) + `
model First {
 id Int @id
 @@index([id],name:"shared")
}
model Second {
 id Int @id
 @@schema("public")
 @@unmanagedIndex("shared")
}`
		requireErrors(t, validateSource(t, src), "conflicts with a managed index or key")
		requireErrors(t, validateSource(t, strings.Replace(src, `@@unmanagedIndex("shared")`, `@@index([id],name:"shared")`, 1)), "duplicate index name")
		requireErrors(t, validateSource(t, strings.Replace(src, `@@unmanagedIndex("shared")`, `@@unmanagedIndex("First_pkey")`, 1)), "conflicts with a managed index or key")
		requireNoErrors(t, validateSource(t, strings.Replace(src, `@@schema("public")`, `@@schema("aux")`, 1)))
	}
}

func TestIndexSQLBoundaries(t *testing.T) {
	validate := func(kind, option, name, sql string) *ValidationResult {
		attr := ast.Attribute{Name: kind, IsModelLevel: true, Args: []ast.AttributeArg{
			posArg(arrayLit(ident("email"))), namedArg("name", strLit(name)), namedArg(option, strLit(sql)),
		}}
		return Validate(&ast.Document{
			Datasources: []ast.DatasourceDecl{validDatasource()},
			Models:      []ast.ModelDecl{mkModel("User", []ast.FieldDecl{mkField("email", "String")}, attr)},
		})
	}
	for _, tc := range []struct{ kind, option string }{{"index", "where"}, {"index", "expression"}, {"unique", "expression"}} {
		for _, expr := range []string{" ", "email\x00", "email -- x", "email /*x*/", "email;", "'open", "(email", "email)"} {
			if !validate(tc.kind, tc.option, "by_email", expr).HasErrors() {
				t.Errorf("accepted @@%s %s %q", tc.kind, tc.option, expr)
			}
		}
		requireNoErrors(t, validate(tc.kind, tc.option, "by_email", "email <> ';--'"))
		if tc.option == "expression" {
			for _, name := range []string{"bad\x00name", "bad\nname", strings.Repeat("界", 22)} {
				requireErrors(t, validate(tc.kind, tc.option, name, "lower(email)"), "explicit non-empty name")
			}
		}
	}
}

func TestPostgresKeyAndCheckNames(t *testing.T) {
	src := datasourceBlock("postgresql", "") + `model Item {
 id Int @id
 value String @unique @map("token")
 seq Int
 @@map("items")
 @@unique([seq], name:"by_seq")
`
	for _, name := range []string{"items_pkey", "uq_items_token", "by_seq"} {
		requireErrors(t, validateSource(t, src+`@@check(name:"`+name+`",expression:"seq>0")}`), "conflicts with a primary or unique constraint")
	}
	for _, kind := range []string{"index", "unique"} {
		for _, name := range []string{strings.Repeat("a", 64), strings.Repeat("界", 22)} {
			requireErrors(t, validateSource(t, src+"@@"+kind+`([id], name:"`+name+`")}`), "at most 63 bytes")
		}
	}
	prefix := strings.Repeat("x", 63)
	requireErrors(t, validateSource(t, src+`@@index([seq], name:"`+prefix+`a")
 @@index([id], name:"`+prefix+`b")}`), "duplicate index name")
	requireNoErrors(t, validateSource(t, src+`@@check(name:"ordinary",expression:"seq>0")
 @@index([seq],name:"ordinary")}`))
}

func TestFunctionNamespaceWhitelist(t *testing.T) {
	src := datasourceBlock("postgresql", "schemas = [\"app\", \"audit\"]\n") + `function One {
 schema="outside"
 name="one"
 parameters=[]
 language="sql"
 returns="integer"
 body="SELECT 1"
}`
	requireErrors(t, validateSource(t, src), "not listed in datasource schemas")
	requireNoErrors(t, validateSource(t, strings.Replace(src, "outside", "audit", 1)))
}

func TestNamedInverseRequiresUniqueOwner(t *testing.T) {
	const schema = `
datasource db { provider="sqlite" url="unused" }
model Person {
 id Int @id
 written Document[] @relation("writer")
}
model Document {
 id Int @id
 writerId Int
 reviewerId Int
 writer Person @relation("writer",fields:[writerId],references:[id])
 reviewer Person @relation("reviewer",fields:[reviewerId],references:[id])
}
`
	requireNoErrors(t, validateSource(t, schema))
	for _, src := range []string{
		strings.Replace(schema, `"writer"`, `"typo"`, 1),
		strings.Replace(schema, `"reviewer"`, `"writer"`, 1),
	} {
		requireErrors(t, validateSource(t, src), "requires exactly one matching foreign key")
	}
	for _, bad := range []string{`""`, `"writer",onDelete:Cascade`, `"writer",references:[id]`} {
		requireErrors(t, validateSource(t, strings.Replace(schema, `"writer"`, bad, 1)), `@relation requires a "fields" argument`)
	}
}

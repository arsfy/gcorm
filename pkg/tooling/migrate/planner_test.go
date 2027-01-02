package migrate

import (
	"strings"
	"testing"

	"github.com/arsfy/gcorm/pkg/schema/ir"
)

// ---------------------------------------------------------------------------
// Test helpers
// ---------------------------------------------------------------------------

func testField(name, scalarType string) *ir.Field {
	return &ir.Field{
		Name:       name,
		Type:       ir.FieldKindScalar,
		ScalarType: scalarType,
	}
}

func testFieldOptional(name, scalarType string) *ir.Field {
	f := testField(name, scalarType)
	f.IsOptional = true
	return f
}

func testFieldWithDefault(name, scalarType string, def *ir.DefaultValue) *ir.Field {
	f := testField(name, scalarType)
	f.Default = def
	return f
}

func testModel(name string, fields ...*ir.Field) *ir.Model {
	pk := &ir.PrimaryKey{Fields: []string{"id"}}
	hasID := false
	for _, f := range fields {
		if f.Name == "id" {
			hasID = true
			break
		}
	}
	if !hasID {
		pk = nil
	}
	return &ir.Model{
		Name:       name,
		Fields:     fields,
		PrimaryKey: pk,
	}
}

func testSchema(models ...*ir.Model) *ir.Schema {
	return &ir.Schema{Models: models}
}

func testRelation(fromModel, toModel string, fields, references []string) *ir.Relation {
	return &ir.Relation{
		FromModel:  fromModel,
		ToModel:    toModel,
		Fields:     fields,
		References: references,
	}
}

// hasChange returns true if the changeset contains a change matching the given
// type and model (and optionally field, if non-empty).
func hasChange(cs *Changeset, ct ChangeType, model, field string) bool {
	for _, c := range cs.Changes {
		if c.Type == ct && c.Model == model {
			if field == "" || c.Field == field {
				return true
			}
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// Planner tests
// ---------------------------------------------------------------------------

func TestDiff_EmptyDiff(t *testing.T) {
	schema := testSchema(
		testModel("User", testField("id", "Int"), testField("name", "String")),
	)
	cs := Diff(schema, schema)
	if len(cs.Changes) != 0 {
		t.Errorf("expected 0 changes, got %d: %+v", len(cs.Changes), cs.Changes)
	}
}

func TestDiff_AddModel(t *testing.T) {
	old := testSchema()
	new := testSchema(testModel("User", testField("id", "Int"), testField("name", "String")))

	cs := Diff(old, new)
	if !hasChange(cs, CreateTable, "User", "") {
		t.Fatal("expected CreateTable for User")
	}
}

func TestDiff_DropModel(t *testing.T) {
	old := testSchema(testModel("User", testField("id", "Int")))
	new := testSchema()

	cs := Diff(old, new)
	if !hasChange(cs, DropTable, "User", "") {
		t.Fatal("expected DropTable for User")
	}
}

func TestDiff_AddColumn(t *testing.T) {
	old := testSchema(testModel("User", testField("id", "Int")))
	new := testSchema(testModel("User", testField("id", "Int"), testField("email", "String")))

	cs := Diff(old, new)
	if !hasChange(cs, AddColumn, "User", "email") {
		t.Fatal("expected AddColumn for email")
	}
}

func TestDiff_DropColumn(t *testing.T) {
	old := testSchema(testModel("User", testField("id", "Int"), testField("email", "String")))
	new := testSchema(testModel("User", testField("id", "Int")))

	cs := Diff(old, new)
	if !hasChange(cs, DropColumn, "User", "email") {
		t.Fatal("expected DropColumn for email")
	}
}

func TestDiff_TypeChange(t *testing.T) {
	old := testSchema(testModel("User", testField("id", "Int"), testField("age", "String")))
	new := testSchema(testModel("User", testField("id", "Int"), testField("age", "Int")))

	cs := Diff(old, new)
	if !hasChange(cs, AlterType, "User", "age") {
		t.Fatal("expected AlterType for age")
	}
}

func TestDiff_ListTypeSignature(t *testing.T) {
	oldSSHKeys := testField("sshkeys", "BigInt")
	oldSSHKeys.IsList = true
	newSSHKeys := testField("sshkeys", "BigInt")
	newSSHKeys.IsList = true

	cs := Diff(
		testSchema(testModel("Instance", testField("id", "Int"), oldSSHKeys)),
		testSchema(testModel("Instance", testField("id", "Int"), newSSHKeys)),
	)
	if hasChange(cs, AlterType, "Instance", "sshkeys") {
		t.Fatalf("expected matching BigInt[] fields not to alter type, got: %+v", cs.Changes)
	}

	newSSHKeys.IsList = false
	cs = Diff(
		testSchema(testModel("Instance", testField("id", "Int"), oldSSHKeys)),
		testSchema(testModel("Instance", testField("id", "Int"), newSSHKeys)),
	)
	if !hasChange(cs, AlterType, "Instance", "sshkeys") {
		t.Fatalf("expected BigInt[] to BigInt to alter type, got: %+v", cs.Changes)
	}
	if cs.Changes[0].OldValue != "BigInt[]" || cs.Changes[0].NewValue != "BigInt" {
		t.Fatalf("type values = %q -> %q, want BigInt[] -> BigInt", cs.Changes[0].OldValue, cs.Changes[0].NewValue)
	}
}

func TestDiff_NullabilityChange(t *testing.T) {
	old := testSchema(testModel("User", testField("id", "Int"), testField("bio", "String")))
	new := testSchema(testModel("User", testField("id", "Int"), testFieldOptional("bio", "String")))

	cs := Diff(old, new)
	if !hasChange(cs, AlterNull, "User", "bio") {
		t.Fatal("expected AlterNullability for bio")
	}
}

func TestDiff_DefaultChange(t *testing.T) {
	old := testSchema(testModel("User",
		testField("id", "Int"),
		testField("uid", "UUID"),
	))
	new := testSchema(testModel("User",
		testField("id", "Int"),
		testFieldWithDefault("uid", "UUID", &ir.DefaultValue{IsFunction: true, FuncName: "uuid"}),
	))

	cs := Diff(old, new)
	if !hasChange(cs, AlterDefault, "User", "uid") {
		t.Fatal("expected AlterDefault for uid")
	}
}

func TestDiff_DropFieldUniqueUsesIntrospectedConstraintName(t *testing.T) {
	email := testField("email", "String")
	email.IsUnique = true
	oldUser := testModel("users", testField("id", "Int"), email)
	oldUser.UniqueConstraints = []*ir.UniqueConstraint{{
		Name:   "users_email_key",
		Fields: []string{"email"},
	}}
	newUser := testModel("users", testField("id", "Int"), testField("email", "String"))

	cs := Diff(testSchema(oldUser), testSchema(newUser))
	if len(cs.Changes) != 1 || cs.Changes[0].Type != DropUnique {
		t.Fatalf("expected one DropUnique, got: %+v", cs.Changes)
	}
	if cs.Changes[0].OldValue != "users_email_key" {
		t.Fatalf("DropUnique OldValue = %q, want users_email_key", cs.Changes[0].OldValue)
	}
}

func TestDiff_FieldUniqueMatchesNamedDatabaseConstraintByFields(t *testing.T) {
	email := testField("email", "String")
	email.IsUnique = true
	oldUser := testModel("users", testField("id", "Int"), email)
	oldUser.UniqueConstraints = []*ir.UniqueConstraint{{
		Name:   "users_email_key",
		Fields: []string{"email"},
	}}
	newEmail := testField("email", "String")
	newEmail.IsUnique = true
	newUser := testModel("users", testField("id", "Int"), newEmail)

	cs := Diff(testSchema(oldUser), testSchema(newUser))
	if len(cs.Changes) != 0 {
		t.Fatalf("expected named DB unique to match field @unique by fields, got: %+v", cs.Changes)
	}
}

func TestDiff_AddIndex(t *testing.T) {
	userOld := testModel("User", testField("id", "Int"), testField("email", "String"))
	userNew := testModel("User", testField("id", "Int"), testField("email", "String"))
	userNew.Indexes = []*ir.Index{{Name: "idx_email", Fields: []string{"email"}}}

	cs := Diff(testSchema(userOld), testSchema(userNew))
	if !hasChange(cs, AddIndex, "User", "") {
		t.Fatal("expected AddIndex for email index")
	}
}

func TestDDLExpressionUniqueIndex(t *testing.T) {
	user := testModel("User", testField("id", "Int"), testField("email", "String"))
	user.DBName = "users"
	user.Indexes = []*ir.Index{{
		Name:     "uq_users_email_ci",
		Fields:   []string{"email"},
		Columns:  []ir.IndexColumn{{Field: "email", Expression: "lower(email)"}},
		IsUnique: true,
	}}

	cs := Diff(nil, testSchema(user))
	sql := DDLGenerator{Dialect: "postgresql", Schema: cs.New}.GenerateUp(cs)
	want := `CREATE UNIQUE INDEX "uq_users_email_ci" ON "users" (lower(email));`
	if !strings.Contains(sql, want) {
		t.Fatalf("missing expression unique index SQL:\nwant: %s\n got:\n%s", want, sql)
	}
}

func TestDDLExpressionIndexPreservesCommas(t *testing.T) {
	change := Change{
		Type:     AddIndex,
		Model:    "users",
		NewValue: "idx_users_email_fallback",
		Details: map[string]string{
			"fields":      "email",
			"expressions": `["lower(COALESCE(email, ''))"]`,
		},
	}
	want := `CREATE INDEX "idx_users_email_fallback" ON "users" (lower(COALESCE(email, '')));`
	if got := (DDLGenerator{Dialect: "postgresql"}).addIndexSQL(change); got != want {
		t.Fatalf("expression index SQL = %q, want %q", got, want)
	}
}

func TestDiffExpressionIndexMatchesIntrospection(t *testing.T) {
	oldUser := testModel("User", testField("email", "String"))
	oldUser.DBName = "users"
	oldUser.Indexes = []*ir.Index{{
		Name:     "uq_users_email_ci",
		Fields:   []string{""},
		Columns:  []ir.IndexColumn{{Expression: "(lower(email))", Sort: "ASC", OpClass: "text_ops"}},
		IsUnique: true,
	}}
	newUser := testModel("User", testField("email", "String"))
	newUser.DBName = "users"
	newUser.Indexes = []*ir.Index{{
		Name:     "uq_users_email_ci",
		Fields:   []string{"email"},
		Columns:  []ir.IndexColumn{{Field: "email", Expression: "lower(email)"}},
		IsUnique: true,
	}}

	cs := Diff(testSchema(oldUser), testSchema(newUser))
	if len(cs.Changes) != 0 {
		t.Fatalf("equivalent expression index should be stable, got %+v", cs.Changes)
	}
}

func TestDiffExpressionIndexNormalizesPostgresTextCast(t *testing.T) {
	oldUser := testModel("User", testField("email", "String"))
	oldUser.DBName = "users"
	oldUser.Indexes = []*ir.Index{{
		Name:    "idx_users_email_ci",
		Fields:  []string{""},
		Columns: []ir.IndexColumn{{Expression: "lower((email)::text)", Sort: "ASC", OpClass: "text_ops"}},
	}}
	newUser := testModel("User", testField("email", "String"))
	newUser.DBName = "users"
	newUser.Indexes = []*ir.Index{{
		Name:    "idx_users_email_ci",
		Fields:  []string{"email"},
		Columns: []ir.IndexColumn{{Field: "email", Expression: "lower(email)"}},
	}}

	if changes := Diff(testSchema(oldUser), testSchema(newUser)).Changes; len(changes) != 0 {
		t.Fatalf("postgres text cast should not recreate expression index: %+v", changes)
	}
}

func TestDiffExpressionIndexNormalizesPostgresCaseAndEnumCast(t *testing.T) {
	oldAlert := testModel(
		"AlertInstance",
		testField("ruleId", "String"),
		testField("fingerprint", "String"),
		&ir.Field{Name: "status", Type: ir.FieldKindEnum, EnumType: "AlertStatus"},
	)
	oldAlert.DBName = "alert_instances"
	oldAlert.Indexes = []*ir.Index{{
		Name:   "alert_instances_active_fingerprint_key",
		Fields: []string{"rule_id", ""},
		Columns: []ir.IndexColumn{
			{Field: "rule_id", OpClass: "uuid_ops"},
			{Expression: "(\nCASE\n    WHEN (status <> 'RESOLVED'::\"AlertStatus\") THEN fingerprint\n    ELSE NULL::text\nEND)", OpClass: "text_ops"},
		},
		IsUnique: true,
	}}
	oldSchema := testSchema(oldAlert)
	oldSchema.Enums = []*ir.Enum{{Name: "AlertStatus"}}

	newAlert := testModel(
		"AlertInstance",
		testField("ruleId", "String"),
		testField("fingerprint", "String"),
		&ir.Field{Name: "status", Type: ir.FieldKindEnum, EnumType: "AlertStatus"},
	)
	newAlert.DBName = "alert_instances"
	newAlert.Fields[0].DBName = "rule_id"
	newAlert.Indexes = []*ir.Index{{
		Name:   "alert_instances_active_fingerprint_key",
		Fields: []string{"ruleId", "fingerprint"},
		Columns: []ir.IndexColumn{
			{Field: "ruleId"},
			{Field: "fingerprint", Expression: "(CASE WHEN status <> 'RESOLVED' THEN fingerprint END)"},
		},
		IsUnique: true,
	}}
	newSchema := testSchema(newAlert)
	newSchema.Enums = []*ir.Enum{{Name: "AlertStatus"}}

	if changes := Diff(oldSchema, newSchema).Changes; len(changes) != 0 {
		t.Fatalf("PostgreSQL CASE and enum normalization should keep the index stable: %+v", changes)
	}
}

func TestNormalizeIndexExpressionPreservesNonEnumCastAndCaseElse(t *testing.T) {
	enumTypes := map[string]struct{}{"AlertStatus": {}}
	got := normalizeIndexExpressionWithEnums(
		`CASE WHEN (since > '1 day'::interval) THEN value ELSE 0 END`,
		enumTypes,
	)
	want := `CASE WHEN since > '1 day'::interval THEN value ELSE 0 END`
	if got != want {
		t.Fatalf("normalized expression = %q, want %q", got, want)
	}
}

func TestNormalizeIndexExpressionPreservesQuotedParentheses(t *testing.T) {
	got := indexNormalizer{columnTypes: map[string]string{"email": "character varying(255)"}}.expression(`coalesce((email)::text, '(')`)
	want := `COALESCE(email, '(')`
	if got != want {
		t.Fatalf("normalized expression = %q, want %q", got, want)
	}
}

func TestUniqueConstraintToExpressionIndexDropsBeforeCreate(t *testing.T) {
	oldUser := testModel("User", testField("email", "String"))
	oldUser.DBName = "users"
	oldUser.UniqueConstraints = []*ir.UniqueConstraint{{Name: "uq_users_email_ci", Fields: []string{"email"}}}
	newUser := testModel("User", testField("email", "String"))
	newUser.DBName = "users"
	newUser.Indexes = []*ir.Index{{
		Name:     "uq_users_email_ci",
		Fields:   []string{"email"},
		Columns:  []ir.IndexColumn{{Field: "email", Expression: "lower(email)"}},
		IsUnique: true,
	}}

	cs := Diff(testSchema(oldUser), testSchema(newUser))
	sql := (DDLGenerator{Dialect: "postgresql", Schema: cs.New}).GenerateUp(cs)
	drop := strings.Index(sql, `DROP CONSTRAINT IF EXISTS "uq_users_email_ci"`)
	create := strings.Index(sql, `CREATE UNIQUE INDEX "uq_users_email_ci"`)
	if drop < 0 || create < 0 || drop > create {
		t.Fatalf("unique conversion must drop before create:\n%s", sql)
	}
}

func TestUnnamedUniqueDropCoversCanonicalAndLegacyNames(t *testing.T) {
	change := Change{Type: DropUnique, Model: "users", Details: map[string]string{"fields": "email"}}
	sql := (DDLGenerator{Dialect: "postgresql"}).dropUniqueSQL(change)
	for _, name := range []string{`"uq_users_email"`, `"users_email_key"`} {
		if !strings.Contains(sql, name) {
			t.Fatalf("drop SQL %q does not include %s", sql, name)
		}
	}
}

func TestExpressionIndexRollbackFromIntrospectionKeepsExpression(t *testing.T) {
	change := Change{
		Type:     DropIndex,
		Model:    "users",
		OldValue: "idx_users_email_ci",
		Details: map[string]string{
			"fields":      "",
			"expressions": `["lower(email)"]`,
			"unique":      "false",
		},
	}
	cs := &Changeset{Changes: []Change{change}}
	down := (DDLGenerator{Dialect: "postgresql"}).GenerateDown(cs)
	want := `CREATE INDEX "idx_users_email_ci" ON "users" (lower(email));`
	if !strings.Contains(down, want) {
		t.Fatalf("down SQL = %q, want %q", down, want)
	}
}

func TestExpressionIndexDDLRejectsNonPostgres(t *testing.T) {
	change := Change{
		Type:     AddIndex,
		Model:    "users",
		NewValue: "idx_users_email_ci",
		Details: map[string]string{
			"fields":      "email",
			"expressions": `["lower(email)"]`,
		},
	}
	if sql := (DDLGenerator{Dialect: "mysql"}).addIndexSQL(change); !strings.Contains(sql, "not supported") {
		t.Fatalf("mysql expression index SQL = %q", sql)
	}
}

func TestExplicitUniqueRenameRecreatesConstraint(t *testing.T) {
	oldUser := testModel("User", testField("email", "String"))
	oldUser.UniqueConstraints = []*ir.UniqueConstraint{{Name: "uq_old", Fields: []string{"email"}}}
	newUser := testModel("User", testField("email", "String"))
	newUser.UniqueConstraints = []*ir.UniqueConstraint{{Name: "uq_new", Fields: []string{"email"}}}
	changes := Diff(testSchema(oldUser), testSchema(newUser)).Changes
	if len(changes) != 2 || changes[0].Type != DropUnique || changes[1].Type != AddUnique {
		t.Fatalf("unique rename changes = %+v", changes)
	}
}

func TestDiff_IndexOptionsTriggerRecreate(t *testing.T) {
	userOld := testModel("User", testField("id", "Int"), testField("email", "String"))
	userOld.Indexes = []*ir.Index{{
		Name:   "idx_email",
		Fields: []string{"email"},
		Columns: []ir.IndexColumn{{
			Field: "email",
			Sort:  "ASC",
		}},
	}}

	userNew := testModel("User", testField("id", "Int"), testField("email", "String"))
	userNew.Indexes = []*ir.Index{{
		Name:   "idx_email",
		Fields: []string{"email"},
		Where:  "email IS NOT NULL",
		Columns: []ir.IndexColumn{{
			Field:   "email",
			Sort:    "DESC",
			Nulls:   "LAST",
			OpClass: "text_pattern_ops",
		}},
	}}

	cs := Diff(testSchema(userOld), testSchema(userNew))
	if len(cs.Changes) != 2 || cs.Changes[0].Type != DropIndex || cs.Changes[1].Type != AddIndex {
		t.Fatalf("expected drop/add index for option change, got: %+v", cs.Changes)
	}
	add := cs.Changes[1]
	if add.Details["where"] != "email IS NOT NULL" {
		t.Fatalf("where detail = %q", add.Details["where"])
	}
	if add.Details["sorts"] != "DESC" || add.Details["nulls"] != "LAST" || add.Details["opclasses"] != "text_pattern_ops" {
		t.Fatalf("details = %+v", add.Details)
	}
}

func TestDiff_IndexSignatureNormalizesPostgreSQLDefaults(t *testing.T) {
	oldPost := testModel("Post", testField("id", "Int"), testField("status", "BigInt"), testField("publishedAt", "DateTime"))
	oldPost.DBName = "posts"
	oldPost.Fields[2].DBName = "published_at"
	oldPost.Indexes = []*ir.Index{{
		Name:   "idx_posts_status_published_at",
		Fields: []string{"status", "published_at"},
		Where:  "((status = 1) AND (published_at IS NOT NULL))",
		Columns: []ir.IndexColumn{
			{Field: "status"},
			{Field: "published_at"},
		},
	}}

	newPost := testModel("Post", testField("id", "Int"), testField("status", "BigInt"), testField("publishedAt", "DateTime"))
	newPost.DBName = "posts"
	newPost.Fields[2].DBName = "published_at"
	newPost.Indexes = []*ir.Index{{
		Name:   "idx_posts_status_published_at",
		Fields: []string{"status", "publishedAt"},
		Where:  "status = 1 AND published_at IS NOT NULL",
		Columns: []ir.IndexColumn{
			{
				Field:     "status",
				Sort:      "ASC",
				Nulls:     "LAST",
				OpClass:   "int8_ops",
				Collation: "pg_catalog.default",
			},
			{
				Field:     "publishedAt",
				Sort:      "ASC",
				Nulls:     "LAST",
				OpClass:   "timestamptz_ops",
				Collation: "pg_catalog.default",
			},
		},
	}}

	cs := Diff(testSchema(oldPost), testSchema(newPost))
	if len(cs.Changes) != 0 {
		t.Fatalf("expected PostgreSQL default index options to be stable, got: %+v", cs.Changes)
	}
}

func TestDiff_IndexSignatureNormalizesPostgreSQLTextLiteralCasts(t *testing.T) {
	oldOrder := testModel(
		"Order",
		testField("id", "String"),
		testField("user", "BigInt"),
		testField("name", "String"),
		testField("status", "SmallInt"),
		testField("orderPrice", "BigInt"),
		testField("createTime", "DateTime"),
	)
	oldOrder.DBName = "orders"
	oldOrder.Fields[4].DBName = "order_price"
	oldOrder.Fields[5].DBName = "create_time"
	oldOrder.Indexes = []*ir.Index{{
		Name:   "idx_orders_add_funds_reuse",
		Fields: []string{"user", "order_price", "create_time"},
		Where:  "((status = 0) AND (name = 'Add Funds'::text))",
		Columns: []ir.IndexColumn{
			{Field: "user"},
			{Field: "order_price"},
			{Field: "create_time", Sort: "DESC", Nulls: "LAST"},
		},
	}}

	newOrder := testModel(
		"Order",
		testField("id", "String"),
		testField("user", "BigInt"),
		testField("name", "String"),
		testField("status", "SmallInt"),
		testField("orderPrice", "BigInt"),
		testField("createTime", "DateTime"),
	)
	newOrder.DBName = "orders"
	newOrder.Fields[4].DBName = "order_price"
	newOrder.Fields[5].DBName = "create_time"
	newOrder.Indexes = []*ir.Index{{
		Name:   "idx_orders_add_funds_reuse",
		Fields: []string{"user", "orderPrice", "createTime"},
		Where:  "status = 0 AND name = 'Add Funds'",
		Columns: []ir.IndexColumn{
			{Field: "user", Sort: "ASC", Nulls: "LAST", OpClass: "int8_ops"},
			{Field: "orderPrice", Sort: "ASC", Nulls: "LAST", OpClass: "int8_ops"},
			{Field: "createTime", Sort: "DESC", Nulls: "LAST", OpClass: "timestamptz_ops"},
		},
	}}

	cs := Diff(testSchema(oldOrder), testSchema(newOrder))
	if len(cs.Changes) != 0 {
		t.Fatalf("expected PostgreSQL text literal casts in partial index predicate to be stable, got: %+v", cs.Changes)
	}
}

func TestDiff_DefaultIndexNameMatchesIntrospectedIndex(t *testing.T) {
	oldPost := testModel("Post", testField("id", "Int"), testField("change", "String"))
	oldPost.DBName = "posts"
	oldPost.Indexes = []*ir.Index{{Name: "idx_posts_change", Fields: []string{"change"}}}

	newPost := testModel("Post", testField("id", "Int"), testField("change", "String"))
	newPost.DBName = "posts"
	newPost.Indexes = []*ir.Index{{Fields: []string{"change"}}}

	cs := Diff(testSchema(oldPost), testSchema(newPost))
	if hasChange(cs, AddIndex, "posts", "") || hasChange(cs, DropIndex, "posts", "") {
		t.Fatalf("expected default-named existing index to be reused, got changes: %+v", cs.Changes)
	}
}

func TestDiff_ComplexScenario(t *testing.T) {
	old := testSchema(
		testModel("User", testField("id", "Int"), testField("name", "String"), testField("age", "String")),
		testModel("Post", testField("id", "Int"), testField("title", "String")),
	)
	new := testSchema(
		testModel("User",
			testField("id", "Int"),
			testField("name", "String"),
			testField("age", "Int"),      // type change
			testField("email", "String"), // new column
		),
		// Post removed, Comment added
		testModel("Comment", testField("id", "Int"), testField("body", "String")),
	)

	cs := Diff(old, new)

	// Expect: AlterType(age), AddColumn(email), DropTable(Post), CreateTable(Comment) = 4 minimum
	if len(cs.Changes) < 4 {
		t.Errorf("expected at least 4 changes, got %d: %+v", len(cs.Changes), cs.Changes)
	}

	if !hasChange(cs, AlterType, "User", "age") {
		t.Error("missing AlterType for User.age")
	}
	if !hasChange(cs, AddColumn, "User", "email") {
		t.Error("missing AddColumn for User.email")
	}
	if !hasChange(cs, DropTable, "Post", "") {
		t.Error("missing DropTable for Post")
	}
	if !hasChange(cs, CreateTable, "Comment", "") {
		t.Error("missing CreateTable for Comment")
	}
}

func TestDiff_RollbackSafety(t *testing.T) {
	tests := []struct {
		ct   ChangeType
		want RollbackSafety
	}{
		{CreateTable, SafeRollback},
		{AddColumn, SafeRollback},
		{AddIndex, SafeRollback},
		{DropTable, DestructiveRollback},
		{DropColumn, DestructiveRollback},
		{DropIndex, DestructiveRollback},
		{AlterType, ReviewRequired},
		{AlterNull, ReviewRequired},
		{AlterDefault, ReviewRequired},
		{ChangePK, ReviewRequired},
	}
	for _, tt := range tests {
		got := classifyRollback(tt.ct)
		if got != tt.want {
			t.Errorf("classifyRollback(%s) = %s, want %s", tt.ct, got, tt.want)
		}
	}
}

func TestDiff_NilSchemas(t *testing.T) {
	user := testSchema(testModel("User", testField("id", "Int")))

	// nil old → treat as empty → should produce CreateTable
	cs1 := Diff(nil, user)
	if !hasChange(cs1, CreateTable, "User", "") {
		t.Error("Diff(nil, schema) should produce CreateTable")
	}

	// nil new → treat as empty → should produce DropTable
	cs2 := Diff(user, nil)
	if !hasChange(cs2, DropTable, "User", "") {
		t.Error("Diff(schema, nil) should produce DropTable")
	}
}

// ---------------------------------------------------------------------------
// DDL generator tests
// ---------------------------------------------------------------------------

func buildCreateTableChangeset() *Changeset {
	user := testModel("User",
		testField("id", "Int"),
		testField("rank", "SmallInt"),
		testField("email", "String"),
	)
	schema := testSchema(user)
	return &Changeset{
		Changes: []Change{
			{Type: CreateTable, Model: "User", Rollback: SafeRollback},
			{Type: AddColumn, Model: "User", Field: "name", NewValue: "String", Rollback: SafeRollback},
		},
		New: schema,
	}
}

func TestDDLGenerateUp_PostgreSQL(t *testing.T) {
	cs := buildCreateTableChangeset()
	gen := DDLGenerator{Dialect: "postgresql", Schema: cs.New}

	sql := gen.GenerateUp(cs)

	if !strings.Contains(sql, "CREATE TABLE") {
		t.Error("expected CREATE TABLE in output")
	}
	if !strings.Contains(sql, `"User"`) {
		t.Errorf("expected quoted table name, got:\n%s", sql)
	}
	if !strings.Contains(sql, `"id"`) {
		t.Error("expected quoted column id")
	}
	if !strings.Contains(sql, "INTEGER") {
		t.Error("expected INTEGER type for id")
	}
	if !strings.Contains(sql, "SMALLINT") {
		t.Error("expected SMALLINT type for rank")
	}
	if !strings.Contains(sql, "TEXT") {
		t.Error("expected TEXT type for email/name")
	}
	if !strings.Contains(sql, "ADD COLUMN") {
		t.Error("expected ADD COLUMN for name")
	}
}

func TestDDLGenerateUp_PostgreSQLDefaultFunctions(t *testing.T) {
	user := testModel("users",
		testFieldWithDefault("id", "String", &ir.DefaultValue{IsFunction: true, FuncName: "uuid"}),
		testFieldWithDefault("createdAt", "DateTime", &ir.DefaultValue{IsFunction: true, FuncName: "now"}),
	)
	cs := &Changeset{
		Changes: []Change{{Type: CreateTable, Model: "users", Rollback: SafeRollback}},
		New:     testSchema(user),
	}
	gen := DDLGenerator{Dialect: "postgresql", Schema: cs.New}

	sql := gen.GenerateUp(cs)

	if !strings.Contains(sql, "DEFAULT gen_random_uuid()") {
		t.Fatalf("expected PostgreSQL UUID default mapping, got:\n%s", sql)
	}
	if !strings.Contains(sql, "DEFAULT NOW()") {
		t.Fatalf("expected PostgreSQL now() default mapping, got:\n%s", sql)
	}
	if !strings.Contains(sql, `"created_at"`) {
		t.Fatalf("expected camelCase field to use snake_case column, got:\n%s", sql)
	}
	if strings.Contains(sql, `"createdAt"`) {
		t.Fatalf("unexpected camelCase column in DDL:\n%s", sql)
	}
	if strings.Contains(sql, "DEFAULT uuid()") {
		t.Fatalf("unexpected raw uuid() default in PostgreSQL DDL:\n%s", sql)
	}
	if strings.Contains(sql, "DEFAULT now()") {
		t.Fatalf("unexpected raw now() default in PostgreSQL DDL:\n%s", sql)
	}
}

func TestDDLGenerateUp_PostgreSQLAutoIncrementIsColumnClause(t *testing.T) {
	table := testModel("datasets",
		testFieldWithDefault("id", "BigInt", &ir.DefaultValue{IsFunction: true, FuncName: "autoincrement"}),
	)
	cs := &Changeset{
		Changes: []Change{{Type: CreateTable, Model: "datasets", Rollback: SafeRollback}},
		New:     testSchema(table),
	}

	sql := DDLGenerator{Dialect: "postgresql", Schema: cs.New}.GenerateUp(cs)

	if strings.Contains(sql, "DEFAULT GENERATED BY DEFAULT AS IDENTITY") {
		t.Fatalf("autoincrement must not be emitted as DEFAULT expression:\n%s", sql)
	}
	if !strings.Contains(sql, `"id" BIGINT GENERATED BY DEFAULT AS IDENTITY NOT NULL`) {
		t.Fatalf("expected PostgreSQL identity column clause, got:\n%s", sql)
	}
}

func TestDDLGenerateUp_SQLiteAutoIncrementPrimaryKeyIsInline(t *testing.T) {
	table := testModel("provider",
		testFieldWithDefault("id", "Int", &ir.DefaultValue{IsFunction: true, FuncName: "autoincrement"}),
		testField("provider", "String"),
	)
	cs := &Changeset{
		Changes: []Change{{Type: CreateTable, Model: "provider", Rollback: SafeRollback}},
		New:     testSchema(table),
	}

	sql := DDLGenerator{Dialect: "sqlite", Schema: cs.New}.GenerateUp(cs)

	if !strings.Contains(sql, `"id" INTEGER PRIMARY KEY AUTOINCREMENT`) {
		t.Fatalf("expected SQLite autoincrement primary key to be inline, got:\n%s", sql)
	}
	if strings.Contains(sql, `"id" INTEGER AUTOINCREMENT`) {
		t.Fatalf("unexpected standalone AUTOINCREMENT clause:\n%s", sql)
	}
	if strings.Contains(sql, `PRIMARY KEY ("id")`) {
		t.Fatalf("unexpected duplicate table-level primary key:\n%s", sql)
	}
}

func TestDDLAlterDefaultPostgreSQLAutoIncrementUsesIdentity(t *testing.T) {
	change := Change{
		Type:     AlterDefault,
		Model:    "datasets",
		Field:    "id",
		NewValue: "autoincrement()",
	}

	sql := DDLGenerator{Dialect: "postgresql"}.alterDefaultSQL(change)
	if !strings.HasPrefix(sql, `ALTER TABLE "datasets" ALTER COLUMN "id" ADD GENERATED BY DEFAULT AS IDENTITY;`+"\nSELECT setval(") {
		t.Fatalf("alter default SQL = %q", sql)
	}
}

func TestColumnNameDefaultsToSnakeCase(t *testing.T) {
	field := testField("abcAbc", "String")
	if got := columnName(field); got != "abc_abc" {
		t.Fatalf("columnName() = %q, want %q", got, "abc_abc")
	}

	field.DBName = "custom_column"
	if got := columnName(field); got != "custom_column" {
		t.Fatalf("columnName() with DBName = %q, want %q", got, "custom_column")
	}
}

func TestDDLAlterDefaultUsesDialectMapping(t *testing.T) {
	gen := DDLGenerator{Dialect: "postgresql"}
	sql := gen.alterDefaultSQL(Change{Type: AlterDefault, Model: "users", Field: "id", NewValue: "uuid()"})

	if !strings.Contains(sql, "SET DEFAULT gen_random_uuid()") {
		t.Fatalf("expected PostgreSQL UUID default mapping in ALTER DEFAULT, got:\n%s", sql)
	}
}

func TestDDLAlterDefaultPostgreSQLArrayUsesStructuredDefault(t *testing.T) {
	oldModel := testModel("OIDCProvider",
		testField("id", "String"),
	)
	oldModel.DBName = "oidc_providers"
	scopes := testField("scopes", "String")
	scopes.IsList = true
	scopes.Default = &ir.DefaultValue{IsArray: true, ArrayValue: []string{"openid", "email", "profile"}}
	newModel := testModel("OIDCProvider",
		testField("id", "String"),
		scopes,
	)
	newModel.DBName = "oidc_providers"
	cs := &Changeset{
		Changes: []Change{{
			Type:     AlterDefault,
			Model:    "oidc_providers",
			Field:    "scopes",
			NewValue: "[openid,email,profile]",
		}},
		Old: testSchema(oldModel),
		New: testSchema(newModel),
	}

	sql := DDLGenerator{Dialect: "postgresql", Schema: cs.New}.GenerateUp(cs)

	if !strings.Contains(sql, `ALTER TABLE "oidc_providers" ALTER COLUMN "scopes" SET DEFAULT ARRAY['openid', 'email', 'profile']::TEXT[];`) {
		t.Fatalf("expected PostgreSQL array default mapping, got:\n%s", sql)
	}
	if strings.Contains(sql, `"'[openid,email,profile]'"`) || strings.Contains(sql, `'[openid,email,profile]'`) {
		t.Fatalf("unexpected string literal array default:\n%s", sql)
	}
}

func TestDiffAddsForeignKeysForNewTables(t *testing.T) {
	user := testModel("User", testField("id", "String"))
	user.DBName = "users"
	post := testModel(
		"Post",
		testField("id", "String"),
		testField("authorId", "String"),
	)
	post.DBName = "posts"
	post.Relations = []*ir.Relation{testRelation("Post", "User", []string{"authorId"}, []string{"id"})}

	cs := Diff(&ir.Schema{}, testSchema(post, user))

	if !hasChange(cs, CreateTable, "posts", "") {
		t.Fatal("expected CreateTable for posts")
	}
	if !hasChange(cs, CreateTable, "users", "") {
		t.Fatal("expected CreateTable for users")
	}
	if !hasChange(cs, AddFK, "posts", "") {
		t.Fatal("expected AddFK for posts in initial schema")
	}
}

func TestDDLGenerateUpOrdersForeignKeysAfterTables(t *testing.T) {
	user := testModel("User", testField("id", "String"))
	user.DBName = "users"
	post := testModel(
		"Post",
		testFieldWithDefault("id", "String", &ir.DefaultValue{IsFunction: true, FuncName: "uuid"}),
		testField("authorId", "String"),
	)
	post.DBName = "posts"
	post.Relations = []*ir.Relation{testRelation("Post", "User", []string{"authorId"}, []string{"id"})}

	newSchema := testSchema(post, user)
	cs := Diff(&ir.Schema{}, newSchema)
	gen := DDLGenerator{Dialect: "postgresql", Schema: newSchema}

	sql := gen.GenerateUp(cs)

	usersIdx := strings.Index(sql, `CREATE TABLE "users"`)
	postsIdx := strings.Index(sql, `CREATE TABLE "posts"`)
	fkIdx := strings.Index(sql, `ALTER TABLE "posts" ADD CONSTRAINT "fk_posts_author_id" FOREIGN KEY ("author_id") REFERENCES "users" ("id")`)
	if usersIdx == -1 || postsIdx == -1 || fkIdx == -1 {
		t.Fatalf("expected users table, posts table, and FK statement in SQL:\n%s", sql)
	}
	if fkIdx < usersIdx || fkIdx < postsIdx {
		t.Fatalf("expected FK statement after both CREATE TABLE statements:\n%s", sql)
	}
	postsCreateEnd := strings.Index(sql[postsIdx:], `);`)
	if postsCreateEnd == -1 {
		t.Fatalf("could not locate end of posts CREATE TABLE statement:\n%s", sql)
	}
	postsCreateSQL := sql[postsIdx : postsIdx+postsCreateEnd+2]
	if strings.Contains(postsCreateSQL, `FOREIGN KEY`) {
		t.Fatalf("expected CREATE TABLE posts without inline foreign key:\n%s", postsCreateSQL)
	}
}

func TestDDLForeignKeyReferentialActions(t *testing.T) {
	tag := testModel("Tag", testField("id", "BigInt"))
	tag.DBName = "tags"
	post := testModel("Post", testField("id", "BigInt"))
	post.DBName = "posts"
	postTag := testModel(
		"PostTag",
		testField("tagId", "BigInt"),
		testField("postId", "BigInt"),
	)
	postTag.DBName = "post_tags"
	postTag.PrimaryKey = &ir.PrimaryKey{Fields: []string{"tagId", "postId"}, IsComposite: true}
	tagRel := testRelation("PostTag", "Tag", []string{"tagId"}, []string{"id"})
	tagRel.OnDelete = "Cascade"
	postRel := testRelation("PostTag", "Post", []string{"postId"}, []string{"id"})
	postRel.OnDelete = "Cascade"
	postTag.Relations = []*ir.Relation{tagRel, postRel}

	newSchema := testSchema(post, postTag, tag)
	cs := Diff(&ir.Schema{}, newSchema)
	gen := DDLGenerator{Dialect: "postgresql", Schema: newSchema}

	sql := gen.GenerateUp(cs)

	expected := []string{
		`ALTER TABLE "post_tags" ADD CONSTRAINT "fk_post_tags_post_id" FOREIGN KEY ("post_id") REFERENCES "posts" ("id") ON DELETE CASCADE;`,
		`ALTER TABLE "post_tags" ADD CONSTRAINT "fk_post_tags_tag_id" FOREIGN KEY ("tag_id") REFERENCES "tags" ("id") ON DELETE CASCADE;`,
	}
	for _, want := range expected {
		if !strings.Contains(sql, want) {
			t.Fatalf("expected FK SQL %q, got:\n%s", want, sql)
		}
	}
}

func TestDiffDetectsForeignKeyReferentialActionChange(t *testing.T) {
	user := testModel("User", testField("id", "String"))
	user.DBName = "users"
	oldPost := testModel("Post", testField("id", "String"), testField("authorId", "String"))
	oldPost.DBName = "posts"
	oldRel := testRelation("Post", "User", []string{"authorId"}, []string{"id"})
	oldRel.ConstraintName = "posts_author_id_fkey"
	oldPost.Relations = []*ir.Relation{oldRel}

	newPost := testModel("Post", testField("id", "String"), testField("authorId", "String"))
	newPost.DBName = "posts"
	newRel := testRelation("Post", "User", []string{"authorId"}, []string{"id"})
	newRel.OnDelete = "Cascade"
	newPost.Relations = []*ir.Relation{newRel}

	cs := Diff(testSchema(oldPost, user), testSchema(newPost, user))
	if !hasChange(cs, DropFK, "posts", "") || !hasChange(cs, AddFK, "posts", "") {
		t.Fatalf("expected FK action change to drop and re-add FK, got: %+v", cs.Changes)
	}
	var drop *Change
	for i := range cs.Changes {
		if cs.Changes[i].Type == DropFK {
			drop = &cs.Changes[i]
			break
		}
	}
	if drop == nil || drop.Details["name"] != "posts_author_id_fkey" {
		t.Fatalf("expected DropFK to carry existing constraint name, got: %+v", cs.Changes)
	}
	if drop.Rollback != SafeRollback {
		t.Fatalf("referential action replacement DropFK rollback = %s, want safe", drop.Rollback)
	}
}

func TestDiffRemovingForeignKeyRemainsDestructive(t *testing.T) {
	user := testModel("User", testField("id", "String"))
	user.DBName = "users"
	oldPost := testModel("Post", testField("id", "String"), testField("authorId", "String"))
	oldPost.DBName = "posts"
	oldPost.Relations = []*ir.Relation{testRelation("Post", "User", []string{"authorId"}, []string{"id"})}
	newPost := testModel("Post", testField("id", "String"), testField("authorId", "String"))
	newPost.DBName = "posts"

	cs := Diff(testSchema(oldPost, user), testSchema(newPost, user))
	var drop *Change
	for i := range cs.Changes {
		if cs.Changes[i].Type == DropFK {
			drop = &cs.Changes[i]
			break
		}
	}
	if drop == nil {
		t.Fatalf("expected DropFK, got: %+v", cs.Changes)
	}
	if drop.Rollback != DestructiveRollback {
		t.Fatalf("removed FK rollback = %s, want destructive", drop.Rollback)
	}
}

func TestDDLGenerateUpDropsTablesByDependency(t *testing.T) {
	user := testModel("User", testField("id", "String"))
	user.DBName = "users"
	post := testModel(
		"Post",
		testField("id", "String"),
		testField("authorId", "String"),
	)
	post.DBName = "posts"
	post.Relations = []*ir.Relation{testRelation("Post", "User", []string{"authorId"}, []string{"id"})}

	oldSchema := testSchema(user, post)
	cs := Diff(oldSchema, &ir.Schema{})
	gen := DDLGenerator{Dialect: "postgresql", Schema: &ir.Schema{}}

	sql := gen.GenerateUp(cs)

	postsIdx := strings.Index(sql, `DROP TABLE "posts";`)
	usersIdx := strings.Index(sql, `DROP TABLE "users";`)
	if postsIdx == -1 || usersIdx == -1 {
		t.Fatalf("expected drop statements for posts and users:\n%s", sql)
	}
	if postsIdx > usersIdx {
		t.Fatalf("expected dependent table to drop before referenced table:\n%s", sql)
	}
}

func TestDDLGenerateUp_MySQL(t *testing.T) {
	cs := buildCreateTableChangeset()
	gen := DDLGenerator{Dialect: "mysql", Schema: cs.New}

	sql := gen.GenerateUp(cs)

	if !strings.Contains(sql, "CREATE TABLE") {
		t.Error("expected CREATE TABLE")
	}
	if !strings.Contains(sql, "`User`") {
		t.Errorf("expected backtick quoting, got:\n%s", sql)
	}
	if !strings.Contains(sql, "`id`") {
		t.Error("expected backtick column quoting")
	}
	if !strings.Contains(sql, "INT") {
		t.Error("expected INT type for id")
	}
	if !strings.Contains(sql, "VARCHAR(255)") {
		t.Error("expected VARCHAR(255) for email")
	}
}

func TestDDLGenerateUp_SQLite(t *testing.T) {
	cs := buildCreateTableChangeset()
	gen := DDLGenerator{Dialect: "sqlite", Schema: cs.New}

	sql := gen.GenerateUp(cs)

	if !strings.Contains(sql, "CREATE TABLE") {
		t.Error("expected CREATE TABLE")
	}
	if !strings.Contains(sql, `"User"`) {
		t.Error("expected double-quote quoting for sqlite")
	}
	if !strings.Contains(sql, "INTEGER") {
		t.Error("expected INTEGER type for id")
	}
	if !strings.Contains(sql, "TEXT") {
		t.Error("expected TEXT type for email")
	}
}

func TestDDLSmallIntTypeMapping(t *testing.T) {
	cases := []struct {
		dialect string
		want    string
	}{
		{"postgresql", "SMALLINT"},
		{"mysql", "SMALLINT"},
		{"sqlite", "INTEGER"},
	}
	for _, tc := range cases {
		t.Run(tc.dialect, func(t *testing.T) {
			got := DDLGenerator{Dialect: tc.dialect}.sqlType("SmallInt")
			if got != tc.want {
				t.Fatalf("sqlType(SmallInt) = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestDDLPostgresListDefaultEmptyArray(t *testing.T) {
	field := testField("sshkeys", "BigInt")
	field.IsList = true
	field.Default = &ir.DefaultValue{IsArray: true}
	model := testModel("KeySet", testField("id", "Int"), field)
	cs := &Changeset{
		Changes: []Change{{Type: CreateTable, Model: "KeySet", Rollback: SafeRollback}},
		New:     testSchema(model),
	}

	sql := DDLGenerator{Dialect: "postgresql", Schema: cs.New}.GenerateUp(cs)
	if !strings.Contains(sql, `"sshkeys" BIGINT[] NOT NULL DEFAULT '{}'`) {
		t.Fatalf("expected BigInt[] empty array default, got:\n%s", sql)
	}
}

func TestDDLAlterTypePostgresListType(t *testing.T) {
	sql := DDLGenerator{Dialect: "postgresql"}.alterTypeSQL(Change{
		Type:     AlterType,
		Model:    "instance",
		Field:    "sshkeys",
		OldValue: "BigInt",
		NewValue: "BigInt[]",
	})
	if sql != `ALTER TABLE "instance" ALTER COLUMN "sshkeys" TYPE BIGINT[] USING ARRAY["sshkeys"::BIGINT];` {
		t.Fatalf("alter type SQL = %q", sql)
	}
}

func TestDDLGenerateDown(t *testing.T) {
	cs := buildCreateTableChangeset()
	gen := DDLGenerator{Dialect: "postgresql", Schema: cs.New}

	sql := gen.GenerateDown(cs)

	// Reverse of CreateTable → DROP TABLE
	if !strings.Contains(sql, "DROP TABLE") {
		t.Errorf("expected DROP TABLE in down SQL, got:\n%s", sql)
	}
	// Reverse of AddColumn → DROP COLUMN
	if !strings.Contains(sql, "DROP COLUMN") {
		t.Errorf("expected DROP COLUMN in down SQL, got:\n%s", sql)
	}
}

func TestDDLDropIndexUsesIfExists(t *testing.T) {
	change := Change{
		Type:     DropIndex,
		Model:    "post_tags",
		OldValue: "idx_post_tags_post_id_tag_id",
		Details:  map[string]string{"fields": "post_id,tag_id"},
	}

	pg := DDLGenerator{Dialect: "postgresql"}.dropIndexSQL(change)
	if pg != `DROP INDEX IF EXISTS "idx_post_tags_post_id_tag_id";` {
		t.Fatalf("postgresql drop index SQL = %q", pg)
	}

	sqlite := DDLGenerator{Dialect: "sqlite"}.dropIndexSQL(change)
	if sqlite != `DROP INDEX IF EXISTS "idx_post_tags_post_id_tag_id";` {
		t.Fatalf("sqlite drop index SQL = %q", sqlite)
	}

	mysql := DDLGenerator{Dialect: "mysql"}.dropIndexSQL(change)
	if mysql != "DROP INDEX `idx_post_tags_post_id_tag_id` ON `post_tags`;" {
		t.Fatalf("mysql drop index SQL = %q", mysql)
	}
}

func TestDiffIgnoresPostgresDefaultEnumIndexOpClass(t *testing.T) {
	old := &ir.Schema{Models: []*ir.Model{{
		Name:   "jobs",
		Fields: []*ir.Field{{Name: "status", Type: ir.FieldKindEnum, EnumType: "JobStatus"}},
		Indexes: []*ir.Index{{
			Name:    "idx_jobs_status",
			Fields:  []string{"status"},
			Columns: []ir.IndexColumn{{Field: "status", OpClass: "enum_ops"}},
		}},
	}}}
	newSchema := &ir.Schema{Models: []*ir.Model{{
		Name:    "jobs",
		Fields:  []*ir.Field{{Name: "status", Type: ir.FieldKindEnum, EnumType: "JobStatus"}},
		Indexes: []*ir.Index{{Name: "idx_jobs_status", Fields: []string{"status"}}},
	}}}
	if changes := Diff(old, newSchema).Changes; len(changes) != 0 {
		t.Fatalf("changes = %#v, want none", changes)
	}
}

func TestDDLCreateIndexWithPredicateAndColumnOptions(t *testing.T) {
	dataset := testModel(
		"Dataset",
		testField("id", "Int"),
		testField("status", "Int"),
		testFieldOptional("publishedAt", "DateTime"),
	)
	dataset.DBName = "datasets"
	dataset.Fields[2].DBName = "published_at"
	dataset.Indexes = []*ir.Index{{
		Name:   "IDX_DATASETS_ACTIVE",
		Fields: []string{"status", "publishedAt"},
		Where:  "status = 1 AND published_at IS NOT NULL",
		Columns: []ir.IndexColumn{
			{
				Field:     "status",
				Sort:      "DESC",
				Nulls:     "LAST",
				OpClass:   "int8_ops",
				Collation: "pg_catalog.default",
			},
			{
				Field:     "publishedAt",
				Sort:      "ASC",
				Nulls:     "LAST",
				OpClass:   "timestamptz_ops",
				Collation: "pg_catalog.default",
			},
		},
	}}
	cs := Diff(nil, testSchema(dataset))
	sql := DDLGenerator{Dialect: "postgresql", Schema: cs.New}.GenerateUp(cs)

	want := `CREATE INDEX "IDX_DATASETS_ACTIVE" ON "datasets" ("status" COLLATE "pg_catalog"."default" int8_ops DESC NULLS LAST, "published_at" COLLATE "pg_catalog"."default" timestamptz_ops ASC NULLS LAST) WHERE status = 1 AND published_at IS NOT NULL;`
	if !strings.Contains(sql, want) {
		t.Fatalf("missing index SQL:\nwant: %s\n got:\n%s", want, sql)
	}
}

func TestDDLAddIndexWithPredicateAndColumnOptions(t *testing.T) {
	change := Change{
		Type:     AddIndex,
		Model:    "interaction_click_events",
		NewValue: "idx_ihce_retry",
		Details: map[string]string{
			"fields":    "clickhouse_recorded_at",
			"sorts":     "ASC",
			"nulls":     "LAST",
			"opclasses": "timestamptz_ops",
			"where":     "clickhouse_recorded_at IS NULL",
		},
	}

	sql := DDLGenerator{Dialect: "postgresql"}.addIndexSQL(change)
	want := `CREATE INDEX "idx_ihce_retry" ON "interaction_click_events" ("clickhouse_recorded_at" timestamptz_ops ASC NULLS LAST) WHERE clickhouse_recorded_at IS NULL;`
	if sql != want {
		t.Fatalf("add index SQL = %q\nwant %q", sql, want)
	}
}

func TestDDLDropUniqueUsesIfExists(t *testing.T) {
	change := Change{
		Type:     DropUnique,
		Model:    "users",
		OldValue: "uq_users_email",
		Details:  map[string]string{"fields": "email"},
	}

	pg := DDLGenerator{Dialect: "postgresql"}.dropUniqueSQL(change)
	if pg != `ALTER TABLE "users" DROP CONSTRAINT IF EXISTS "uq_users_email";` {
		t.Fatalf("postgresql drop unique SQL = %q", pg)
	}
}

func TestDDLAddUniqueUsesConstraintForPostgreSQL(t *testing.T) {
	change := Change{
		Type:     AddUnique,
		Model:    "dataset_runs",
		NewValue: "dataset_runs_dataset_id_batch_key",
		Details:  map[string]string{"fields": "dataset_id,batch"},
	}

	pg := DDLGenerator{Dialect: "postgresql"}.addUniqueSQL(change)
	want := `ALTER TABLE "dataset_runs" ADD CONSTRAINT "dataset_runs_dataset_id_batch_key" UNIQUE ("dataset_id", "batch");`
	if pg != want {
		t.Fatalf("postgresql add unique SQL = %q, want %q", pg, want)
	}
}

func TestDDLChangePKDropUsesIfExists(t *testing.T) {
	change := Change{
		Type:     ChangePK,
		Model:    "post_tags",
		OldValue: "post_id,tag_id",
		NewValue: "post_id",
	}

	pg := DDLGenerator{Dialect: "postgresql"}.changePKSQL(change)
	if !strings.Contains(pg, `ALTER TABLE "post_tags" DROP CONSTRAINT IF EXISTS "post_tags_pkey";`) {
		t.Fatalf("postgresql change PK SQL missing IF EXISTS:\n%s", pg)
	}
}

func TestDDLDropFKUsesIfExists(t *testing.T) {
	change := Change{
		Type:  DropFK,
		Model: "post_tags",
		Details: map[string]string{
			"fields": "post_id",
		},
	}

	pg := DDLGenerator{Dialect: "postgresql"}.dropFKSQL(change)
	if pg != `ALTER TABLE "post_tags" DROP CONSTRAINT IF EXISTS "fk_post_tags_post_id";` {
		t.Fatalf("postgresql drop FK SQL = %q", pg)
	}
}

func TestDDLDropFKUsesKnownConstraintName(t *testing.T) {
	change := Change{
		Type:  DropFK,
		Model: "post_tags",
		Details: map[string]string{
			"name":   "post_tags_post_id_fkey",
			"fields": "post_id",
		},
	}

	pg := DDLGenerator{Dialect: "postgresql"}.dropFKSQL(change)
	if pg != `ALTER TABLE "post_tags" DROP CONSTRAINT IF EXISTS "post_tags_post_id_fkey";` {
		t.Fatalf("postgresql drop FK SQL = %q", pg)
	}
}

func TestDDLDestructiveWarnings(t *testing.T) {
	cs := &Changeset{
		Changes: []Change{
			{Type: DropTable, Model: "OldTable", Rollback: DestructiveRollback},
			{Type: DropColumn, Model: "User", Field: "legacy", OldValue: "String", Rollback: DestructiveRollback},
		},
		Old: testSchema(
			testModel("OldTable", testField("id", "Int")),
			testModel("User", testField("id", "Int"), testField("legacy", "String")),
		),
	}
	gen := DDLGenerator{Dialect: "postgresql"}

	down := gen.GenerateDown(cs)

	if !strings.Contains(down, "WARNING") {
		t.Errorf("expected WARNING comment for destructive ops in down SQL, got:\n%s", down)
	}
	// Should have warnings for both drop table and drop column.
	if strings.Count(down, "WARNING") < 2 {
		t.Errorf("expected at least 2 WARNING comments, got:\n%s", down)
	}
}

func TestDDLAlterNullSQLByDialect(t *testing.T) {
	tests := []struct {
		name    string
		dialect string
		change  Change
		want    string
	}{
		{
			name:    "postgres set not null",
			dialect: "postgresql",
			change:  Change{Type: AlterNull, Model: "users", Field: "email", NewValue: "required"},
			want:    `ALTER TABLE "users" ALTER COLUMN "email" SET NOT NULL;`,
		},
		{
			name:    "postgres drop not null",
			dialect: "postgresql",
			change:  Change{Type: AlterNull, Model: "users", Field: "email", NewValue: "optional"},
			want:    `ALTER TABLE "users" ALTER COLUMN "email" DROP NOT NULL;`,
		},
		{
			name:    "mysql rejects null change without complete definition",
			dialect: "mysql",
			change:  Change{Type: AlterNull, Model: "users", Field: "age", NewValue: "Int"},
			want:    "-- MySQL: nullability change requires the full column definition for users.age",
		},
		{
			name:    "mysql rejects null change without full column definition",
			dialect: "mysql",
			change:  Change{Type: AlterNull, Model: "users", Field: "bio", NewValue: "optional"},
			want:    "-- MySQL: nullability change requires the full column definition for users.bio",
		},
		{
			name:    "sqlite unsupported",
			dialect: "sqlite",
			change:  Change{Type: AlterNull, Model: "users", Field: "email", NewValue: "optional"},
			want:    "-- SQLite: nullability change not supported inline for users.email",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := DDLGenerator{Dialect: tt.dialect}.alterNullSQL(tt.change)
			if got != tt.want {
				t.Fatalf("alterNullSQL() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestMySQLAlterUsesCompleteTargetColumnDefinition(t *testing.T) {
	field := &ir.Field{Name: "id", DBName: "order", Type: ir.FieldKindScalar, ScalarType: "BigInt", Default: &ir.DefaultValue{IsFunction: true, FuncName: "autoincrement"}}
	change := Change{Type: AlterNull, Model: "select", Field: "order", NewValue: "required", NewField: field}
	got := DDLGenerator{Dialect: "mysql"}.alterNullSQL(change)
	want := "ALTER TABLE `select` MODIFY COLUMN `order` BIGINT AUTO_INCREMENT NOT NULL;"
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestNativeTypeAndEnumChangesParticipateInDiff(t *testing.T) {
	oldField := &ir.Field{Name: "name", Type: ir.FieldKindScalar, ScalarType: "String", NativeType: &ir.NativeType{Name: "VarChar", Args: []string{"100"}}}
	newField := &ir.Field{Name: "name", Type: ir.FieldKindScalar, ScalarType: "String", NativeType: &ir.NativeType{Name: "VarChar", Args: []string{"200"}}}
	old := &ir.Schema{Models: []*ir.Model{{Name: "User", Fields: []*ir.Field{oldField}}}, Enums: []*ir.Enum{{Name: "Role", Values: []*ir.EnumValue{{Name: "USER"}}}}}
	new := &ir.Schema{Models: []*ir.Model{{Name: "User", Fields: []*ir.Field{newField}}}, Enums: []*ir.Enum{{Name: "Role", Values: []*ir.EnumValue{{Name: "USER"}, {Name: "ADMIN"}}}}}
	cs := Diff(old, new)
	if !hasChange(cs, AlterType, "User", "name") {
		t.Fatal("native type change not detected")
	}
	if !hasChange(cs, AlterEnum, "Role", "") {
		t.Fatal("enum change not detected")
	}
}

func TestDDLArrayDefaultExprByDialect(t *testing.T) {
	def := &ir.DefaultValue{IsArray: true, ArrayValue: []string{"1", "two"}}

	tests := []struct {
		dialect string
		want    string
	}{
		{dialect: "postgresql", want: "ARRAY[1, 'two']"},
		{dialect: "mysql", want: "(JSON_ARRAY(1, 'two'))"},
		{dialect: "sqlite", want: "'[1,two]'"},
	}

	for _, tt := range tests {
		t.Run(tt.dialect, func(t *testing.T) {
			got := DDLGenerator{Dialect: tt.dialect}.arrayDefaultExpr(def)
			if got != tt.want {
				t.Fatalf("arrayDefaultExpr() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestDDLDefaultFunctionParsingAndFallback(t *testing.T) {
	// dbgenerated takes one SQL expression, which may contain commas.
	name, args, ok := parseDefaultFunction("dbgenerated(coalesce(nextval('users_id_seq'), 42))")
	if !ok || name != "dbgenerated" || len(args) != 1 || args[0] != "coalesce(nextval('users_id_seq'), 42)" {
		t.Fatalf("parseDefaultFunction() = %q, %#v, %v", name, args, ok)
	}
	name, args, ok = parseDefaultFunction("custom(f(1, 2), 'a,b', 3)")
	if !ok || name != "custom" || len(args) != 3 || args[0] != "f(1, 2)" || args[1] != "'a,b'" || args[2] != "3" {
		t.Fatalf("parseDefaultFunction(custom) = %q, %#v, %v", name, args, ok)
	}

	if _, _, ok := parseDefaultFunction("not-a-func()"); ok {
		t.Fatal("parseDefaultFunction() accepted invalid function name")
	}

	gen := DDLGenerator{Dialect: "unknown"}
	if got := gen.defaultExpr("custom()"); got != "custom()" {
		t.Fatalf("defaultExpr(custom()) = %q, want custom()", got)
	}
	if got := gen.defaultExpr("hello"); got != "'hello'" {
		t.Fatalf("defaultExpr(hello) = %q, want quoted string", got)
	}
	if got := gen.defaultExpr("-12.5"); got != "-12.5" {
		t.Fatalf("defaultExpr(-12.5) = %q, want numeric literal", got)
	}
}

func TestDDLQuotesMappedIdentifiersAndStringDefaults(t *testing.T) {
	if got := (DDLGenerator{Dialect: "postgresql"}).quoteID(`odd"name`); got != `"odd""name"` {
		t.Fatalf("PostgreSQL quoteID() = %q", got)
	}
	if got := (DDLGenerator{Dialect: "mysql"}).quoteID("odd`name"); got != "`odd``name`" {
		t.Fatalf("MySQL quoteID() = %q", got)
	}

	g := DDLGenerator{Dialect: "postgresql"}
	for _, tt := range []struct {
		value string
		want  string
	}{
		{value: "O'Reilly", want: "'O''Reilly'"},
		{value: "123", want: "'123'"},
	} {
		field := &ir.Field{Default: &ir.DefaultValue{Value: tt.value, IsString: true}}
		if got := g.defaultExprForField(field); got != tt.want {
			t.Errorf("defaultExprForField(%q) = %q, want %q", tt.value, got, tt.want)
		}
	}
}

func TestDDLUnsupportedChangeComments(t *testing.T) {
	change := Change{Type: ChangeType("RenameTable"), Model: "users"}
	gen := DDLGenerator{Dialect: "postgresql"}

	if got := gen.changeToUp(change, &Changeset{}); got != "-- unsupported change type: RenameTable" {
		t.Fatalf("changeToUp() = %q", got)
	}
	if got := gen.changeToDown(change, &Changeset{}); got != "-- unsupported reverse for change type: RenameTable" {
		t.Fatalf("changeToDown() = %q", got)
	}
}

// ---------------------------------------------------------------------------
// Planner helper edge cases
// ---------------------------------------------------------------------------

func TestNormalizeReferentialAction(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"", ""},
		{"  ", ""},
		{"Cascade", "CASCADE"},
		{"cascade", "CASCADE"},
		{"RESTRICT", "RESTRICT"},
		{"NoAction", "NO ACTION"},
		{"no_action", "NO ACTION"},
		{"no action", "NO ACTION"},
		{"SetNull", "SET NULL"},
		{"set_null", "SET NULL"},
		{"SetDefault", "SET DEFAULT"},
		{"set default", "SET DEFAULT"},
		{"custom action", "CUSTOM ACTION"},
	}
	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			if got := normalizeReferentialAction(tt.input); got != tt.want {
				t.Fatalf("normalizeReferentialAction(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

func TestDiffForeignKeyNoActionMatchesImplicitDefault(t *testing.T) {
	user := testModel("User", testField("id", "String"))
	user.DBName = "users"

	// Introspected schemas spell out NO ACTION; the schema language leaves it implicit.
	oldPost := testModel("Post", testField("id", "String"), testField("authorId", "String"))
	oldPost.DBName = "posts"
	oldRel := testRelation("Post", "User", []string{"authorId"}, []string{"id"})
	oldRel.OnDelete = "NO ACTION"
	oldPost.Relations = []*ir.Relation{oldRel}

	newPost := testModel("Post", testField("id", "String"), testField("authorId", "String"))
	newPost.DBName = "posts"
	newPost.Relations = []*ir.Relation{testRelation("Post", "User", []string{"authorId"}, []string{"id"})}

	cs := Diff(testSchema(oldPost, user), testSchema(newPost, user))
	if len(cs.Changes) != 0 {
		t.Fatalf("implicit NO ACTION should match introspected NO ACTION, got: %+v", cs.Changes)
	}
}

func TestCoalesceHelpers(t *testing.T) {
	if got := coalesce(); got != "" {
		t.Fatalf("coalesce() = %q, want empty", got)
	}
	if got := coalesce("", "", "x", "y"); got != "x" {
		t.Fatalf("coalesce() = %q, want x", got)
	}

	if got := coalesceField(); got != nil {
		t.Fatalf("coalesceField() = %v, want nil", got)
	}
	first := testField("a", "Int")
	if got := coalesceField(nil, first, testField("b", "Int")); got != first {
		t.Fatalf("coalesceField() = %v, want first non-nil field", got)
	}
}

func TestIsCastBoundary(t *testing.T) {
	if !isCastBoundary("abc", 3) {
		t.Fatal("isCastBoundary at end of string should be true")
	}
	if isCastBoundary("abc", 0) {
		t.Fatal("isCastBoundary on a letter should be false")
	}
	if isCastBoundary("_x", 0) {
		t.Fatal("isCastBoundary on underscore should be false")
	}
	if !isCastBoundary("(x", 0) {
		t.Fatal("isCastBoundary on '(' should be true")
	}
}

func TestPostgresCastTypeEndCharacterVarying(t *testing.T) {
	tests := []struct {
		input string
		want  int
	}{
		{"character varying", len("character varying")},
		{"character varying(10)", len("character varying(10)")},
		{"character varyingx", len("character")}, // no boundary: falls back to identifier scan
		{"varchar(10)", len("varchar(10)")},
		{"numeric(10,2)[]", len("numeric(10,2)[]")},
		{"pg_catalog.text", len("pg_catalog.text")},
	}
	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			if got := postgresCastTypeEnd(tt.input, 0); got != tt.want {
				t.Fatalf("postgresCastTypeEnd(%q) = %d, want %d", tt.input, got, tt.want)
			}
		})
	}
}

func TestNormalizeIndexPredicateStripsCharacterVaryingCastWithLength(t *testing.T) {
	got := normalizeIndexPredicate(`name = 'x'::character varying(10)`)
	want := `name = 'x'`
	if got != want {
		t.Fatalf("normalizeIndexPredicate() = %q, want %q", got, want)
	}
}

func TestMatchingParenIndex(t *testing.T) {
	tests := []struct {
		input string
		start int
		want  int
	}{
		{"(a(b)c)", 0, 6},
		{"(a", 0, -1},
		{"(')')", 0, 4},  // paren inside string literal is ignored
		{`(")")x`, 0, 4}, // paren inside quoted identifier is ignored
		{"(a)(b)", 0, 2}, // stops at first balanced close
	}
	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			if got := matchingParenIndex(tt.input, tt.start); got != tt.want {
				t.Fatalf("matchingParenIndex(%q, %d) = %d, want %d", tt.input, tt.start, got, tt.want)
			}
		})
	}
}

func TestTopoSortTables(t *testing.T) {
	t.Run("empty", func(t *testing.T) {
		if got := topoSortTables(testSchema(), nil); got != nil {
			t.Fatalf("topoSortTables(empty) = %v, want nil", got)
		}
	})

	t.Run("nil schema sorts alphabetically", func(t *testing.T) {
		got := topoSortTables(nil, []string{"b", "a"})
		if len(got) != 2 || got[0] != "a" || got[1] != "b" {
			t.Fatalf("topoSortTables(nil schema) = %v", got)
		}
	})

	t.Run("cycle keeps all tables", func(t *testing.T) {
		a := testModel("A", testField("id", "Int"), testField("bId", "Int"))
		a.Relations = []*ir.Relation{testRelation("A", "B", []string{"bId"}, []string{"id"})}
		b := testModel("B", testField("id", "Int"), testField("aId", "Int"))
		b.Relations = []*ir.Relation{testRelation("B", "A", []string{"aId"}, []string{"id"})}

		got := topoSortTables(testSchema(a, b), []string{"A", "B"})
		if len(got) != 2 {
			t.Fatalf("topoSortTables(cycle) = %v, want both tables", got)
		}
	})

	t.Run("self reference ignored", func(t *testing.T) {
		m := testModel("Node", testField("id", "Int"), testField("parentId", "Int"))
		m.Relations = []*ir.Relation{testRelation("Node", "Node", []string{"parentId"}, []string{"id"})}

		got := topoSortTables(testSchema(m), []string{"Node"})
		if len(got) != 1 || got[0] != "Node" {
			t.Fatalf("topoSortTables(self reference) = %v", got)
		}
	})
}

func TestFormatDefault(t *testing.T) {
	tests := []struct {
		name  string
		input *ir.DefaultValue
		want  string
	}{
		{"nil", nil, ""},
		{"array", &ir.DefaultValue{IsArray: true, ArrayValue: []string{"a", "b"}}, "[a,b]"},
		{"function with args", &ir.DefaultValue{IsFunction: true, FuncName: "nextval", FuncArgs: []string{"seq", "1"}}, "nextval(seq,1)"},
		{"function no args", &ir.DefaultValue{IsFunction: true, FuncName: "now"}, "now()"},
		{"plain value", &ir.DefaultValue{Value: "42"}, "42"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := formatDefault(tt.input); got != tt.want {
				t.Fatalf("formatDefault() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestSplitIndexExpressions(t *testing.T) {
	if got := splitIndexExpressions(""); got != nil {
		t.Fatalf("splitIndexExpressions(empty) = %v, want nil", got)
	}
	if got := splitIndexExpressions(`["lower(email)", "upper(name)"]`); len(got) != 2 || got[0] != "lower(email)" || got[1] != "upper(name)" {
		t.Fatalf("splitIndexExpressions(json) = %v", got)
	}
	if got := splitIndexExpressions("a,b"); len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Fatalf("splitIndexExpressions(csv) = %v", got)
	}
	// Malformed JSON falls back to comma splitting.
	if got := splitIndexExpressions(`["unclosed`); len(got) != 1 || got[0] != `["unclosed` {
		t.Fatalf("splitIndexExpressions(malformed json) = %v", got)
	}
}

func TestEffectiveIndexNameNil(t *testing.T) {
	if got := effectiveIndexName("postgresql", testModel("User"), nil); got != "" {
		t.Fatalf("effectiveIndexName(nil) = %q, want empty", got)
	}
}

func TestDDLChangeToUpByChangeType(t *testing.T) {
	user := testModel("users", testField("id", "Int"), testField("email", "String"))
	cs := &Changeset{New: testSchema(user)}
	gen := DDLGenerator{Dialect: "postgresql", Schema: cs.New}

	tests := []struct {
		name   string
		change Change
		want   string
	}{
		{"drop table", Change{Type: DropTable, Model: "users"}, `DROP TABLE "users";`},
		{"add column with field", Change{Type: AddColumn, Model: "users", Field: "email", NewValue: "String"}, `ALTER TABLE "users" ADD COLUMN "email" TEXT NOT NULL;`},
		{"add column without field", Change{Type: AddColumn, Model: "users", Field: "ghost", NewValue: "Int"}, `ALTER TABLE "users" ADD COLUMN "ghost" INTEGER;`},
		{"drop column", Change{Type: DropColumn, Model: "users", Field: "email"}, `ALTER TABLE "users" DROP COLUMN "email";`},
		{"change pk", Change{Type: ChangePK, Model: "users", OldValue: "id", NewValue: "email"}, `ALTER TABLE "users" ADD PRIMARY KEY ("email");`},
		{"add fk", Change{Type: AddFK, Model: "users", Details: map[string]string{"fields": "email", "references": "id", "toModel": "others"}}, `ALTER TABLE "users" ADD CONSTRAINT "fk_users_email" FOREIGN KEY ("email") REFERENCES "others" ("id");`},
		{"create enum", Change{Type: CreateEnum, Model: "Role"}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := gen.changeToUp(tt.change, cs)
			if tt.want == "" {
				if got != "" {
					t.Fatalf("changeToUp() = %q, want empty", got)
				}
				return
			}
			if !strings.Contains(got, tt.want) {
				t.Fatalf("changeToUp() = %q, want substring %q", got, tt.want)
			}
		})
	}
}

func TestDDLDefaultExprBooleanLiterals(t *testing.T) {
	gen := DDLGenerator{Dialect: "postgresql"}
	for _, val := range []string{"true", "false"} {
		if got := gen.defaultExpr(val); got != val {
			t.Fatalf("defaultExpr(%q) = %q, want passthrough", val, got)
		}
	}
}

func TestPartialUniqueTransition(t *testing.T) {
	model := func() *ir.Model {
		return &ir.Model{Name: "Sample", Schema: "aux", Fields: []*ir.Field{{Name: "number", DBName: "slot", ScalarType: "Int"}}}
	}
	before, after := model(), model()
	before.Indexes = []*ir.Index{{Name: "one", Fields: []string{"number"}, IsUnique: true, Where: "slot>0"}}
	after.UniqueConstraints = []*ir.UniqueConstraint{{Name: "one", Fields: []string{"number"}}}
	cs := Diff(&ir.Schema{Models: []*ir.Model{before}}, &ir.Schema{Models: []*ir.Model{after}})
	gen := DDLGenerator{Dialect: "postgresql", Schema: cs.New}
	up, down := gen.GenerateUp(cs), gen.GenerateDown(cs)
	if len(cs.Changes) != 2 || !strings.Contains(up, `DROP INDEX IF EXISTS "aux"."one"`) || !strings.Contains(up, `ADD CONSTRAINT "one" UNIQUE ("slot")`) || !strings.Contains(down, `CREATE UNIQUE INDEX "one" ON "aux"."Sample" ("slot") WHERE slot>0`) {
		t.Fatalf("%s\n%s", up, down)
	}
}

func TestUnmanagedIndexSnapshot(t *testing.T) {
	before := &ir.Schema{Models: []*ir.Model{{Name: "Item", Indexes: []*ir.Index{{Name: "owned", Fields: []string{"uid"}}}}}}
	after, err := credentialFreeSchemaSnapshot(&ir.Schema{Models: []*ir.Model{{Name: "Item", UnmanagedIndexes: []string{"owned"}}}})
	if err != nil {
		t.Fatal(err)
	}
	g := DDLGenerator{Schema: after, Dialect: "postgresql"}
	for i, cs := range []*Changeset{Diff(before, after), Diff(after, before)} {
		up, down := g.GenerateUp(cs), g.GenerateDown(cs)
		if i == 1 {
			up, down = down, up
		}
		requireOrder(t, up, `CREATE TABLE IF NOT EXISTS "__gco_unmanaged_indexes"`, `INSERT INTO "__gco_unmanaged_indexes"`, "VALUES (current_schema(),'Item','owned') ON CONFLICT DO NOTHING")
		requireOrder(t, down, `DELETE FROM "__gco_unmanaged_indexes"`, "WHERE ns=current_schema() AND tbl='Item' AND idx='owned'")
		if !cs.OwnershipChanged || cs.Err != nil || len(cs.Changes) != 0 {
			t.Fatalf("%+v", cs)
		}
	}
	if cs := Diff(after, nil); cs.Err == nil || g.GenerateUp(cs) != "" {
		t.Fatalf("unsafe drop %+v", cs)
	}
	if down := g.GenerateDown(Diff(nil, after)); strings.Contains(down, "DROP TABLE") || strings.Contains(down, "DELETE FROM") {
		t.Fatal(down)
	}
}

func TestCheckConstraintRoundTrip(t *testing.T) {
	schema := func(expr string) *ir.Schema {
		return &ir.Schema{Models: []*ir.Model{{Name: "RunState", Schema: "aux", Fields: []*ir.Field{testField("tick", "Int")}, Checks: []*ir.Check{{Name: "tick_range", Expression: expr}}}}}
	}
	old, next := schema("tick >= 0"), schema("tick > 0")
	g := DDLGenerator{Dialect: "postgresql", Schema: next}
	if init := g.GenerateUp(Diff(nil, next)); strings.Count(init, `CONSTRAINT "tick_range" CHECK (tick > 0)`) != 1 {
		t.Fatal(init)
	}
	cs := Diff(old, next)
	if len(cs.Changes) != 2 || cs.Changes[0].Rollback == SafeRollback || cs.Changes[1].Rollback == SafeRollback {
		t.Fatalf("%+v", cs)
	}
	for sql, expr := range map[string]string{g.GenerateUp(cs): "tick > 0", g.GenerateDown(cs): "tick >= 0"} {
		if !strings.HasPrefix(sql, `ALTER TABLE "aux"."RunState" DROP CONSTRAINT "tick_range";`) || !strings.Contains(sql, `ADD CONSTRAINT "tick_range" CHECK (`+expr+")") {
			t.Fatal(sql)
		}
	}
}

func TestIdentityModeMigration(t *testing.T) {
	schema := func(mode string) *ir.Schema {
		f := testField("n", "BigInt")
		f.Identity = mode
		if mode == "" {
			f.Default = &ir.DefaultValue{IsFunction: true, FuncName: "autoincrement"}
		}
		return &ir.Schema{Models: []*ir.Model{{Schema: "aux", Name: "Entry", Fields: []*ir.Field{f}}}}
	}
	a, b, legacy := schema("Always"), schema("ByDefault"), schema("")
	nullable := schema("")
	n := nullable.Models[0].Fields[0]
	n.Default, n.IsOptional = nil, true
	g := DDLGenerator{Dialect: "postgresql", Schema: a}
	if sql := g.GenerateUp(Diff(nil, a)); !strings.Contains(sql, "GENERATED ALWAYS AS IDENTITY") {
		t.Fatal(sql)
	}
	if sql := g.GenerateUp(Diff(nil, legacy)); !strings.Contains(sql, "GENERATED BY DEFAULT AS IDENTITY") {
		t.Fatal(sql)
	}
	for _, old := range []*ir.Schema{a, b, legacy} {
		change := Diff(old, nullable)
		requireOrder(t, g.GenerateUp(change), "DROP IDENTITY IF EXISTS", "DROP NOT NULL")
		requireOrder(t, g.GenerateDown(change), "SET NOT NULL", "AS IDENTITY")
		if cs := Diff(old, legacy); len(cs.Changes) != 0 {
			t.Fatal(cs.Changes)
		}
	}
	cs := Diff(b, a)
	const prefix = `ALTER TABLE "aux"."Entry" ALTER COLUMN "n" SET GENERATED `
	if g.GenerateUp(cs) != prefix+"ALWAYS;" || g.GenerateDown(cs) != prefix+"BY DEFAULT;" {
		t.Fatal(g.GenerateUp(cs), g.GenerateDown(cs))
	}
}

func TestUnmanagedIndexScopeAndUnsupportedDrop(t *testing.T) {
	before := &ir.Schema{Live: true, Models: []*ir.Model{{Name: "Item", Schema: "origin", UnmanagedIndexes: []string{"external"}}}}
	after := &ir.Schema{Models: []*ir.Model{{Name: "Item", Schema: "target", UnmanagedIndexes: []string{"external"}}}}
	if cs := Diff(before, after); cs.Err != nil || !cs.OwnershipChanged || len(cs.Changes) != 1 || cs.Changes[0].Type != SetTableSchema {
		t.Fatalf("did not move protected indexes with table: %+v", cs)
	}
	before.Models[0].UnmanagedIndexes = nil
	before.Models[0].Indexes = []*ir.Index{{Name: "custom", Unsupported: "INCLUDE columns"}}
	cs := Diff(before, nil)
	g := DDLGenerator{Dialect: "postgresql"}
	if cs.Err == nil || !strings.Contains(cs.Err.Error(), "custom") || g.GenerateUp(cs) != "" {
		t.Fatalf("allowed implicit deletion: %+v", cs)
	}
}

func TestOfflineColumnDropDuringIndexHandoff(t *testing.T) {
	before := testModel("sample", testField("id", "Int"), testField("total", "Int"), testField("extra", "Int"))
	before.Indexes = []*ir.Index{{Fields: []string{"total"}}}
	after := testModel("sample", testField("id", "Int"))
	for _, name := range []string{"idx_sample_total", "by_total"} {
		after.UnmanagedIndexes = []string{name}
		cs := Diff(testSchema(before), testSchema(after))
		if cs.Err == nil || !strings.Contains(cs.Err.Error(), name) {
			t.Fatalf("%s: %+v", name, cs)
		}
	}
	after.Fields = append(after.Fields, testField("total", "Int"))
	after.UnmanagedIndexes = []string{"idx_sample_total"}
	if cs := Diff(testSchema(before), testSchema(after)); cs.Err != nil {
		t.Fatal(cs.Err)
	}
}

func TestUniqueReviewAndOfflineHandoff(t *testing.T) {
	model := func() *ir.Model { return testModel("items", testField("value", "String")) }
	for _, name := range []string{"uq_items_value", "items_value_key", "manual"} {
		before, after := model(), model()
		uc := &ir.UniqueConstraint{Fields: []string{"value"}}
		if name == "manual" {
			uc.Name = name
		}
		after.UniqueConstraints = []*ir.UniqueConstraint{uc}
		cs := Diff(testSchema(before), testSchema(after))
		if len(cs.Changes) != 1 || cs.Changes[0].Type != AddUnique || cs.Changes[0].Rollback != ReviewRequired {
			t.Fatal(cs)
		}
		before.UnmanagedIndexes = []string{name}
		cs = Diff(testSchema(before), testSchema(after))
		if cs.Err != nil || len(cs.Changes) != 0 || !strings.Contains(strings.Join(cs.Warnings, " "), "before adoption") {
			t.Fatal(cs)
		}
	}
	after := model()
	after.Indexes = []*ir.Index{{Name: "lower_value", IsUnique: true, Fields: []string{"value"}, Columns: []ir.IndexColumn{{Field: "value", Expression: "lower(value)"}}}}
	if cs := Diff(testSchema(model()), testSchema(after)); len(cs.Changes) != 1 || cs.Changes[0].Rollback != ReviewRequired {
		t.Fatal(cs)
	}
}

func TestIndexOwnershipKeyAliasesAndUnsupportedDiagnostics(t *testing.T) {
	before := testModel("items", testField("value", "String"))
	before.Fields[0].IsUnique = true
	after := testModel("items", testField("value", "String"))
	after.UnmanagedIndexes = []string{"items_value_key"}
	if cs := Diff(testSchema(before), testSchema(after)); cs.Err == nil || !strings.Contains(cs.Err.Error(), "unique constraint") {
		t.Fatal(cs.Err)
	}
	before.Fields[0].IsUnique = false
	before.Indexes = []*ir.Index{{Name: "manual", Unsupported: "INCLUDE columns", DependentColumns: []string{"value"}}}
	after = testModel("items")
	for _, want := range []string{"unrepresentable index", "cannot replace index"} {
		cs := Diff(testSchema(before), testSchema(after))
		if cs.Err == nil || !strings.Contains(cs.Err.Error(), want) || !strings.Contains(cs.Err.Error(), "INCLUDE columns") {
			t.Fatal(cs.Err)
		}
		after.Indexes = []*ir.Index{{Name: "manual"}}
	}
}

func TestDiffWithoutTargetDatasource(t *testing.T) {
	m := testModel("Item", testField("id", "Int"))
	m.Indexes = []*ir.Index{{Name: strings.Repeat("i", 64), Fields: []string{"id"}}}
	target := &ir.Schema{Models: []*ir.Model{m}}
	for _, dialect := range []string{"sqlite", "mysql"} {
		gen := DDLGenerator{Dialect: dialect, Schema: target}
		for _, old := range []*ir.Schema{nil, {Datasource: &ir.Datasource{Provider: dialect}}} {
			cs := Diff(old, target)
			up := gen.GenerateUp(cs)
			if cs.Err != nil || !strings.Contains(up, m.Indexes[0].Name) {
				t.Fatalf("%s: %s, %v", dialect, up, cs.Err)
			}
			if dialect == "sqlite" {
				applySQLiteMigration(t, openSQLiteMigrationDB(t), up)
			}
		}
	}
}

func TestExplicitForeignKeyRename(t *testing.T) {
	schema := func(name string) *ir.Schema {
		child := testModel("Post", testField("authorId", "Int"))
		fk := testRelation("Post", "User", []string{"authorId"}, []string{"id"})
		fk.ConstraintName = name
		child.Relations = []*ir.Relation{fk}
		return testSchema(child, testModel("User", testField("id", "Int")))
	}
	old, next := schema("old_fk"), schema("new_fk")
	if cs := Diff(old, schema("")); len(cs.Changes) != 0 {
		t.Fatal(cs.Changes)
	}
	cs := Diff(old, next)
	if len(cs.Changes) != 2 || cs.Changes[0].Type != DropFK || cs.Changes[1].Type != AddFK {
		t.Fatal(cs.Changes)
	}
	for _, dialect := range []string{"postgresql", "mysql", "sqlite"} {
		gen := DDLGenerator{Dialect: dialect, Schema: next}
		up, down := gen.GenerateUp(cs), gen.GenerateDown(cs)
		if !strings.Contains(up, "new_fk") || !strings.Contains(down, "old_fk") {
			t.Error(dialect, up, down)
		}
	}
}

func TestEmptyStringDefaultMigration(t *testing.T) {
	before := testSchema(testModel("items", testField("note", "String")))
	after := testSchema(testModel("items", testFieldWithDefault("note", "String", &ir.DefaultValue{IsString: true})))
	for _, dialect := range []string{"mysql", "postgresql"} {
		gen := DDLGenerator{Dialect: dialect, Schema: after}
		cs := Diff(before, after)
		if up, down := gen.GenerateUp(cs), gen.GenerateDown(cs); !strings.Contains(up, "SET DEFAULT ''") || !strings.Contains(down, "DROP DEFAULT") {
			t.Errorf("%s: up %q, down %q", dialect, up, down)
		}
	}
}

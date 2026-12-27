# Querying

Generated query builders construct parameterized SQL without reflection on
normal CRUD paths.

## Reading Rows

### Read Many & Pagination

```go
users, err := c.User.Query().
	Where(
		query.User.Email.Contains("@example.com"),
		query.User.Name.StartsWith("A"),
	).
	OrderBy(query.User.CreatedAt.Desc()).
	Take(20).
	Skip(40).
	Do(ctx)
```

- Multiple `Where` clauses combine with `AND`. List queries (`Do`/`FindMany`,
  `GroupBy`, `Raw`, `RawRows`, `BulkCreate.DoReturning*`) always return a
  non-nil slice (`[]T{}` when empty).
- Clauses are validated before SQL runs—invalid fields, operators, or malformed
  `AND`/`OR`/`NOT` return an error (preventing `NOT(<invalid>)` from becoming a
  match-all delete/update). Empty `OR()` matches nothing; empty `AND()` matches
  everything.
- Always specify deterministic `OrderBy` when paginating (prefer keyset
  pagination for deep offsets; see [Performance](Performance.md#runtime-guidance)).

### Read First & Count

```go
user, err := c.User.Query().
	Where(query.User.Email.Equals("ada@example.com")).
	First(ctx)
if errors.Is(err, sql.ErrNoRows) {
	// not found
}

total, err := c.User.Query().
	Where(query.User.Email.Contains("@example.com")).
	Count(ctx)
```

Single-row queries (`First`/`FindFirst`/`FindUnique`) return wrapped
`sql.ErrNoRows` when no row matches (preserving `errors.Is` even with
`WithErrorHandler`).

### LIKE Helpers

`Contains`, `StartsWith`, and `EndsWith` escape `%`, `_`, and `\` in input
values so user text is matched literally (see [Security](Security.md#like-wildcards-are-escaped)).

## Writing Rows

### Create

```go
user, err := c.User.Create().
	Set(
		query.User.Email.Set("ada@example.com"),
		query.User.Name.Set("Ada"),
	).
	Do(ctx)
```

- PostgreSQL returns the inserted row via `RETURNING`; MySQL and SQLite may
  return a `nil` pointer—re-query if you need database-generated values.
- Omitted columns use database defaults; omitted `@default(cuid())` fields are
  generated client-side.

### Update & Delete

```go
// Single-row mutations (affect at most 1 row)
updated, err := c.User.Update().
	Where(query.User.Email.Equals("ada@example.com")).
	Set(query.User.Name.Set("Ada Lovelace")).
	Do(ctx)

deleted, err := c.User.Delete().
	Where(query.User.Email.Equals("ada@example.com")).
	Do(ctx)

// Multi-row mutations (return affected row count)
n, err := c.User.Update().
	Where(query.User.Email.Contains("@example.com")).
	Set(query.User.Name.Set("Member")).
	DoMany(ctx)

n, err = c.User.Delete().
	Where(query.User.Email.Contains("@example.com")).
	DoMany(ctx)
```

`UpdateOne`, `DeleteOne`, `Update().Do`, and `Delete().Do` affect at most one
row—use a unique predicate when row identity matters:

- **PostgreSQL:** locks one matching key with `LIMIT 1 FOR UPDATE` (falling
  back to `(tableoid, ctid)` when no primary key exists) and returns the row via
  `RETURNING`. Inside a transaction, a deferred primary-key conflict raises a
  cardinality violation (SQLSTATE `21000`); return the error from the `Tx`
  callback.
- **MySQL:** always appends `LIMIT 1`, including for equality on a unique
  column.
- **SQLite:** filters single integer primary keys directly; other predicates
  select one primary key or `rowid` with `LIMIT 1`.

### Upsert

```go
member, err := c.Member.UpsertOne(ctx,
	query.Member.AND(
		query.Member.Tenant.Equals("acme"),
		query.Member.Email.Equals("ada@example.com"),
	),
	[]query.MemberSetClause{query.Member.Tenant.Set("acme"), query.Member.Email.Set("ada@example.com")},
	[]query.MemberSetClause{query.Member.Role.Set(model.RoleADMIN)},
)
```

- `where` must be an equality (or `AND` of equalities) on a global unique key
  (`@id`, `@unique`, or unconditional `@@unique`). An empty `update` slice
  returns the existing row unchanged.
- **MySQL notes:** requires transactional tables, the same non-null key in
  `where` and `create`, and no change to that key in `update` (locks via
  `SELECT ... FOR UPDATE` so conflicts on another unique key never redirect the
  update). Standalone calls run at `READ COMMITTED` and recover once from
  concurrent insert races (`1062`/`1213`); inside an existing transaction,
  `UpsertOne` uses a savepoint and leaves isolation and retries to the caller.

### Bulk Create

```go
published := true
count, err := c.Post.BulkCreate([]query.PostCreateInput{
	{Title: "First", Published: &published, AuthorId: "u1"},
	{Title: "Second", AuthorId: "u1"},
}).
	OnConflictDoNothing(query.PostIdColumn).
	BatchSize(500).
	Do(ctx)

// On dialects supporting RETURNING:
rows, err := c.Post.BulkCreate(posts).
	Returning(query.PostIdColumn, query.PostTitleColumn).
	DoReturningValues(ctx)
```

- Fields with database defaults are pointers in `CreateInput`: `nil` uses the
  column `DEFAULT` (on SQLite, consecutive rows with identical provided columns
  are grouped automatically).
- Batches are automatically clamped to each dialect's bind-parameter limit
  (65,535 on PostgreSQL/MySQL; 32,766 on SQLite).

## Aggregates & Group By

```go
stats, err := c.User.AggregateWhere(ctx,
	[]query.UserWhereClause{query.User.Email.Contains("@example.com")},
	query.UserAggregateOption{Fn: "MIN", Field: query.UserCreatedAtColumn},
	query.UserAggregateOption{Fn: "MAX", Field: query.UserCreatedAtColumn},
)

groups, err := c.Post.GroupByWhere(ctx,
	[]string{query.PostAuthorIdColumn},
	[]query.PostWhereClause{query.Post.Published.Equals(true)},
)
```

`Aggregate` and `GroupBy` omit the `where` slice. `AVG`/`SUM` return `*float64`;
`MIN`/`MAX` retain the driver's column value type (`[]byte` converts to `string`).

## Raw SQL

```go
posts, err := client.Raw[model.Post](
	ctx, c,
	"SELECT id, title, published, author_id FROM posts WHERE author_id = $1",
	"u1",
)
rows, err := c.RawRows(ctx, "SELECT id, email FROM users WHERE email = $1", email)
res, err := c.RawExec(ctx, "UPDATE users SET name = $1 WHERE id = $2", name, id)
```

Always pass untrusted values as bind parameters, never concatenated into SQL
text (see [Security](Security.md#raw-sql-is-trusted-code)). `client.Raw[T]`
uses reflection to map projection structs; prefer generated CRUD on hot paths.

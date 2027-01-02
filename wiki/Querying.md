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

Use `CursorAfter` with the same non-null columns and directions as `OrderBy`.
End with a unique key to break ties. `Cursor(field, value)` still supports
single-column ascending pagination.

```go
order := []query.UserOrderByClause{query.User.CreatedAt.Desc(), query.User.Id.Asc()}
after, err := query.User.CursorAfter(order, last.CreatedAt, last.Id)
if err != nil {
	return err
}
users, err := c.User.Query().Where(after).
	OrderBy(order[0]).OrderBy(order[1]).Take(20).Do(ctx)
```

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

### Locking Reads

Inside a writable transaction, use `ForUpdate()` to wait for row locks,
`ForUpdate(query.NoWait)` to fail immediately on a conflicting lock, or
`ForUpdate(query.SkipLocked)` to skip locked rows (tested on PostgreSQL 17/18
and MySQL 8.4 InnoDB; requires a database version supporting the chosen
syntax):

```go
err := c.Tx(ctx, func(tx *client.Client) error {
	f := query.Job
	jobs, err := tx.Job.Query().Where(f.State.Equals("ready")).
		OrderBy(f.Id.Asc()).Take(32).ForUpdate(query.SkipLocked).Do(ctx)
	if err != nil || len(jobs) == 0 {
		return err
	}
	ids := make([]int, len(jobs))
	for i, job := range jobs {
		ids[i] = job.Id
	}
	n, err := tx.Job.Update().Where(f.Id.In(ids...), f.State.Equals("ready")).
		Set(f.State.Set("claimed")).DoMany(ctx)
	if err != nil {
		return err
	}
	if int(n) != len(ids) {
		return fmt.Errorf("claimed %d of %d jobs", n, len(ids))
	}
	return nil
})
```

- **Restrictions:** SQLite rejects locking reads. The client also rejects
  duplicate policies, `Count`, `Include`, queries outside a transaction, and
  transactions opened with `ReadOnly: true`.
- **Queue semantics:** both `First` and `Do` lock matching rows. An empty
  result with `SkipLocked` may mean other workers hold all matching rows—use it
  only when skipping locked work is acceptable.
- **Operational hygiene:** set a context timeout even with `NoWait` or
  `SkipLocked` (other locks can still block), pair a matching index with a
  deterministic `OrderBy`, keep transactions short, run external work after
  commit, and plan retries/recovery for abandoned jobs.

### LIKE Helpers

`Contains`, `StartsWith`, and `EndsWith` escape `%`, `_`, and `\` in input
values so user text is matched literally (see [Security](Security.md#like-wildcards-are-escaped)).

## Avoiding N+1 queries

With the `relations` feature enabled, eager-load relations on the parent query
instead of querying inside a loop. The client fetches parents, deduplicates
non-null keys, and batch-loads each requested relation (two statements total
for the page below; duplicate requests load once, and conflicting ones return
an error):

```go
users, err := c.User.Query().
	OrderBy(query.User.Id.Asc()).
	Take(50).
	Include(query.User.Posts.Fetch()).
	Do(ctx)
```

### Filter, order, and limit each collection

Use `With<Relation>` to apply filters, ordering, and per-parent `Skip`/`Take`
(here: the 3 latest published posts **per user**), with an optional column
projection:

```go
recent := c.Post.Query().
	Where(query.Post.Published.Equals(true)).
	OrderBy(query.Post.CreatedAt.Desc()).
	OrderBy(query.Post.Id.Desc()).
	Take(3)

users, err := c.User.Query().
	OrderBy(query.User.Id.Asc()).
	Take(50).
	WithPosts(recent, query.PostIdColumn, query.PostTitleColumn).
	Do(ctx)
```

- **Projection:** omitted fields stay at Go zero values, while keys needed for
  grouping and nested loads are always retained. Omit the column list to load
  all scalar fields.
- **Window functions:** child `Skip`/`Take` use
  `ROW_NUMBER() OVER (PARTITION BY ...)`. Include a unique tie-breaker (such as
  `id`) for deterministic ordering, and index the foreign key (for example
  `@@index([authorId, published, createdAt, id])`).

### Nested relations

Pass a child builder with its own `Include` to batch-load multiple levels:

```go
posts, err := c.Post.Query().
	OrderBy(query.Post.Id.Asc()).
	Take(100).
	WithAuthor(c.User.Query().Include(query.User.Profile.Fetch())).
	Do(ctx)
```

The outer client executes all reads. Wrap them in a transaction with the
isolation level you need for a consistent snapshot; locking reads cannot be
combined with eager loading.

### Count without loading rows

Use `Count<Relation>` to run a grouped count aligned to the input slice
(`counts[i]` matches `users[i]`, including `0` and repeated rows):

```go
users, err := c.User.Query().OrderBy(query.User.Id.Asc()).Take(50).Do(ctx)
if err != nil {
	return err
}
counts, err := c.User.CountPosts(ctx, users, query.Post.Published.Equals(true))
```

### Limits & requirements

- **Keys & schema:** relation loaders support comparable scalar and enum keys
  (not lists, `Bytes`, or `Json`). Match types and collations on both sides;
  composite keys with any `NULL` component do not match. Name both sides with
  `@relation("<name>")` when two models have multiple relations, and use
  explicit join models for many-to-many.
- **Batching & dialects:** single integer keys use `IN`, composite keys use
  parameterized `VALUES` batches, and SQLite unpacks text keys and large
  integer batches with `json_each` (falling back to standard parameters if
  unavailable). PostgreSQL joins text keys via `unnest ... WITH ORDINALITY`;
  declare and apply a child index (for example `@@index([authorCode])`) to
  enable indexed `= ANY(...)` filtering. Check `VALUES ROW` support on older
  MySQL versions.

### Observe statement counts

Pass `client.WithSQLObserver` to inspect executed SQL synchronously before each
attempt (without bound arguments; raw SQL literals may still appear):

```go
var calls atomic.Int64
c := client.New(db, client.WithDialect("postgresql"),
	client.WithSQLObserver(func(ctx context.Context, statement string) {
		calls.Add(1)
	}))
```

Includes transaction and savepoint statements; excludes driver-internal calls
and direct `c.DB()` usage.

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
  (`@id`, `@unique`, or unconditional `@@unique`). `create` must supply the same
  non-null key values. `update` cannot change that key. An empty `update`
  slice returns the existing row unchanged.
- `UpsertOneExec` takes the same arguments as `UpsertOne` and returns the
  affected row count (`int64, error`) without reading back the model.
- On PostgreSQL and SQLite, use `f.Value.SetExcluded()` in the update list
  of `UpsertOne` or `UpsertOneExec` to reuse the proposed column value.
- **MySQL notes:** requires transactional tables (locks via
  `SELECT ... FOR UPDATE` so conflicts on another unique key never redirect the
  update). Standalone calls run at `READ COMMITTED` and recover once from
  concurrent insert races (`1062`/`1213`); inside an existing transaction,
  `UpsertOne` uses a savepoint and leaves isolation and retries to the caller.

### Conditional Upsert

Use `UpsertOneIf` when a conflict should update an existing row only if a
guard predicate holds. A missing key still inserts—use a conditional `Update`
instead when a missing key must stay absent:

```go
f := query.Record
row, applied, err := c.Record.UpsertOneIf(ctx, f.Id.Equals(id),
	[]query.RecordSetClause{f.Id.Set(id), f.Version.Set(version), f.Value.Set(value)},
	[]query.RecordSetClause{f.Version.Set(version), f.Value.Set(value)},
	f.Version.Lt(version),
)
```

- **Key & predicate rules:** target a global unique key, supply the same
  non-null key values in `create`, and omit conflict columns from `update`.
  Empty updates, empty logical groups, and malformed predicates are rejected.
  Guards use database comparison semantics—both `FALSE` and SQL `NULL` skip the
  update.
- **Return values:** check `err` first. An insert or accepted update returns
  `row, true, nil`; a skipped update (or a trigger suppressing a `RETURNING`
  row) returns `nil, false, nil`. The `applied` flag does not distinguish
  inserts from updates or imply that an enclosing transaction has committed.
- **PostgreSQL & SQLite:** executes a single `ON CONFLICT ... DO UPDATE ...
  WHERE ... RETURNING` statement (requires a SQLite build supporting
  `RETURNING`). Updates can use `f.Value.SetExcluded()` to copy the proposed
  value, and guards can use `f.Version.LtExcluded()` / `GtExcluded()` to
  compare stored vs incoming values (each referencing its own column).
- **MySQL:** evaluates the guard in the projection of the locking lookup on the
  requested key without entering the insert path when rejected. Use bound
  values—`EXCLUDED` references are rejected. The same transaction, savepoint,
  and retry rules as `UpsertOne` apply.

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

`ScanGroupCounts(ctx, fields, wheres, dest, visit)` scans each group key into
the corresponding pointers in `dest`, then calls `visit(count)` with the
group's `COUNT(*)`. Returning an error from `visit` stops iteration.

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

### Direct Scanning Inside a Transaction

For custom projections or database-specific data-modifying CTEs, write raw SQL
with driver placeholders and run it through the transaction client
(`client.Raw[T]`, `tx.RawExec`, or `tx.RawScan`). Avoid `tx.DB()`, which
returns the underlying pool and can execute outside the transaction:

```go
err := c.Tx(ctx, func(tx *client.Client) error {
	return tx.RawScan(ctx, "SELECT id FROM jobs WHERE state = $1", func(rows *sql.Rows) error {
		for rows.Next() {
			var id int
			if err := rows.Scan(&id); err != nil {
				return err
			}
			// Consume id here.
		}
		return nil
	}, "ready")
})
```

- `RawScan` closes `rows` on return and checks `rows.Err()`. Return scan or
  application errors from the callback to abort the transaction.
- Do not retain `*sql.Rows` past the callback or issue additional SQL on the
  same transaction while iterating.
- Multi-table write CTEs follow database-specific snapshot and result
  semantics—validate the expected result before committing (GCORM never
  decomposes CTEs into separate statements).

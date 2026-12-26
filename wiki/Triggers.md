# Database Triggers

Declare a row-level database trigger with `@@trigger` inside the model whose
table fires it. PostgreSQL, MySQL, and SQLite support `Before` and `After`
triggers for `Insert`, `Update`, and `Delete`. Use one `event` per declaration
on SQLite and MySQL. On PostgreSQL choose either `event` or an `events` list.

## SQLite and MySQL

This trigger records each inserted order in a second table. Use this schema
with a SQLite or MySQL datasource.

```gcorm
model Order {
  id Int @id

  @@map("orders")
  @@trigger(
    name: "audit_order_insert",
    timing: After,
    event: Insert,
    body: "INSERT INTO order_audit (order_id) VALUES (NEW.id);"
  )
}

model OrderAudit {
  orderId Int @id @map("order_id")

  @@map("order_audit")
}
```

GCORM wraps the `body` in a compound SQL block. Supply SQL statements with a
semicolon after each statement. Use `\n` to separate lines, `\"` for a double
quote, and `\\` for a backslash inside the schema string.

## PostgreSQL

Use the same models with a PostgreSQL datasource and provide a complete
PL/pgSQL function body. GCORM creates the associated trigger function in the
table's schema. This is the model's `@@schema` or the active schema when
the model has none. The function captures the migration session's `search_path`,
so qualify references to tables in other schemas inside the body. When a
model's `@@schema` changes, the function moves with the table.

```gcorm
@@trigger(
  name: "audit_order_insert",
  timing: After,
  event: Insert,
  body: "BEGIN\n  INSERT INTO order_audit (order_id) VALUES (NEW.id);\n  RETURN NEW;\nEND;"
)
```

Return `NEW` from a `Before` insert or update to write the row, including any
changes the trigger made to `NEW`. Return `OLD` from a `Before` delete to let the
operation proceed. PostgreSQL ignores the return value of `After` triggers.
[PostgreSQL trigger functions](https://www.postgresql.org/docs/current/plpgsql-trigger.html)

PostgreSQL inline triggers also accept `body: sqlFile("functions/order.sql")`.
The file contains the complete PL/pgSQL body, including `BEGIN` and `END;`.
A private helper named `__gco_trg_…` belongs to the trigger. If the trigger
was deleted manually, GCORM can reuse its unchanged, unreferenced helper.
A conflicting helper or unsupported execution setting requires manual review.

## Shared PostgreSQL functions

A function declaration can serve several tables. The following example
records the table name, source ID and operation on each qualifying write.

```gcorm
model Audit {
  id       BigInt @id @identity(Always)
  source   String
  sourceId BigInt @map("source_id")
  op       String

  @@map("audit")
  @@schema("inbox")
}

function InboxSourceChange {
  schema     = "inbox"
  name       = "source_change"
  parameters = []
  returns    = "trigger"
  language   = "plpgsql"
  body       = sqlFile("functions/source_change.sql")
  dependsOn  = [Audit]
}

model Comment {
  cid     BigInt @id
  content String @map("body")
  likes   Int    @default(0)

  @@map("comment")
  @@trigger(
    name: "inbox_comment",
    timing: After,
    events: [Insert, Delete, Update],
    columns: [content],
    function: InboxSourceChange,
    args: ["cid"]
  )
}
```

Save this body in `functions/source_change.sql` relative to the declaration.

```sql
DECLARE
  row_data jsonb;
BEGIN
  IF TG_OP = 'DELETE' THEN
    row_data := to_jsonb(OLD);
  ELSE
    row_data := to_jsonb(NEW);
  END IF;
  INSERT INTO inbox.audit(source, source_id, op)
  VALUES (TG_TABLE_NAME, (row_data ->> TG_ARGV[0])::bigint, TG_OP);
  RETURN NULL;
END;
```

For a second table, reference `InboxSourceChange` and pass its physical
key name in `args`. GCORM resolves the logical function name and emits a
schema-qualified call even when two schemas have functions with identical
physical names.

- Choose exactly one of `body` and `function`. Only `function` accepts
  `args`. Each argument is a string available through `TG_ARGV`. Order,
  empty strings, quotes and backslashes are preserved.
- Supply at least one event and no duplicates. Event order has no effect.
  The example fires on all inserts and deletes, and only on updates that
  set `body`. Updating just `likes` produces no audit row.
- Changing the function body alone preserves its bindings. Removing a
  binding leaves the shared function and its other callers intact.
  Removing the last binding also leaves a declared function in place.
- Use [explicit adoption](DB-Push.md#adopting-an-existing-postgresql-project)
  for matching native functions and triggers. GCORM checks both objects
  separately and records their identities.

## Limiting Update Triggers to Columns

Add `columns` to an `Update` trigger to fire it only when an `UPDATE`
statement sets one of the listed fields. GCORM renders it as
`UPDATE OF "col1", "col2"` on PostgreSQL and SQLite. List schema field names;
`@map` column names are applied automatically.

```gcorm
model Product {
  id         Int    @id
  priceCents Int    @map("price_cents")
  status     String

  @@trigger(
    name: "product_price_audit",
    timing: After,
    event: Update,
    columns: [priceCents, status],
    body: "INSERT INTO price_audit (product_id) VALUES (NEW.id);"
  )
}
```

- `columns` requires `event: Update` or a PostgreSQL `events` list that includes
  `Update`. List distinct scalar fields on the same model.
- MySQL has no `UPDATE OF` clause, so `columns` fails validation there. Compare
  `OLD` and `NEW` values in the trigger body instead.
- The trigger fires when a listed column appears in the `UPDATE`'s `SET`
  list, even if its value does not change. Compare `OLD` and `NEW` in the body
  when only real changes matter.
- The order of the list does not matter: `db push` and `migrate diff` treat
  `[a, b]` and `[b, a]` as the same trigger. Adding or removing a column
  replaces the trigger.

## Naming and SQL

- `name` is the database trigger name. It must be unique within the table on
  PostgreSQL and throughout the database on MySQL and SQLite.
- In `body`, use physical table and column names, including `@@map` and
  `@map` overrides. Use the provider's `NEW` and `OLD` syntax for the selected
  event.
- Treat trigger bodies as trusted SQL. GCORM validates the declaration
  arguments. The database validates the SQL when it compiles or executes the
  trigger.
- Use custom SQL migrations for statement-level triggers, `WHEN` clauses,
  constraint triggers and transition tables.

## Applying Changes

```sh
gco validate --schema schema
gco migrate diff --name add_order_audit --schema schema
gco db push --schema schema
```

Use `gco migrate diff` to generate reviewable `up.sql` and `down.sql` files.
GCORM creates triggers after tables and constraints are ready. A trigger
replacement drops the old definition and creates the new one. Its down
migration restores the previous definition. A down migration cannot undo data
changes the trigger already performed.

MySQL migration scripts use the `mysql` client's `DELIMITER` command for
compound statements. `gco db push` sends each trigger definition to the driver
as one statement. [MySQL trigger syntax](https://dev.mysql.com/doc/refman/8.4/en/trigger-syntax.html)

Repeat `gco db push` to check for changes. If a managed trigger is changed or
removed in the schema, pass `--force` after reviewing the change. MySQL applies
DDL in separate commits, so a failed replacement can leave the old trigger
dropped. Correct the definition and rerun the push to create the missing
trigger.

`gco introspect` writes managed trigger definitions back to `.gcorm`. Existing
triggers created by custom SQL stay external until explicitly adopted.
An external trigger with a matching name can block creation. PostgreSQL
Push also blocks dropping its table or any column in its `UPDATE OF` list.
Check dependencies inside native trigger bodies manually. Offline migrations
cannot see external bindings, so inspect them before deployment.

During a SQLite table rebuild, `db push` restores native triggers attached to
the rebuilt table and checks that managed triggers compile against the new
schema. When applying generated migration files, include any native trigger
definitions needed by the rebuild in the reviewed SQL. See [SQLite migration notes](Migrations.md#sqlite-notes).

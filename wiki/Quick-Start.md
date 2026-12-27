# Quick Start

Create a Go module, define a `User` model, push the schema, and run your first
type-safe query.

## 1. Create a Module & Install `gco`

```sh
mkdir gcorm-demo && cd gcorm-demo
go mod init example.com/gcorm-demo
go install github.com/arsfy/gcorm/cmd/gco@latest
```

## 2. Initialize & Edit the Schema

```sh
gco init --yes --provider postgresql --schema-file schema/schema.gcorm --env DATABASE_URL --output ./gen --package db
```

Edit `schema/schema.gcorm`:

```gcorm
datasource db {
  provider = "postgresql"
  url      = env("DATABASE_URL")
}

generator client {
  provider = "gco-go"
  output   = "./gen"
  package  = "db"
}

model User {
  id        String   @id @default(uuid())
  email     String   @unique
  name      String?
  createdAt DateTime @default(now())

  @@map("users")
}
```

## 3. Validate, Format & Generate

```sh
gco validate --schema schema
gco fmt --schema schema
gco generate --schema schema
```

This creates `gen/client`, `gen/query`, and `gen/model`.

## 4. Install Driver & Push Schema

```sh
go get github.com/jackc/pgx/v5/stdlib
export DATABASE_URL='postgresql://postgres:postgres@localhost:5432/app?sslmode=disable'
gco db push --schema schema
```

## 5. Query the Database

```go
package main

import (
	"context"
	"database/sql"
	"os"

	_ "github.com/jackc/pgx/v5/stdlib"

	"example.com/gcorm-demo/gen/client"
	"example.com/gcorm-demo/gen/query"
)

func main() {
	ctx := context.Background()

	db, err := sql.Open("pgx", os.Getenv("DATABASE_URL"))
	if err != nil {
		panic(err)
	}
	defer db.Close()

	c := client.New(db, client.WithDialect("postgresql"))
	defer c.Close()

	_, err = c.User.Create().
		Set(
			query.User.Email.Set("ada@example.com"),
			query.User.Name.Set("Ada"),
		).
		Do(ctx)
	if err != nil {
		panic(err)
	}

	users, err := c.User.Query().
		Where(query.User.Email.Contains("@example.com")).
		OrderBy(query.User.CreatedAt.Desc()).
		Take(20).
		Do(ctx)
	if err != nil {
		panic(err)
	}

	_ = users
}
```

## Next Steps

- [Schema Guide](Schema-Guide.md) — Indexes, checks, identity modes, functions, seeds
- [Querying](Querying.md) — Upsert, bulk inserts, aggregates, raw SQL
- [DB Push](DB-Push.md) / [Embedded DB Push](Embedded-DB-Push.md) — Direct sync workflows
- [Migrations](Migrations.md) — Versioned SQL migrations

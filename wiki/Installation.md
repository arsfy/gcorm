# Installation

## Requirements

- **Go 1.26** or newer
- **Database:** PostgreSQL, MySQL, or SQLite
- A Go `database/sql` driver imported by your application

## Install the `gco` CLI

**Recommended (`go install`):**

```sh
go install github.com/arsfy/gcorm/cmd/gco@latest
```

Ensure `$(go env GOPATH)/bin` is on your `PATH`, then verify:

```sh
gco version
gco help
```

**Other options:**
- **Release archives:** download a prebuilt binary from GitHub Releases and
  place it on `PATH` (update manually; `gco upgrade` only upgrades `go install`
  installations).
- **From source:** `go run ./cmd/gco help` or `go build ./cmd/gco`.

## Database Drivers

Import the driver matching your datasource in your Go application:

| Provider | Install | Import |
| --- | --- | --- |
| PostgreSQL | `go get github.com/jackc/pgx/v5/stdlib` | `_ "github.com/jackc/pgx/v5/stdlib"` |
| MySQL | `go get github.com/go-sql-driver/mysql` | `_ "github.com/go-sql-driver/mysql"` |
| SQLite | `go get modernc.org/sqlite` | `_ "modernc.org/sqlite"` |

## Connection URL Formats

| Provider | Examples |
| --- | --- |
| PostgreSQL | `postgresql://user:pass@localhost:5432/app?sslmode=disable`<br>`postgres://user:pass@localhost:5432/app?search_path=app` |
| MySQL | `user:pass@tcp(localhost:3306)/app?parseTime=true`<br>`mysql://user:pass@localhost:3306/app?parseTime=true`<br>`unix(/tmp/mysql.sock)/app?parseTime=true` |
| SQLite | `file:./data/app.db?cache=shared&mode=rwc`<br>`sqlite://./data/app.db`<br>`./data/app.db` |

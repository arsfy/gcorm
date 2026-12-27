package schemautil

import (
	"fmt"
	"net/url"
	"strings"
)

// IsMySQLDSN recognizes URLs and driver network addresses, including
// connections that omit the optional user and password.
func IsMySQLDSN(raw string) bool {
	lower := strings.ToLower(raw)
	return strings.HasPrefix(lower, "mysql://") || mysqlNetworkDSN(lower)
}

func mysqlNetworkDSN(dsn string) bool {
	address, _, _ := strings.Cut(dsn, "?")
	if i := strings.LastIndexByte(address, '@'); i >= 0 {
		address = address[i+1:]
	}
	return strings.HasPrefix(address, "tcp(") || strings.HasPrefix(address, "unix(")
}

// MySQLDSN converts MySQL URLs and accepts native driver DSNs with or
// without the mysql:// prefix. Socket paths are not URL hostnames.
func MySQLDSN(raw string) (string, error) {
	if !strings.HasPrefix(strings.ToLower(raw), "mysql://") {
		return raw, nil
	}
	dsn := raw[len("mysql://"):]
	if mysqlNetworkDSN(dsn) {
		return dsn, nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("invalid mysql URL")
	}
	var b strings.Builder
	if u.User != nil {
		b.WriteString(u.User.Username())
		if pw, ok := u.User.Password(); ok {
			b.WriteByte(':')
			b.WriteString(pw)
		}
		b.WriteByte('@')
	}
	host := u.Host
	if host == "" {
		host = "localhost:3306"
	}
	b.WriteString("tcp(")
	b.WriteString(host)
	b.WriteString(")")
	dbName := strings.TrimPrefix(u.Path, "/")
	b.WriteByte('/')
	b.WriteString(dbName)
	if u.RawQuery != "" {
		b.WriteByte('?')
		b.WriteString(u.RawQuery)
	}
	return b.String(), nil
}

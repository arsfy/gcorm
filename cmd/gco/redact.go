package main

import "regexp"

var (
	databaseURL    = regexp.MustCompile(`(?i)\b(postgres(?:ql)?|mysql|mariadb|sqlite3?):/{1,2}\S+`)
	mysqlDSN       = regexp.MustCompile(`(?im)(^|[\s"'=])[^:\s@]*:\S[^\r\n]*?@((?:tcp[46]?|unix)\(|/)`)
	passwordOption = regexp.MustCompile(`(?i)\b((?:ssl)?password|passwd|pwd)\s*=\s*(?:'(?:\\.|[^'\\])*(?:'|$)|"(?:\\.|[^"\\])*(?:"|$)|(?:\\.|[^\s&])+)`)
)

// Mask credentials at the CLI boundary, including malformed connection
// strings that cannot be parsed by a driver.
func redactCredentials(message string) string {
	message = databaseURL.ReplaceAllString(message, "$1://[redacted]")
	message = mysqlDSN.ReplaceAllString(message, "${1}[redacted]@$2")
	return passwordOption.ReplaceAllString(message, "$1=[redacted]")
}

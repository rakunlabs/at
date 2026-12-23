package nativeauth

import (
	"bufio"
	"bytes"
	"compress/gzip"
	_ "embed"
	"log/slog"
	"strings"
	"sync"
)

// commonPasswordsGz holds the lowercased entries of at least 8 characters from
// the NCSC list of the 100,000 most used passwords in known breaches, as
// published in SecLists (MIT, github.com/danielmiessler/SecLists).
//
//go:embed common-passwords.txt.gz
var commonPasswordsGz []byte

var commonPasswords = sync.OnceValue(func() map[string]struct{} {
	set := make(map[string]struct{}, 50000)
	r, err := gzip.NewReader(bytes.NewReader(commonPasswordsGz))
	if err != nil {
		slog.Error("read common password list failed", "error", err.Error())
		return set
	}
	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		set[scanner.Text()] = struct{}{}
	}
	if err := scanner.Err(); err != nil {
		slog.Error("read common password list failed", "error", err.Error())
	}
	return set
})

// weakPassword explains why a new password is refused, or returns "". It is
// never applied at sign-in, so existing passwords keep working.
func weakPassword(username, password string) string {
	lower := strings.ToLower(strings.TrimSpace(password))
	if _, common := commonPasswords()[lower]; common {
		return "this password appears in lists of leaked passwords; choose a different one"
	}
	if username != "" && (lower == username || strings.Trim(strings.ReplaceAll(lower, username, ""), "0123456789!.-_@#*? ") == "") {
		return "the password must not be based on the username"
	}
	return ""
}

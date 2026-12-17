// Package pgadmin reaches PostgreSQL through the Query Tool of pgAdmin 4.
package pgadmin

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/malinatrash/pgadmin-bridge/v2/internal/port"
)

const (
	codeInternal   = "XX000"
	codeCanceled   = "57014"
	codeConnection = "08006"
	severityError  = "ERROR"
)

var (
	stateLine    = regexp.MustCompile(`(?m)^SQL state: (\w{5})`)
	messageLine  = regexp.MustCompile(`(?m)^ERROR:\s+(.+)`)
	detailLine   = regexp.MustCompile(`(?m)^Detail: (.+)`)
	hintLine     = regexp.MustCompile(`(?m)^Hint: (.+)`)
	positionLine = regexp.MustCompile(`(?m)^Character: (\d+)`)
)

// refused turns the error text pgAdmin shows into the fields a PostgreSQL client expects.
func refused(text string) *port.PgError {
	failure := &port.PgError{
		Severity: severityError,
		Code:     cmpOr(field(stateLine, text), codeInternal),
		Message:  cmpOr(field(messageLine, text), strings.TrimSpace(text)),
		Detail:   field(detailLine, text),
		Hint:     field(hintLine, text),
	}

	if position, err := strconv.Atoi(field(positionLine, text)); err == nil {
		failure.Position = position
	}

	return failure
}

func field(pattern *regexp.Regexp, text string) string {
	if m := pattern.FindStringSubmatch(text); m != nil {
		return strings.TrimSpace(m[1])
	}

	return ""
}

func cmpOr(value, fallback string) string {
	if value != "" {
		return value
	}

	return fallback
}

func lost(isSafe bool, format string, args ...any) *port.LostError {
	return &port.LostError{Reason: fmt.Sprintf(format, args...), IsSafe: isSafe}
}

func canceled() *port.PgError {
	return &port.PgError{
		Severity: severityError,
		Code:     codeCanceled,
		Message:  "canceling statement due to user request",
	}
}

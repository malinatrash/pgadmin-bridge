// Package core is the bridge itself: sessions, what is answered without pgAdmin and what is sent to it.
package core

import (
	"fmt"
	"time"

	"github.com/malinatrash/pgadmin-bridge/v2/internal/port"
)

// Settings is everything an operator can change while the bridge runs.
type Settings struct {
	Password         string
	IsReadOnly       bool
	Timeout          time.Duration
	Idle             time.Duration
	Lanes            int
	Cache            time.Duration
	RowCap           int
	CanSkipUnchanged bool
	Instances        []port.Instance
}

// setup lists the SET statements every backend starts with.
func (s Settings) setup() []string {
	statements := []string{}

	if s.IsReadOnly {
		statements = append(statements, "SET default_transaction_read_only = on")
	}

	if s.Timeout > 0 {
		statements = append(statements, fmt.Sprintf("SET statement_timeout = '%ds'", int(s.Timeout.Seconds())))
	}

	if s.Idle > 0 {
		idle := fmt.Sprintf("SET idle_in_transaction_session_timeout = '%ds'", int(s.Idle.Seconds()))
		statements = append(statements, idle)
	}

	return statements
}

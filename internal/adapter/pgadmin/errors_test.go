package pgadmin

import (
	"testing"

	"github.com/malinatrash/pgadmin-bridge/v2/internal/port"
)

func TestRefused(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		text     string
		expected port.PgError
	}{
		{
			name: "a postgres error as pgadmin prints it",
			text: "ERROR:  relation \"nope\" does not exist\nLINE 1: select * from nope\n" +
				"                      ^\nSQL state: 42P01\nCharacter: 15",
			expected: port.PgError{Severity: "ERROR", Code: "42P01", Message: `relation "nope" does not exist`, Position: 15},
		},
		{
			name: "detail and hint",
			text: "ERROR:  duplicate key value\nSQL state: 23505\nDetail: Key (id)=(1) already exists.\nHint: Use another id.",
			expected: port.PgError{
				Severity: "ERROR",
				Code:     "23505",
				Message:  "duplicate key value",
				Detail:   "Key (id)=(1) already exists.",
				Hint:     "Use another id.",
			},
		},
		{
			name:     "a message of pgadmin itself",
			text:     "  Transaction ID not found in the session. ",
			expected: port.PgError{Severity: "ERROR", Code: "XX000", Message: "Transaction ID not found in the session."},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := *refused(tt.text); got != tt.expected {
				t.Errorf("refused(%q) = %+v, want %+v", tt.text, got, tt.expected)
			}
		})
	}
}

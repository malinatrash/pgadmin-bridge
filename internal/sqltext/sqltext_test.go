package sqltext_test

import (
	"testing"

	"github.com/malinatrash/pgadmin-bridge/v2/internal/sqltext"
)

func TestSkeleton(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		sql      string
		expected string
	}{
		{name: "code is upper-cased", sql: "select a from t", expected: "SELECT A FROM T"},
		{name: "string literal", sql: "select 'a;b' x", expected: "SELECT '   ' X"},
		{name: "doubled quote", sql: "select 'it''s' x", expected: "SELECT '     ' X"},
		{name: "escape string", sql: `select E'a\'b' x`, expected: "SELECT E'    ' X"},
		{name: "quoted name", sql: `select "from" x`, expected: `SELECT "    " X`},
		{name: "line comment", sql: "select 1 -- update\nfrom t", expected: "SELECT 1          \nFROM T"},
		{name: "nested block comment", sql: "a /* b /* c */ d */ e", expected: "A                   E"},
		{name: "dollar quote", sql: "do $$ begin; end $$ x", expected: "DO $              $ X"},
		{name: "tagged dollar quote", sql: "do $f$ a $$ b $f$ x", expected: "DO $            $ X"},
		{name: "parameters stay", sql: "select $1, $2", expected: "SELECT $1, $2"},
		{name: "unterminated string", sql: "select 'abc", expected: "SELECT '   "},
		{name: "offsets survive non-ascii", sql: "select 'ы', ж", expected: "SELECT '  ', ж"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := sqltext.Skeleton(tt.sql)
			if got != tt.expected {
				t.Errorf("Skeleton(%q) = %q, want %q", tt.sql, got, tt.expected)
			}

			if len(got) != len(tt.sql) {
				t.Errorf("Skeleton(%q) is %d bytes long, want %d", tt.sql, len(got), len(tt.sql))
			}
		})
	}
}

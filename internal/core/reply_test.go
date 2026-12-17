package core

import "testing"

func TestTagOf(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		status   string
		count    int
		expected string
	}{
		{name: "rows without a status", status: "", count: 3, expected: "SELECT 3"},
		{name: "status of an update", status: "UPDATE 3", count: 0, expected: "UPDATE 3"},
		{name: "notices before the status", status: "NOTICE:  hello\nDO", count: 0, expected: "DO"},
		{name: "trailing newline", status: "SET\n", count: 0, expected: "SET"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := tagOf(tt.status, tt.count); got != tt.expected {
				t.Errorf("tagOf(%q, %d) = %q, want %q", tt.status, tt.count, got, tt.expected)
			}
		})
	}
}

func TestPlans(t *testing.T) {
	t.Parallel()

	stmt := analyze("select * from t -- all of it\n;")

	tests := []struct {
		name     string
		plan     plan
		expected string
	}{
		{
			name:     "wrapped",
			plan:     wrapPlan(stmt, 11, pagingLimited),
			expected: "select * from (\nselect * from t\n) \"pgb\" limit 11",
		},
		{
			name:     "cursor in the client's transaction",
			plan:     cursorPlan(stmt, "pgb_1", 0, 11, false),
			expected: `DECLARE "pgb_1" NO SCROLL CURSOR FOR select * from t; FETCH FORWARD 11 FROM "pgb_1"`,
		},
		{
			name: "cursor in a transaction of its own, past the rows already sent",
			plan: cursorPlan(stmt, "pgb_2", 11, 10, true),
			expected: `BEGIN; DECLARE "pgb_2" NO SCROLL CURSOR FOR select * from t; ` +
				`MOVE FORWARD 11 IN "pgb_2"; FETCH FORWARD 10 FROM "pgb_2"`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if tt.plan.sql != tt.expected {
				t.Errorf("sql = %q, want %q", tt.plan.sql, tt.expected)
			}

			if got := tt.plan.sql[tt.plan.offset : tt.plan.offset+len(stmt.body)]; got != stmt.body {
				t.Errorf("offset %d points at %q, want the client's statement", tt.plan.offset, got)
			}
		})
	}
}

package core

import "testing"

func TestStatement_columnsQuery(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		sql      string
		expected string
	}{
		{name: "select", sql: "select a from t", expected: "select * from (\nselect a from t\n) \"pgb\" limit 0"},
		{
			name:     "insert",
			sql:      "insert into orders (a, b) values (NULL, (select 1)) returning id, created_at",
			expected: "select id, created_at from orders limit 0",
		},
		{
			name:     "insert with a quoted schema and an alias",
			sql:      `INSERT INTO "My Schema"."from" AS f VALUES (1) ON CONFLICT DO NOTHING RETURNING f.*;`,
			expected: `select f.* from "My Schema"."from" AS f limit 0`,
		},
		{name: "insert from select", sql: "insert into t select * from x returning *", expected: "select * from t limit 0"},
		{name: "insert of defaults", sql: "insert into t default values returning id", expected: "select id from t limit 0"},
		{
			name:     "update with a join",
			sql:      "update orders o set a = 1, b = (select 2 from z) from customers c where c.id = o.cid returning o.id, c.name",
			expected: "select o.id, c.name from orders o, customers c limit 0",
		},
		{name: "update", sql: "update only t set a = 'returning' returning a as was", expected: "select a as was from only t limit 0"},
		{
			name:     "delete with using",
			sql:      "delete from t using u where t.id = u.id returning t.id",
			expected: "select t.id from t, u limit 0",
		},
		{name: "write that returns nothing", sql: "update t set a = 1", expected: ""},
		{name: "returning inside a cte", sql: "with x as (delete from t returning *) select * from x", expected: ""},
		{name: "two statements", sql: "delete from t returning id; select 1", expected: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := analyze(tt.sql).columnsQuery(); got != tt.expected {
				t.Errorf("columnsQuery(%q) = %q, want %q", tt.sql, got, tt.expected)
			}
		})
	}
}

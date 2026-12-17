package core

import "testing"

func TestAgeBound(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		sql      string
		shape    string
		bound    int64
		expected bool
	}{
		{
			name:     "one filter",
			sql:      "select 1 from pg_class T where pg_catalog.age(T.xmin) <= 120",
			shape:    "select 1 from pg_class T where pg_catalog.age(T.xmin) <= ?",
			bound:    120,
			expected: true,
		},
		{
			name:     "two filters take the wider one",
			sql:      "where (age(T.xmin) <= 7 or age(C.xmin) <= 90)",
			shape:    "where (age(T.xmin) <= ? or age(C.xmin) <= ?)",
			bound:    90,
			expected: true,
		},
		{
			name:     "filter on a computed age",
			sql:      "select * from (select min(age(xmin)) age from t) sub where age <= 15",
			shape:    "select * from (select min(age(xmin)) age from t) sub where age <= ?",
			bound:    15,
			expected: true,
		},
		{name: "no filter", sql: "select 1 from pg_class", shape: "select 1 from pg_class"},
		{name: "other comparison", sql: "where page <= 5", shape: "where page <= 5"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			shape, bound, ok := ageBound(tt.sql)
			if shape != tt.shape || bound != tt.bound || ok != tt.expected {
				t.Errorf("ageBound(%q) = %q, %d, %v", tt.sql, shape, bound, ok)
			}
		})
	}
}

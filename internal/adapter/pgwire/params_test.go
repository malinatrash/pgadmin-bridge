package pgwire

import "testing"

func text(value string) parameter {
	return parameter{value: []byte(value)}
}

func TestSubstitute(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		sql      string
		params   []parameter
		oids     []uint32
		expected string
	}{
		{
			name:     "typed, untyped and null",
			sql:      "select $1, $2, $3",
			params:   []parameter{text("5"), text("it's"), {isNull: true}},
			oids:     []uint32{oidInt4, 0, 1043},
			expected: "select '5'::int4, 'it''s', NULL::varchar",
		},
		{
			name:     "placeholders in literals, quoted names and comments stay",
			sql:      `select $1, '$1', "$1", $$x $1$$ -- $1`,
			params:   []parameter{text("a")},
			expected: `select 'a', '$1', "$1", $$x $1$$ -- $1`,
		},
		{
			name:     "two digits",
			sql:      "select $10, $1",
			params:   []parameter{text("1"), {}, {}, {}, {}, {}, {}, {}, {}, text("10")},
			expected: "select '10', '1'",
		},
		{
			name:     "binary int",
			sql:      "select $1",
			params:   []parameter{{format: formatBinary, value: []byte{0, 0, 0, 9}}},
			oids:     []uint32{oidInt4},
			expected: "select '9'::int4",
		},
		{
			name:     "binary bytea",
			sql:      "select $1",
			params:   []parameter{{format: formatBinary, value: []byte{0, 0xFF}}},
			oids:     []uint32{oidBytea},
			expected: `select '\x00ff'::bytea`,
		},
		{
			name:     "binary numeric",
			sql:      "select $1",
			params:   []parameter{{format: formatBinary, value: []byte{0, 2, 0, 0, 0x40, 0, 0, 4, 0, 123, 0x11, 0x94}}},
			oids:     []uint32{oidNumeric},
			expected: "select '-123.4500'::numeric",
		},
		{
			name: "binary int4 array",
			sql:  "select $1",
			params: []parameter{{format: formatBinary, value: []byte{
				0, 0, 0, 1, 0, 0, 0, 1, 0, 0, 0, 23, 0, 0, 0, 2, 0, 0, 0, 1,
				0, 0, 0, 4, 0, 0, 0, 5, 0xFF, 0xFF, 0xFF, 0xFF,
			}}},
			oids:     []uint32{1007},
			expected: `select '{"5",NULL}'::int4[]`,
		},
		{
			name:     "broken utf-8 is replaced",
			sql:      "select $1",
			params:   []parameter{{value: []byte{'a', 0xFF}}},
			expected: "select 'a�'",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got, err := substitute(tt.sql, tt.params, tt.oids); err != nil || got != tt.expected {
				t.Errorf("substitute(%q) = %q, %v, want %q", tt.sql, got, err, tt.expected)
			}
		})
	}
}

func TestSubstitute_rejects(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		sql    string
		params []parameter
		oids   []uint32
	}{
		{name: "missing parameter", sql: "select $2", params: []parameter{text("a")}},
		{name: "parameter zero", sql: "select $0", params: []parameter{text("a")}},
		{
			name:   "binary value of a type the bridge cannot read",
			sql:    "select $1",
			params: []parameter{{format: formatBinary, value: make([]byte, 16)}},
			oids:   []uint32{1186},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got, err := substitute(tt.sql, tt.params, tt.oids); err == nil {
				t.Errorf("substitute(%q) = %q, want an error", tt.sql, got)
			}
		})
	}
}

func TestParseBind(t *testing.T) {
	t.Parallel()

	raw := []byte{
		0, 2, 0, 0, 0, 1,
		0, 3,
		0, 0, 0, 1, 'a',
		0, 0, 0, 2, 0, 9,
		0xFF, 0xFF, 0xFF, 0xFF,
		0, 1, 0, 1,
	}

	params, results, err := parseBind(raw)
	if err != nil {
		t.Fatal(err)
	}

	if len(params) != 3 || string(params[0].value) != "a" || params[1].format != formatBinary || !params[2].isNull {
		t.Errorf("parameters = %+v", params)
	}

	if len(results) != 1 || results[0] != formatBinary {
		t.Errorf("result formats = %v", results)
	}

	for cut := range raw {
		if _, _, err := parseBind(raw[:cut]); err == nil {
			t.Errorf("a Bind message cut to %d bytes is accepted", cut)
		}
	}
}

package pgwire

import (
	"bytes"
	"encoding/binary"
	"testing"
)

// firstDay is 0001-01-01 in microseconds since 2000-01-01: 730119 days earlier.
var firstDay int64 = -730_119 * 86_400 * 1_000_000

func be16(values ...uint16) []byte {
	var out []byte
	for _, v := range values {
		out = binary.BigEndian.AppendUint16(out, v)
	}

	return out
}

func TestEncode(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		text     string
		oid      uint32
		expected []byte
	}{
		{name: "bool true", text: "t", oid: oidBool, expected: []byte{1}},
		{name: "bool false", text: "f", oid: oidBool, expected: []byte{0}},
		{name: "int2", text: "-2", oid: oidInt2, expected: be16(0xFFFE)},
		{name: "int4", text: "7", oid: oidInt4, expected: []byte{0, 0, 0, 7}},
		{name: "int8 past float precision", text: "9007199254740993", oid: oidInt8, expected: []byte{0, 0x20, 0, 0, 0, 0, 0, 1}},
		{name: "oid above int32", text: "4294967295", oid: oidOID, expected: []byte{0xFF, 0xFF, 0xFF, 0xFF}},
		{name: "float8", text: "1.5", oid: oidFloat8, expected: []byte{0x3F, 0xF8, 0, 0, 0, 0, 0, 0}},
		{name: "bytea in hex", text: `\x00ff`, oid: oidBytea, expected: []byte{0, 0xFF}},
		{name: "date at the epoch", text: "2000-01-01", oid: oidDate, expected: []byte{0, 0, 0, 0}},
		{name: "date before the epoch", text: "1999-12-31", oid: oidDate, expected: []byte{0xFF, 0xFF, 0xFF, 0xFF}},
		{name: "date infinity", text: "infinity", oid: oidDate, expected: []byte{0x7F, 0xFF, 0xFF, 0xFF}},
		{name: "time", text: "12:34:56.5", oid: oidTime, expected: binary.BigEndian.AppendUint64(nil, 45_296_500_000)},
		{name: "timestamp at the epoch", text: "2000-01-01 00:00:00", oid: oidTimestamp, expected: make([]byte, 8)},
		{
			name:     "timestamp far from the epoch",
			text:     "0001-01-01 00:00:00",
			oid:      oidTimestamp,
			expected: binary.BigEndian.AppendUint64(nil, uint64(firstDay)),
		},
		{
			name:     "timestamp infinity",
			text:     "infinity",
			oid:      oidTimestamp,
			expected: []byte{0x7F, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF},
		},
		{
			name:     "timestamptz with a short offset",
			text:     "2000-01-01 05:00:00+05",
			oid:      oidTimestampTZ,
			expected: make([]byte, 8),
		},
		{
			name:     "timestamptz with minutes in the offset",
			text:     "2000-01-01 05:30:00.000001+05:30",
			oid:      oidTimestampTZ,
			expected: []byte{0, 0, 0, 0, 0, 0, 0, 1},
		},
		{name: "numeric zero", text: "0", oid: oidNumeric, expected: be16(0, 0, 0, 0)},
		{name: "numeric with a fraction", text: "10000.01", oid: oidNumeric, expected: be16(3, 1, 0, 2, 1, 0, 100)},
		{name: "negative numeric", text: "-123.4500", oid: oidNumeric, expected: be16(2, 0, 0x4000, 4, 123, 4500)},
		{name: "small numeric", text: "0.0001", oid: oidNumeric, expected: be16(1, 0xFFFF, 0, 4, 1)},
		{name: "numeric nan", text: "NaN", oid: oidNumeric, expected: be16(0, 0, 0xC000, 0)},
		{
			name:     "uuid",
			text:     "123e4567-e89b-12d3-a456-426614174000",
			oid:      oidUUID,
			expected: []byte{0x12, 0x3e, 0x45, 0x67, 0xe8, 0x9b, 0x12, 0xd3, 0xa4, 0x56, 0x42, 0x66, 0x14, 0x17, 0x40, 0},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := encode(tt.text, tt.oid)
			if err != nil || !bytes.Equal(got, tt.expected) {
				t.Errorf("encode(%q, %d) = %x, %v, want %x", tt.text, tt.oid, got, err, tt.expected)
			}
		})
	}
}

func TestEncode_rejects(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		text string
		oid  uint32
	}{
		{name: "int out of range", text: "70000", oid: oidInt2},
		{name: "not a number", text: "abc", oid: oidInt4},
		{name: "date before christ", text: "0044-03-15 BC", oid: oidDate},
		{name: "broken uuid", text: "123", oid: oidUUID},
		{name: "type without a binary form", text: "(1,2)", oid: oidPoint},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got, err := encode(tt.text, tt.oid); err == nil {
				t.Errorf("encode(%q, %d) = %x, want an error", tt.text, tt.oid, got)
			}
		})
	}
}

func TestDecode(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		raw      []byte
		oid      uint32
		expected string
	}{
		{name: "bool", raw: []byte{1}, oid: oidBool, expected: "true"},
		{name: "int2", raw: be16(0xFFFE), oid: oidInt2, expected: "-2"},
		{name: "int8", raw: binary.BigEndian.AppendUint64(nil, 1<<40), oid: oidInt8, expected: "1099511627776"},
		{name: "float4 keeps its shortest form", raw: []byte{0x3D, 0xCC, 0xCC, 0xCD}, oid: oidFloat4, expected: "0.1"},
		{name: "float8", raw: []byte{0x3F, 0xF8, 0, 0, 0, 0, 0, 0}, oid: oidFloat8, expected: "1.5"},
		{name: "date", raw: []byte{0, 0, 0, 9}, oid: oidDate, expected: "2000-01-10"},
		{name: "time", raw: binary.BigEndian.AppendUint64(nil, 45_296_500_000), oid: oidTime, expected: "12:34:56.5"},
		{name: "timestamp", raw: binary.BigEndian.AppendUint64(nil, 1_000_000), oid: oidTimestamp, expected: "2000-01-01 00:00:01"},
		{
			name:     "timestamptz",
			raw:      binary.BigEndian.AppendUint64(nil, 1_000_000),
			oid:      oidTimestampTZ,
			expected: "2000-01-01 00:00:01+00:00",
		},
		{
			name:     "timestamp before the epoch",
			raw:      binary.BigEndian.AppendUint64(nil, uint64(0xFFFFFFFFFFFFFFFF)),
			oid:      oidTimestamp,
			expected: "1999-12-31 23:59:59.999999",
		},
		{
			name:     "uuid",
			raw:      []byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 7},
			oid:      oidUUID,
			expected: "00000000-0000-0000-0000-000000000007",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got, err := decode(tt.raw, tt.oid); err != nil || got != tt.expected {
				t.Errorf("decode(%x, %d) = %q, %v, want %q", tt.raw, tt.oid, got, err, tt.expected)
			}
		})
	}
}

func TestDecode_rejects(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		raw  []byte
		oid  uint32
	}{
		{name: "short numeric", raw: []byte{0, 0}, oid: oidNumeric},
		{name: "interval", raw: make([]byte, 16), oid: 1186},
		{name: "short integer", raw: []byte{1}, oid: oidInt4},
		{name: "short uuid", raw: []byte{1, 2}, oid: oidUUID},
		{name: "short date", raw: []byte{1, 2}, oid: oidDate},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got, err := decode(tt.raw, tt.oid); err == nil {
				t.Errorf("decode(%x, %d) = %q, want an error", tt.raw, tt.oid, got)
			}
		})
	}
}

func TestEncode_arrays(t *testing.T) {
	t.Parallel()

	header := func(dims, hasNull, element uint32, sizes ...uint32) []byte {
		out := binary.BigEndian.AppendUint32(nil, dims)
		out = binary.BigEndian.AppendUint32(out, hasNull)
		out = binary.BigEndian.AppendUint32(out, element)

		for _, size := range sizes {
			out = binary.BigEndian.AppendUint32(out, size)
			out = binary.BigEndian.AppendUint32(out, 1)
		}

		return out
	}
	item := func(value ...byte) []byte {
		return append(binary.BigEndian.AppendUint32(nil, uint32(len(value))), value...)
	}
	null := []byte{0xFF, 0xFF, 0xFF, 0xFF}

	tests := []struct {
		name     string
		text     string
		oid      uint32
		expected []byte
	}{
		{name: "empty", text: "{}", oid: 1007, expected: header(0, 0, oidInt4)},
		{
			name:     "int4 with a null",
			text:     "{1,NULL,3}",
			oid:      1007,
			expected: bytes.Join([][]byte{header(1, 1, oidInt4, 3), item(0, 0, 0, 1), null, item(0, 0, 0, 3)}, nil),
		},
		{
			name:     "text with quotes, commas and a quoted NULL",
			text:     `{plain,"a, b","say \"hi\"","NULL"}`,
			oid:      1009,
			expected: bytes.Join([][]byte{header(1, 0, oidText, 4), item([]byte("plain")...), item([]byte("a, b")...), item([]byte(`say "hi"`)...), item([]byte("NULL")...)}, nil),
		},
		{
			name:     "two dimensions",
			text:     "{{1,2},{3,4}}",
			oid:      1005,
			expected: bytes.Join([][]byte{header(2, 0, oidInt2, 2, 2), item(0, 1), item(0, 2), item(0, 3), item(0, 4)}, nil),
		},
		{
			name:     "explicit bounds",
			text:     "[0:1]={7,8}",
			oid:      1016,
			expected: bytes.Join([][]byte{header(1, 0, oidInt8, 2), item(0, 0, 0, 0, 0, 0, 0, 7), item(0, 0, 0, 0, 0, 0, 0, 8)}, nil),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := encode(tt.text, tt.oid)
			if err != nil || !bytes.Equal(got, tt.expected) {
				t.Fatalf("encode(%q, %d) = %x, %v, want %x", tt.text, tt.oid, got, err, tt.expected)
			}

			back, err := decode(got, tt.oid)
			if err != nil {
				t.Fatalf("decode of the encoded array: %v", err)
			}

			again, err := encode(back, tt.oid)
			if err != nil || !bytes.Equal(again, got) {
				t.Errorf("the array comes back as %q, which encodes to %x, %v", back, again, err)
			}
		})
	}

	for _, broken := range []string{"", "1,2", "{1,2", "{1}}", `{"a}`, "{{{{{{{1}}}}}}}"} {
		if got, err := encode(broken, 1007); err == nil {
			t.Errorf("encode(%q) = %x, want an error", broken, got)
		}
	}
}

func TestDecode_numeric(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		expected string
	}{
		{name: "zero", expected: "0"},
		{name: "integer", expected: "42"},
		{name: "fraction keeps its scale", expected: "-123.4500"},
		{name: "small", expected: "0.0001"},
		{name: "wide", expected: "10000.01"},
		{name: "many groups", expected: "123456789012.345678901"},
		{name: "trailing zero groups", expected: "100000000"},
		{name: "not a number", expected: "NaN"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			raw, err := encodeNumeric(tt.expected)
			if err != nil {
				t.Fatal(err)
			}

			if got, err := decode(raw, oidNumeric); err != nil || got != tt.expected {
				t.Errorf("decode(%x) = %q, %v, want %q", raw, got, err, tt.expected)
			}
		})
	}
}

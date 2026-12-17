package pgwire

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func TestEncodeInterval(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		text   string
		micros int64
		days   int32
		months int32
	}{
		{name: "zero", text: "00:00:00"},
		{name: "days and hours", text: "1 day 02:00:00", micros: 7_200_000_000, days: 1},
		{name: "everything", text: "1 year 2 mons 3 days 04:05:06.7", micros: 14_706_700_000, days: 3, months: 14},
		{name: "mixed signs", text: "-1 mons +2 days -00:00:00.000001", micros: -1, days: 2, months: -1},
		{name: "only months", text: "3 mons", months: 3},
		{name: "long clock", text: "100:00:00", micros: 360_000_000_000},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			want := binary.BigEndian.AppendUint64(nil, uint64(tt.micros))
			want = binary.BigEndian.AppendUint32(want, uint32(tt.days))
			want = binary.BigEndian.AppendUint32(want, uint32(tt.months))

			if got, err := encode(tt.text, oidInterval); err != nil || !bytes.Equal(got, want) {
				t.Errorf("encode(%q) = %x, %v, want %x", tt.text, got, err, want)
			}
		})
	}

	for _, broken := range []string{"P1Y2M", "1 fortnight", "12:00"} {
		if got, err := encode(broken, oidInterval); err == nil {
			t.Errorf("encode(%q) = %x, want an error", broken, got)
		}
	}
}

func TestDecode_textLikeTypes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		raw      []byte
		oid      uint32
		expected string
	}{
		{name: "bpchar", raw: []byte("KZ"), oid: oidBpchar, expected: "KZ"},
		{name: "jsonb drops its version", raw: []byte("\x01{}"), oid: oidJSONB, expected: "{}"},
		{
			name:     "interval",
			raw:      []byte{0, 0, 0, 0, 0, 0, 0, 5, 0, 0, 0, 2, 0xFF, 0xFF, 0xFF, 0xFF},
			oid:      oidInterval,
			expected: "-1 mons 2 days 5 microseconds",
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

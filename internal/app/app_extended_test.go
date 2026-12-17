package app_test

import (
	"encoding/binary"
	"math"
	"testing"
	"time"

	"github.com/malinatrash/pgadmin-bridge/v2/internal/adapter/pgwire/pgwiretest"
)

const (
	oidBool    = 16
	oidInt8    = 20
	oidInt4    = 23
	oidText    = 25
	oidVarchar = 1043
	oidUUID    = 2950
)

func TestApp_ParametersAreSubstituted(t *testing.T) {
	t.Parallel()

	client := start(t, nil).connect()
	answer := client.Roundtrip(
		pgwiretest.Parse("", "echo $1, $2, $3, '$1', $$x $1$$ -- $2", oidInt4, 0, oidVarchar),
		pgwiretest.Bind("", "", [][]byte{[]byte("5"), []byte("it's"), nil}, nil, nil),
		pgwiretest.Describe('P', ""),
		pgwiretest.Execute("", 0),
		pgwiretest.Sync(),
	)

	expect(t, "kinds", answer.Kinds, "12TDCZ")
	expect(t, "statement sent to pgAdmin", *answer.Rows[0][0], "echo '5'::int4, 'it''s', NULL::varchar, '$1', $$x $1$$ -- $2")
}

func TestApp_BinaryParametersAndDescribeStatement(t *testing.T) {
	t.Parallel()

	client := start(t, nil).connect()
	id := make([]byte, 16)
	id[15] = 7

	answer := client.Roundtrip(
		pgwiretest.Parse("s1", "echo $1 $2 $3", oidInt8, oidBool, oidUUID),
		pgwiretest.Describe('S', "s1"),
		pgwiretest.Bind("p1", "s1", [][]byte{binary.BigEndian.AppendUint64(nil, math.MaxUint64-1), {1}, id}, []int16{1, 1, 1}, nil),
		pgwiretest.Execute("p1", 0),
		pgwiretest.Describe('P', "p1"),
		pgwiretest.Sync(),
	)

	expect(t, "kinds", answer.Kinds, "1tn2DCTZ")

	described := answer.Messages[1].Body
	expect(t, "parameter count", binary.BigEndian.Uint16(described), 3)
	expect(t, "first parameter type", binary.BigEndian.Uint32(described[2:]), oidInt8)
	expect(t, "statement sent to pgAdmin", *answer.Rows[0][0],
		"echo '-2'::int8 'true'::bool '00000000-0000-0000-0000-000000000007'::uuid")
}

func TestApp_BinaryColumns(t *testing.T) {
	t.Parallel()

	client := start(t, nil).connect()
	answer := client.Roundtrip(
		pgwiretest.Parse("", "select typed"),
		pgwiretest.Bind("", "", nil, nil, []int16{1}),
		pgwiretest.Describe('P', ""),
		pgwiretest.Execute("", 0),
		pgwiretest.Sync(),
	)

	expect(t, "kinds", answer.Kinds, "12TDCZ")

	types, formats := described(answer.Messages[2].Body)
	expect(t, "column types", types, []uint32{23, 20, 701, 16, 1700, 1082, 1184, 2950, 1007})
	expect(t, "column formats", formats, []uint16{1, 1, 1, 1, 1, 1, 1, 1, 1})

	cells := pgwiretest.Cells(answer.Messages[3].Body)
	expect(t, "int4", int32(binary.BigEndian.Uint32(cells[0])), 7)
	expect(t, "int8 past the reach of a float", int64(binary.BigEndian.Uint64(cells[1])), int64(9007199254740993))
	expect(t, "float8", math.Float64frombits(binary.BigEndian.Uint64(cells[2])), 1.5)
	expect(t, "bool", cells[3], []byte{1})
	expect(t, "numeric", cells[4], []byte{0, 2, 0, 0, 0x40, 0, 0, 4, 0, 123, 0x11, 0x94})

	since := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	days := int(time.Date(2024, 2, 29, 0, 0, 0, 0, time.UTC).Sub(since).Hours() / 24)
	expect(t, "date", int32(binary.BigEndian.Uint32(cells[5])), days)

	moment := time.Date(2026, 10, 21, 7, 0, 0, 500_000_000, time.UTC)
	expect(t, "timestamptz", int64(binary.BigEndian.Uint64(cells[6])), moment.Sub(since).Microseconds())
	expect(t, "uuid", cells[7][:4], []byte{0x12, 0x3e, 0x45, 0x67})
	expect(t, "array", cells[8], []byte{
		0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 23, 0, 0, 0, 2, 0, 0, 0, 1,
		0, 0, 0, 4, 0, 0, 0, 1, 0, 0, 0, 4, 0, 0, 0, 2,
	})
}

func TestApp_EmptyAndClose(t *testing.T) {
	t.Parallel()

	client := start(t, nil).connect()
	answer := client.Roundtrip(
		pgwiretest.Parse("", "  "),
		pgwiretest.Bind("", "", nil, nil, nil),
		pgwiretest.Describe('P', ""),
		pgwiretest.Execute("", 0),
		pgwiretest.ClosePortal('S', ""),
		pgwiretest.Sync(),
	)

	expect(t, "kinds", answer.Kinds, "12nI3Z")
}

func TestApp_ErrorSkipsToSync(t *testing.T) {
	t.Parallel()

	client := start(t, nil).connect()
	failed := client.Roundtrip(
		pgwiretest.Parse("", "select * from nope"),
		pgwiretest.Bind("", "", nil, nil, nil),
		pgwiretest.Describe('P', ""),
		pgwiretest.Execute("", 0),
		pgwiretest.Sync(),
	)

	expect(t, "kinds after a failed describe", failed.Kinds, "12EZ")
	expect(t, "sqlstate", failed.Failure["C"], "42P01")

	missing := client.Roundtrip(
		pgwiretest.Parse("", "echo $9"),
		pgwiretest.Bind("", "", nil, nil, nil),
		pgwiretest.Execute("", 0),
		pgwiretest.Sync(),
	)

	expect(t, "kinds after a missing parameter", missing.Kinds, "1EZ")
	expect(t, "message", missing.Failure["M"], "there is no parameter $9")
	expect(t, "sqlstate of a protocol error", missing.Failure["C"], "08P01")
	expect(t, "kinds of the next select", client.Query("select two").Kinds, "TDDCZ")
}

// described reads the type and the format of every column of a RowDescription.
func described(body []byte) (types []uint32, formats []uint16) {
	rest := body[2:]

	for range binary.BigEndian.Uint16(body) {
		for rest[0] != 0 {
			rest = rest[1:]
		}

		types = append(types, binary.BigEndian.Uint32(rest[7:]))
		formats = append(formats, binary.BigEndian.Uint16(rest[17:]))
		rest = rest[19:]
	}

	return types, formats
}

func TestApp_DescribeStatementTellsTheColumns(t *testing.T) {
	t.Parallel()

	s := start(t, nil)
	client := s.connect()
	answer := client.Roundtrip(
		pgwiretest.Parse("s1", "select two where 1 = $1 and 'x' = $2", oidInt4, 0),
		pgwiretest.Describe('S', "s1"),
		pgwiretest.Bind("", "s1", [][]byte{[]byte("1"), []byte("x")}, nil, nil),
		pgwiretest.Execute("", 0),
		pgwiretest.Describe('S', "s1"),
		pgwiretest.Sync(),
	)

	expect(t, "kinds", answer.Kinds, "1tT2DDCtTZ")

	parameters := answer.Messages[1].Body
	expect(t, "parameter count", binary.BigEndian.Uint16(parameters), 2)
	expect(t, "declared parameter type", binary.BigEndian.Uint32(parameters[2:]), oidInt4)
	expect(t, "undeclared parameter type", binary.BigEndian.Uint32(parameters[6:]), oidText)

	types, formats := described(answer.Messages[2].Body)
	expect(t, "column types", types, []uint32{oidInt4, oidBool, oidText})
	expect(t, "column formats before bind", formats, []uint16{0, 0, 0})
	expect(t, "queries run to learn the columns", s.started("where 1 = NULL::int4 and 'x' = NULL\n) \"pgb\" limit 0"), 1)
}

func TestApp_DescribeStatementKeepsTheTransaction(t *testing.T) {
	t.Parallel()

	s := start(t, nil)
	client := s.connect()
	client.Query("begin")

	answer := client.Roundtrip(
		pgwiretest.Parse("s1", "select * from nope where a = $1", 0),
		pgwiretest.Describe('S', "s1"),
		pgwiretest.Sync(),
	)

	expect(t, "kinds when the columns cannot be known", answer.Kinds, "1tnZ")
	expect(t, "tx after a failed describe", answer.Tx, "T")
	expect(t, "savepoints rolled back", s.started(`ROLLBACK TO SAVEPOINT "pgb_describe"`), 1)
	expect(t, "tx after the next statement", client.Query("select two").Tx, "T")
}

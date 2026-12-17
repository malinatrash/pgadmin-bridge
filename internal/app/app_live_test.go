//go:build live

package app_test

import (
	"encoding/binary"
	"math"
	"os"
	"strconv"
	"testing"

	"github.com/malinatrash/pgadmin-bridge/v2/internal/adapter/pgwire/pgwiretest"
)

const series = "select g from generate_series(1, 100) g"

// live connects to a bridge that runs against a real pgAdmin; see CONTRIBUTING.md.
func live(t *testing.T) *pgwiretest.Client {
	t.Helper()

	address := os.Getenv("PGB_LIVE_ADDR")
	if address == "" {
		t.Skip("PGB_LIVE_ADDR is not set")
	}

	client, refusal := pgwiretest.Connect(
		t, address, os.Getenv("PGB_LIVE_USER"), os.Getenv("PGB_LIVE_DB"), os.Getenv("PGB_LIVE_PASSWORD"),
	)
	if refusal != nil {
		t.Fatalf("connecting to %s: %v", address, refusal)
	}

	return client
}

func numbers(t *testing.T, rows [][]*string) []int {
	t.Helper()

	out := make([]int, 0, len(rows))

	for _, row := range rows {
		n, err := strconv.Atoi(*row[0])
		if err != nil {
			t.Fatal(err)
		}

		out = append(out, n)
	}

	return out
}

func TestLive_ResumedAutocommitPortal(t *testing.T) {
	t.Parallel()

	client := live(t)
	client.Send(append(paged(series, page), pgwiretest.Flush())...)

	answer := client.Roundtrip(pgwiretest.Execute("p", page), pgwiretest.Sync())
	got := numbers(t, answer.Rows)

	expect(t, "rows over two pages", len(got), 2*page)
	expect(t, "first and last row", []int{got[0], got[2*page-1]}, []int{1, 2 * page})
	expect(t, "tx after sync", answer.Tx, "I")
	expect(t, "kinds of a plain select afterwards", client.Query("select 1 + 1").Kinds, "TDCZ")
}

func TestLive_PagesInsideATransaction(t *testing.T) {
	t.Parallel()

	client := live(t)
	expect(t, "tx after begin", client.Query("begin").Tx, "T")

	first := client.Roundtrip(append(paged(series, page), pgwiretest.Sync())...)
	second := client.Roundtrip(pgwiretest.Execute("p", page), pgwiretest.Sync())
	third := client.Roundtrip(pgwiretest.Execute("p", 200), pgwiretest.Sync())

	expect(t, "rows of the first page", numbers(t, first.Rows)[page-1], page)
	expect(t, "rows of the second page", numbers(t, second.Rows)[0], page+1)
	expect(t, "rows left for the third", len(third.Rows), 100-2*page)
	expect(t, "tag of the finished portal", string(third.Messages[len(third.Messages)-2].Body), "SELECT 100\x00")

	client.Roundtrip(pgwiretest.ClosePortal('P', "p"), pgwiretest.Sync())
	expect(t, "rows of a select between pages", len(client.Query("select 1").Rows), 1)
	expect(t, "tx after commit", client.Query("commit").Tx, "I")
}

func TestLive_BinaryColumnsAndParameters(t *testing.T) {
	t.Parallel()

	client := live(t)
	sql := "select $1::int4 + 1, 9007199254740993::int8, 1.5::float8, $2::text is null, -123.4500::numeric, " +
		"timestamptz '2000-01-01 00:00:01+00', '{\"a\": 1}'::jsonb"

	answer := client.Roundtrip(
		pgwiretest.Parse("", sql, 23, 25),
		pgwiretest.Bind("", "", [][]byte{[]byte("41"), nil}, nil, []int16{1}),
		pgwiretest.Describe('P', ""),
		pgwiretest.Execute("", 0),
		pgwiretest.Sync(),
	)

	expect(t, "kinds", answer.Kinds, "12TDCZ")

	cells := pgwiretest.Cells(answer.Messages[3].Body)
	expect(t, "int4 from a parameter", int32(binary.BigEndian.Uint32(cells[0])), 42)
	expect(t, "int8", int64(binary.BigEndian.Uint64(cells[1])), int64(9007199254740993))
	expect(t, "float8", math.Float64frombits(binary.BigEndian.Uint64(cells[2])), 1.5)
	expect(t, "null parameter", cells[3], []byte{1})
	expect(t, "numeric", cells[4], []byte{0, 2, 0, 0, 0x40, 0, 0, 4, 0, 123, 0x11, 0x94})
	expect(t, "timestamptz", int64(binary.BigEndian.Uint64(cells[5])), 1_000_000)
	expect(t, "jsonb with its version", string(cells[6]), "\x01"+`{"a": 1}`)
}

func TestLive_EveryRowArrives(t *testing.T) {
	t.Parallel()

	const total = 25_000

	client := live(t)
	got := numbers(t, client.Query("select g from generate_series(1, 25000) g order by g").Rows)

	expect(t, "rows of a long result", len(got), total)

	for i, n := range got {
		if n != i+1 {
			t.Fatalf("row %d holds %d", i+1, n)
		}
	}

	expect(t, "rows of a result of one page", len(client.Query("select g from generate_series(1, 1000) g").Rows), 1000)
	expect(t, "rows past one page", len(client.Query("select g from generate_series(1, 1001) g").Rows), 1001)
}

func TestLive_PreparedStatementsAreDescribed(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		sql     string
		params  []uint32
		columns []uint32
	}{
		{
			name:    "select",
			sql:     "select relname, relpages from pg_class where oid = $1 and relpages > $2 and relname = $3",
			params:  []uint32{26, 23, 19},
			columns: []uint32{19, 23},
		},
		{
			name:    "insert, which is not run",
			sql:     "insert into pg_description (objoid, classoid, objsubid, description) values ($1, $2, $3, $4) returning objsubid, objoid",
			params:  []uint32{26, 26, 23, 25},
			columns: []uint32{23, 26},
		},
		{
			name:    "update with a join, which is not run",
			sql:     "update pg_description d set description = $1 from pg_class c where c.oid = d.objoid and d.objsubid = $2 returning c.relname",
			params:  []uint32{25, 23},
			columns: []uint32{19},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			client := live(t)

			for _, begin := range []string{"select 1", "begin"} {
				client.Query(begin)

				answer := client.Roundtrip(pgwiretest.Parse("s", tt.sql), pgwiretest.Describe('S', "s"), pgwiretest.Sync())
				expect(t, "kinds", answer.Kinds, "1tTZ")

				got := []uint32{}
				for rest := answer.Messages[1].Body[2:]; len(rest) > 0; rest = rest[4:] {
					got = append(got, binary.BigEndian.Uint32(rest))
				}

				types, _ := described(answer.Messages[2].Body)

				expect(t, "parameter types", got, tt.params)
				expect(t, "column types", types, tt.columns)
			}

			expect(t, "transaction after two descriptions", client.Query("rollback").Tx, "I")
		})
	}
}

func TestLive_LiteralAtTheEnd(t *testing.T) {
	t.Parallel()

	client := live(t)
	client.Query("begin")

	answer := client.Query("select relname from pg_catalog.pg_class where relname = 'pg_class'")
	expect(t, "rows inside a transaction", texts(answer.Rows), [][]string{{"pg_class"}})
	expect(t, "tx", client.Query("rollback").Tx, "I")
}

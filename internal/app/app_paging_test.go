package app_test

import (
	"strings"
	"testing"

	"github.com/malinatrash/pgadmin-bridge/v2/internal/adapter/pgwire/pgwiretest"
	"github.com/malinatrash/pgadmin-bridge/v2/internal/config"
)

const page = 10

func paged(sql string, maxRows uint32) [][]byte {
	return [][]byte{
		pgwiretest.Parse("", sql),
		pgwiretest.Bind("p", "", nil, nil, nil),
		pgwiretest.Describe('P', "p"),
		pgwiretest.Execute("p", maxRows),
	}
}

func TestApp_PortalIsSuspendedAndResumed(t *testing.T) {
	t.Parallel()

	client := start(t, nil).connect()

	whole := client.Roundtrip(append(paged("select two", 2), pgwiretest.Sync())...)
	expect(t, "kinds when the page holds everything", whole.Kinds, "12TDDCZ")

	client.Send(append(paged("select two", 1), pgwiretest.Flush())...)
	client.Send(pgwiretest.Execute("p", 1), pgwiretest.Flush())

	pages := client.Roundtrip(pgwiretest.Execute("p", 1), pgwiretest.Sync())
	expect(t, "kinds of three pages of one row", pages.Kinds, "12TDsDsCZ")
	expect(t, "rows over the pages", texts(pages.Rows), [][]string{{"1", "t", "<null>"}, {"2", "f", "x"}})
	expect(t, "tag of the finished portal", string(pages.Messages[7].Body), "SELECT 2\x00")
}

func TestApp_PageOfAutocommitSelectIsLimitedOnTheServer(t *testing.T) {
	t.Parallel()

	s := start(t, nil)
	client := s.connect()
	answer := client.Roundtrip(append(paged("select many", page), pgwiretest.Sync())...)

	expect(t, "kinds", strings.ReplaceAll(answer.Kinds, "D", ""), "12TsZ")
	expect(t, "rows in the page", len(answer.Rows), page)
	expect(t, "statements that read one row past the page", s.started(`) "pgb" limit 11`), 1)
	expect(t, "statements that read the whole table", s.started("select many")-s.started(`"pgb"`), 0)
}

func TestApp_ResumedAutocommitPortalContinuesThroughACursor(t *testing.T) {
	t.Parallel()

	s := start(t, nil)
	client := s.connect()

	client.Send(append(paged("select many", page), pgwiretest.Flush())...)

	answer := client.Roundtrip(pgwiretest.Execute("p", page), pgwiretest.Sync())
	rows := texts(answer.Rows)

	expect(t, "rows over both pages", len(rows), 2*page)
	expect(t, "first row of the second page", rows[page][0], "11")
	expect(t, "last row of the second page", rows[2*page-1][0], "20")
	expect(t, "cursors opened where the first page ended", s.started("MOVE FORWARD 11 IN"), 1)
	expect(t, "transactions the bridge opened and closed", s.started("COMMIT"), 1)
	expect(t, "tx after sync", answer.Tx, "I")
}

func TestApp_PagesInsideATransactionComeFromACursor(t *testing.T) {
	t.Parallel()

	s := start(t, nil)
	client := s.connect()
	client.Query("begin")

	first := client.Roundtrip(append(paged("select many", page), pgwiretest.Sync())...)
	second := client.Roundtrip(pgwiretest.Execute("p", page), pgwiretest.Sync())

	expect(t, "kinds of the first page", strings.ReplaceAll(first.Kinds, "D", ""), "12TsZ")
	expect(t, "tx during paging", second.Tx, "T")
	expect(t, "first row of the second page", texts(second.Rows)[0][0], "11")
	expect(t, "cursors declared", s.started("NO SCROLL CURSOR FOR select many"), 1)
	expect(t, "pages fetched from the cursor", s.started("FETCH FORWARD"), 2)

	client.Roundtrip(pgwiretest.ClosePortal('P', "p"), pgwiretest.Sync())
	client.Query("select two")
	expect(t, "cursors closed before the next statement", s.started(`CLOSE "pgb_1"; `), 1)
	expect(t, "tx after commit", client.Query("commit").Tx, "I")
}

func TestApp_RowCap(t *testing.T) {
	t.Parallel()

	s := start(t, func(file *config.File) { file.RowCap = 1200 })
	client := s.connect()

	huge := client.Query("select many")
	expect(t, "rows before the cap", len(huge.Rows), 1200)
	expect(t, "sqlstate at the cap", huge.Failure["C"], "54000")
	expect(t, "statements bounded on the server", s.started(`) "pgb" limit 1201`), 1)
	expect(t, "rows of a small result", len(client.Query("select two").Rows), 2)

	missing := client.Query("select * from nope")
	expect(t, "sqlstate of a wrapped failure", missing.Failure["C"], "42P01")
	expect(t, "position in the client's own text", missing.Failure["P"], "15")

	client.Query("begin")

	inTx := client.Query("select * from nope")
	expect(t, "sqlstate of a failure inside a transaction", inTx.Failure["C"], "42P01")
	expect(t, "position inside a transaction", inTx.Failure["P"], "15")
	expect(t, "tx after the failure", client.Query("rollback").Tx, "I")
	expect(t, "statements for the failed select, retried only outside the transaction", s.started("from nope"), 3)

	expect(t, "kinds of an update", client.Query("update t set x = 1").Kinds, "CZ")
	expect(t, "updates sent as they are", s.started("update t set x = 1")-s.started(`"pgb"`+"\nupdate"), 1)
}

func TestApp_LiteralAtTheEndIsKept(t *testing.T) {
	t.Parallel()

	s := start(t, func(file *config.File) { file.RowCap = 1200 })
	client := s.connect()
	sql := "select two where status = 'paid'"

	expect(t, "kinds outside a transaction", client.Query(sql).Kinds, "TDDCZ")
	client.Query("begin")
	expect(t, "kinds inside a transaction", client.Query(sql).Kinds, "TDDCZ")
	expect(t, "statements that kept the literal and the limit", s.started(sql+"\n) \"pgb\" limit 1201"), 2)
}

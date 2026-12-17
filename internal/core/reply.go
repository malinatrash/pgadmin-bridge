package core

import (
	"context"
	"fmt"
	"iter"
	"slices"
	"strings"

	"github.com/malinatrash/pgadmin-bridge/v2/internal/port"
)

const (
	cursorChunk  = 1000
	rowCapCode   = "54000"
	wrapPrefix   = "select * from (\n"
	wrapAlias    = "\n) \"pgb\" limit "
	viaRemote    = ""
	viaLocal     = " (local)"
	viaCached    = " (cached)"
	viaSkipped   = " (unchanged)"
	viaPartial   = " (first rows)"
	wordSelect   = "SELECT"
	cursorPrefix = "pgb_"
)

type paging uint8

const (
	pagingUnknown paging = iota
	pagingNone
	pagingLimited
	pagingCursor
)

// Query is one statement as a client sent it; MaxRows above zero means the client reads in pages.
type Query struct {
	SQL     string
	MaxRows int
}

// Reply is the answer to one statement; its rows are taken once, in one or several pieces.
type Reply struct {
	Columns   []port.Column
	IsRowset  bool
	Notices   string
	session   *Session
	stmt      statement
	next      func() (port.Row, error, bool)
	stop      func()
	finish    func(tag string)
	fail      func(err error)
	held      port.Row
	status    string
	tag       string
	cursor    string
	paging    paging
	limit     int
	piece     int
	count     int
	rowCap    int
	hasHeld   bool
	hasFailed bool
	isDone    bool
	isClosed  bool
}

// Take yields up to n rows, or all of them when n is zero.
func (r *Reply) Take(ctx context.Context, n int) iter.Seq2[port.Row, error] {
	return func(yield func(port.Row, error) bool) {
		for taken := 0; !r.isDone && (n == 0 || taken < n); taken++ {
			row, ok, err := r.pull(ctx, max(n-taken, 0))
			if err != nil {
				r.hasFailed = true
				r.fail(err)
				yield(nil, err)

				return
			}

			if !ok {
				r.complete()

				return
			}

			if !yield(row, nil) {
				return
			}
		}

		if n > 0 {
			r.lookAhead()
		}
	}
}

// IsDone reports whether every row has been taken.
func (r *Reply) IsDone() bool {
	return r.isDone
}

// Tag returns the command tag once the reply is done.
func (r *Reply) Tag() string {
	return r.tag
}

// Close ends the reply early or late; it is safe to call twice.
func (r *Reply) Close() {
	if r.isClosed {
		return
	}

	r.isClosed = true
	r.stop()

	if !r.isDone && !r.hasFailed {
		r.finish(fmt.Sprintf("%s %d%s", wordSelect, r.count, viaPartial))
	}

	if r.session != nil {
		r.session.release(r)
	}
}

// pull returns the next row, asking the server for another piece when a page ran out.
func (r *Reply) pull(ctx context.Context, want int) (row port.Row, ok bool, err error) {
	if r.hasHeld {
		row, r.held, r.hasHeld = r.held, nil, false
	} else if row, ok, err = r.draw(ctx, want); err != nil || !ok {
		return nil, false, err
	}

	if r.rowCap > 0 && r.count >= r.rowCap {
		return nil, false, rowCapError(r.rowCap)
	}

	r.count++

	return row, true, nil
}

// draw takes a row from the current piece, or from the next one when the server has more.
func (r *Reply) draw(ctx context.Context, want int) (row port.Row, ok bool, err error) {
	row, err, ok = r.next()
	if !ok && r.piece == r.limit && r.paging != pagingNone {
		if err := r.session.refill(ctx, r, want); err != nil {
			return nil, false, err
		}

		row, err, ok = r.next()
	}

	if err != nil || !ok {
		return nil, false, err
	}

	r.piece++

	return row, true, nil
}

// lookAhead finds out whether a page was the last one without asking the server again.
func (r *Reply) lookAhead() {
	if r.isDone || r.hasHeld {
		return
	}

	row, err, ok := r.next()
	if ok && err == nil {
		r.held, r.hasHeld = row, true
		r.piece++

		return
	}

	canHaveMore := r.paging != pagingNone && r.piece == r.limit
	if !ok && !canHaveMore {
		r.complete()
	}
}

func (r *Reply) complete() {
	if r.isDone {
		return
	}

	r.isDone = true
	r.tag = tagOf(r.status, r.count)

	if r.paging != pagingNone {
		r.tag = fmt.Sprintf("%s %d", wordSelect, r.count)
	}

	r.finish(r.tag)
}

// feed points the reply at a new piece of rows from the server.
func (r *Reply) feed(result *port.Result, limit int) {
	r.stop()
	r.next, r.stop = iter.Pull2(result.Rows)
	r.status, r.limit, r.piece = result.Status, limit, 0
}

func newReply(result *port.Result, finish func(tag string)) *Reply {
	reply := &Reply{
		Columns:  result.Columns,
		IsRowset: result.IsRowset,
		Notices:  result.Notices,
		status:   result.Status,
		paging:   pagingNone,
		finish:   finish,
		fail:     func(error) {},
	}
	reply.next, reply.stop = iter.Pull2(result.Rows)

	return reply
}

func tableReply(answer table, finish func(tag string)) *Reply {
	rows := func(yield func(port.Row, error) bool) {
		for _, row := range answer.Rows {
			if !yield(row, nil) {
				return
			}
		}
	}

	return newReply(&port.Result{
		Columns:  answer.Columns,
		IsRowset: answer.IsRowset,
		Rows:     rows,
		Status:   answer.Status,
	}, finish)
}

// tagOf returns the last line of the server's status, or a row count when it sent rows.
func tagOf(status string, count int) string {
	lines := strings.Split(strings.TrimSpace(status), "\n")
	if last := strings.TrimSpace(lines[len(lines)-1]); last != "" {
		return last
	}

	return fmt.Sprintf("%s %d", wordSelect, count)
}

func rowCapError(rowCap int) *port.PgError {
	return &port.PgError{
		Severity: "ERROR",
		Code:     rowCapCode,
		Message:  fmt.Sprintf("result has more than %d rows, the row cap that protects pgAdmin's memory", rowCap),
		Hint:     "Add LIMIT to the query, or raise the row cap in the bridge's web UI under Settings.",
	}
}

// plan is how a statement is sent to the server.
type plan struct {
	sql         string
	cursor      string
	paging      paging
	limit       int
	rowCap      int
	offset      int
	isRewritten bool
}

func plainPlan(stmt statement) plan {
	return plan{sql: stmt.sql, paging: pagingNone}
}

// wrapPlan reads a query through a subquery so the server never returns more than limit rows.
func wrapPlan(stmt statement, limit int, mode paging) plan {
	return plan{
		sql:         fmt.Sprintf("%s%s%s%d", wrapPrefix, stmt.body, wrapAlias, limit),
		paging:      mode,
		limit:       limit,
		offset:      len(wrapPrefix),
		isRewritten: true,
	}
}

// cursorPlan reads a query through a cursor, starting after skip rows.
func cursorPlan(stmt statement, name string, skip, fetch int, isOwnTx bool) plan {
	steps := []string{fmt.Sprintf("DECLARE %q NO SCROLL CURSOR FOR ", name)}
	if isOwnTx {
		steps = slices.Insert(steps, 0, "BEGIN; ")
	}

	prefix := strings.Join(steps, "")
	tail := fmt.Sprintf("; FETCH FORWARD %d FROM %q", fetch, name)

	if skip > 0 {
		tail = fmt.Sprintf("; MOVE FORWARD %d IN %q", skip, name) + tail
	}

	return plan{
		sql:         prefix + stmt.body + tail,
		cursor:      name,
		paging:      pagingCursor,
		limit:       fetch,
		offset:      len(prefix),
		isRewritten: true,
	}
}

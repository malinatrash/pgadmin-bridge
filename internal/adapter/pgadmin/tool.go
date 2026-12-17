package pgadmin

import (
	"context"
	"crypto/rand"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"iter"
	"math/big"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/malinatrash/pgadmin-bridge/v2/internal/port"
)

const (
	pollFloor   = 20 * time.Millisecond
	pollQuick   = 500 * time.Millisecond
	pollSteady  = time.Second
	pollPatient = 2 * time.Second
	quickUntil  = 10 * time.Second
	steadyUntil = time.Minute
	toolIDFloor = 1_000_000
	toolIDSpan  = 9_000_000
	txActive    = 2
	txFailed    = 3
	windowSize  = 10_000
	stateBusy   = "Busy"
	stateCancel = "Cancel"
	stateOK     = "Success"
)

// answer is what pgAdmin returns about a statement, whole or in pieces.
type answer struct {
	Status  string         `json:"status"`
	Result  jsontext.Value `json:"result"`
	HasMore bool           `json:"has_more_rows"`
	Columns []columnInfo   `json:"colinfo"`
	Notices string         `json:"additional_messages"`
	Tx      int            `json:"transaction_status"`
	Total   int            `json:"rows_affected"`
	Paging  *pagination    `json:"pagination"`
}

// pagination is sent by pgAdmin 8.13 and later, which hands a result out in windows of row numbers.
type pagination struct {
	NextPage int `json:"next_page"`
}

// position is how much of a result has been read, and how to ask for the rest.
type position struct {
	read       int
	total      int
	hasMore    bool
	isWindowed bool
}

type started struct {
	Status *bool          `json:"status"`
	Result jsontext.Value `json:"result"`
}

type fetched struct {
	rows    [][]jsontext.Value
	at      position
	hasMore bool
	err     error
}

// tool is one Query Tool, which is one PostgreSQL backend.
type tool struct {
	client   *Client
	node     node
	database string
	lane     *lane
	id       atomic.Int64
	tx       atomic.Uint32
	expect   atomic.Int64
}

var _ port.Backend = (*tool)(nil)

// open connects the server on a login when needed and starts a Query Tool on the database.
func (c *Client) open(ctx context.Context, n node, name string) (*tool, error) {
	id, err := rand.Int(rand.Reader, big.NewInt(toolIDSpan))
	if err != nil {
		return nil, fmt.Errorf("choosing a query tool id: %w", err)
	}

	t := &tool{client: c, node: n, database: cmpOr(name, n.Database), lane: c.reserve()}
	t.id.Store(id.Int64() + toolIDFloor)

	wasConnected := t.lane.isConnected(n.ID)

	err = t.initialize(ctx)
	if err != nil && wasConnected {
		t.lane.setConnected(n.ID, false)
		c.forgetDatabases(n.ID)

		err = t.initialize(ctx)
	}

	if err == nil && c.needsAutocommit() {
		err = t.Autocommit(ctx)
	}

	if err != nil {
		t.lane.setConnected(n.ID, false)
		t.forget()

		return nil, err
	}

	return t, nil
}

func (t *tool) initialize(ctx context.Context) error {
	group, server := t.node.Group, t.node.ID

	if !t.lane.isConnected(server) {
		path := fmt.Sprintf("/browser/server/connect/%d/%d", group, server)
		if _, err := t.post(ctx, path, map[string]any{}, port.PriorityInteractive); err != nil {
			return err
		}

		t.lane.setConnected(server, true)
	}

	path := fmt.Sprintf("/sqleditor/initialize/sqleditor/%d/%d/%d", t.id.Load(), group, server)

	if t.database != t.node.Database {
		id, err := t.client.databaseID(ctx, t.lane, t.node, t.database)
		if err != nil {
			return err
		}

		path += fmt.Sprintf("/%d", id)
	}

	// pgAdmin 9 lets these override what the person ticked for themselves in its preferences
	options := map[string]any{
		"dbname":        t.database,
		"auto_commit":   true,
		"auto_rollback": false,
		"server_cursor": false,
	}

	if _, err := t.post(ctx, path, options, port.PriorityInteractive); err != nil {
		return err
	}

	return t.refuseServerCursor(ctx)
}

// refuseServerCursor undoes a preference of pgAdmin 9 under which a Query Tool runs nothing but a lone SELECT.
func (t *tool) refuseServerCursor(ctx context.Context) error {
	if t.client.cursorSwitchSupport() == supportNo {
		return nil
	}

	_, err := t.post(ctx, fmt.Sprintf("/sqleditor/server_cursor/%d", t.id.Load()), false, port.PriorityInteractive)
	if _, isMissing := errors.AsType[*port.PgError](err); isMissing {
		t.client.setCursorSwitch(supportNo)

		return nil
	}

	return err
}

// String names the tool in the log.
func (t *tool) String() string {
	return fmt.Sprintf("tid %d on %s", t.id.Load(), t.lane)
}

// Scope tells which database the tool is on.
func (t *tool) Scope() port.Scope {
	return port.Scope{Instance: t.client.name, Server: int(t.node.ID), Database: t.database}
}

// Tx returns the transaction state after the last statement.
func (t *tool) Tx() port.TxStatus {
	switch t.tx.Load() {
	case txActive:
		return port.TxActive
	case txFailed:
		return port.TxFailed
	default:
		return port.TxIdle
	}
}

// Run starts a statement and polls until pgAdmin has its result.
func (t *tool) Run(ctx context.Context, sql string, priority port.Priority) (*port.Result, error) {
	id := t.id.Load()
	if id == 0 {
		return nil, lost(true, "the query tool is closed")
	}

	begun := time.Now()
	body := map[string]any{"sql": sql, "explain_plan": nil}

	reply, err := t.lane.do(ctx, call{
		method:   http.MethodPost,
		path:     fmt.Sprintf("/sqleditor/query_tool/start/%d", id),
		body:     body,
		priority: priority,
		isSafe:   true,
	})
	if err != nil {
		return nil, t.gone(err)
	}

	var launch started
	if json.Unmarshal(reply.Data, &launch, lenient) == nil && launch.Status != nil && !*launch.Status {
		return nil, t.gone(lost(true, "pgAdmin did not start the query: %s", statusOf(launch.Result)))
	}

	done, err := t.await(ctx, id, priority, begun)
	if err != nil {
		return nil, t.gone(err)
	}

	return t.result(ctx, done, priority)
}

// await polls for the result, rarely enough not to bother pgAdmin and often enough not to keep the client waiting.
func (t *tool) await(ctx context.Context, id int64, priority port.Priority, begun time.Time) (*answer, error) {
	timer := time.NewTimer(0)
	defer timer.Stop()

	path := fmt.Sprintf("/sqleditor/poll/%d", id)

	for delay := time.Duration(0); ; delay = nextDelay(delay, time.Duration(t.expect.Load()), time.Since(begun)) {
		timer.Reset(delay)

		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("waiting for the statement: %w", ctx.Err())
		case <-timer.C:
		}

		reply, err := t.lane.do(ctx, call{method: http.MethodGet, path: path, priority: priority})
		if err != nil {
			t.adoptTx(reply)

			return nil, err
		}

		var polled answer
		if err := json.Unmarshal(reply.Data, &polled, lenient); err != nil {
			return nil, lost(false, "pgAdmin sent a result the bridge cannot read: %v", err)
		}

		if polled.Status != stateBusy {
			t.learn(time.Since(begun))

			return &polled, nil
		}
	}
}

func (t *tool) result(ctx context.Context, done *answer, priority port.Priority) (*port.Result, error) {
	t.setTx(done.Tx)

	if done.Status == stateCancel {
		return nil, canceled()
	}

	if done.Status != stateOK {
		return nil, t.gone(lost(false, "pgAdmin: %s: %s", done.Status, statusOf(done.Result)))
	}

	return &port.Result{
		Columns:  columnsOf(done.Columns),
		IsRowset: done.Columns != nil,
		Rows:     t.rows(ctx, done, priority),
		Status:   statusOf(done.Result),
		Notices:  done.Notices,
	}, nil
}

// rows yields the first rows and asks for the rest while they are being sent to the client.
func (t *tool) rows(ctx context.Context, done *answer, priority port.Priority) iter.Seq2[port.Row, error] {
	return func(yield func(port.Row, error) bool) {
		batch := rowsOf(done.Result)
		at := positionOf(done, len(batch))

		for {
			var next chan fetched
			if at.hasMore {
				next = make(chan fetched, 1)
				go func() { next <- t.fetch(ctx, at, priority) }()
			}

			for _, raw := range batch {
				if !yield(rowOf(raw)) {
					return
				}
			}

			if next == nil {
				return
			}

			more := <-next
			if more.err != nil {
				yield(nil, t.gone(more.err))

				return
			}

			batch, at = more.rows, more.at
		}
	}
}

// positionOf tells from the first answer how the rest of the result is to be read.
func positionOf(done *answer, read int) position {
	at := position{read: read, total: done.Total, hasMore: done.HasMore, isWindowed: done.Paging != nil}
	if at.isWindowed && done.Columns != nil {
		at.hasMore = done.Paging.NextPage == 1 || read < done.Total
	}

	return at
}

// fetch reads the next part of the result the way this pgAdmin hands it out.
func (t *tool) fetch(ctx context.Context, at position, priority port.Priority) fetched {
	if at.isWindowed {
		return t.fetchWindow(ctx, at, priority)
	}

	part := t.fetchRest(ctx, priority)
	part.at = position{read: at.read + len(part.rows), hasMore: len(part.rows) > 0 && part.hasMore}

	return part
}

// fetchWindow reads rows by number; asking past the end is an error in pgAdmin, and so is getting none here.
func (t *tool) fetchWindow(ctx context.Context, at position, priority port.Priority) fetched {
	first, last := at.read+1, at.read+windowSize
	if at.total > at.read {
		last = min(last, at.total)
	}

	path := fmt.Sprintf("/sqleditor/fetch_window/%d/%d/%d", t.id.Load(), first, last)

	reply, err := t.lane.do(ctx, call{method: http.MethodGet, path: path, priority: priority})
	if err != nil {
		return fetched{err: err}
	}

	window := dataOf(reply)

	rows := rowsOf(window.Result)
	if len(rows) == 0 {
		return fetched{err: lost(false, "pgAdmin returned no rows from %d on; the result is incomplete", first)}
	}

	at.read += len(rows)
	at.hasMore = at.read < at.total || (window.Paging != nil && window.Paging.NextPage == 1)

	return fetched{rows: rows, at: at}
}

// fetchRest reads what is left of the result in one call where pgAdmin can, a page at a time otherwise.
func (t *tool) fetchRest(ctx context.Context, priority port.Priority) fetched {
	path := fmt.Sprintf("/sqleditor/fetch/%d", t.id.Load())
	known := t.client.fetchAllSupport()

	if known != supportNo {
		reply, err := t.lane.do(ctx, call{method: http.MethodGet, path: path + "/1", priority: priority})
		if err == nil {
			t.client.setFetchAll(supportYes)

			return fetched{rows: rowsOf(dataOf(reply).Result)}
		}

		if _, isLost := errors.AsType[*port.LostError](err); isLost || known == supportYes {
			return fetched{err: err}
		}

		t.client.setFetchAll(supportNo)
	}

	reply, err := t.lane.do(ctx, call{method: http.MethodGet, path: path, priority: priority})
	if err != nil {
		return fetched{err: err}
	}

	page := dataOf(reply)

	return fetched{rows: rowsOf(page.Result), hasMore: page.HasMore}
}

// Autocommit makes pgAdmin commit every statement on its own, which is what a PostgreSQL client expects.
func (t *tool) Autocommit(ctx context.Context) error {
	t.client.rememberAutocommit()

	id := t.id.Load()
	if _, err := t.post(ctx, fmt.Sprintf("/sqleditor/auto_commit/%d", id), true, port.PriorityInteractive); err != nil {
		return err
	}

	_, err := t.post(ctx, fmt.Sprintf("/sqleditor/auto_rollback/%d", id), false, port.PriorityInteractive)

	return err
}

// Cancel asks pgAdmin to cancel the running statement.
func (t *tool) Cancel(ctx context.Context) {
	if id := t.id.Load(); id != 0 {
		path := fmt.Sprintf("/sqleditor/cancel/%d", id)
		// a cancel that fails leaves the statement running, which the client sees anyway
		_, _ = t.lane.do(ctx, call{method: http.MethodPost, path: path, priority: port.PriorityInteractive})
	}
}

// Close closes the Query Tool and gives its backend back.
func (t *tool) Close(ctx context.Context) {
	id := t.forget()
	if id == 0 {
		return
	}

	path := fmt.Sprintf("/sqleditor/close/%d", id)
	// nothing to do about a tool pgAdmin refuses to close: its session expires on its own
	_, _ = t.lane.do(ctx, call{method: http.MethodDelete, path: path, priority: port.PriorityInteractive})
}

func (t *tool) post(ctx context.Context, path string, body any, priority port.Priority) (*envelope, error) {
	return t.lane.do(ctx, call{method: http.MethodPost, path: path, body: body, priority: priority})
}

// forget drops the tool without telling pgAdmin and returns the id it had.
func (t *tool) forget() int64 {
	id := t.id.Swap(0)
	if id != 0 {
		t.client.release(t.lane)
	}

	return id
}

// gone forgets a tool that pgAdmin has lost and passes the error on.
func (t *tool) gone(err error) error {
	if _, isLost := errors.AsType[*port.LostError](err); isLost {
		t.forget()
	}

	return err
}

func (t *tool) adoptTx(reply *envelope) {
	if reply == nil {
		return
	}

	t.setTx(dataOf(reply).Tx)
}

func (t *tool) setTx(status int) {
	if status == txActive || status == txFailed {
		t.tx.Store(uint32(status))

		return
	}

	t.tx.Store(0)
}

// learn keeps a moving average of how long this tool's statements take.
func (t *tool) learn(took time.Duration) {
	expected := time.Duration(t.expect.Load())
	if expected == 0 {
		t.expect.Store(int64(took))

		return
	}

	t.expect.Store(int64(expected*7/10 + took*3/10))
}

func dataOf(reply *envelope) answer {
	var data answer
	if len(reply.Data) == 0 || reply.Data[0] != '{' {
		return data
	}

	// a body the bridge cannot read is the same as an empty one here
	_ = json.Unmarshal(reply.Data, &data, lenient)

	return data
}

// nextDelay grows the pause between polls with the age of the statement.
func nextDelay(delay, expected, elapsed time.Duration) time.Duration {
	ceiling := pollPatient

	switch {
	case elapsed < quickUntil:
		ceiling = pollQuick
	case elapsed < steadyUntil:
		ceiling = pollSteady
	}

	return min(max(2*delay, pollFloor, expected/4), ceiling, elapsed)
}

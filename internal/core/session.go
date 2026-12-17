package core

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/malinatrash/pgadmin-bridge/v2/internal/event"
	"github.com/malinatrash/pgadmin-bridge/v2/internal/port"
)

const (
	probeFixed    = 2
	describePoint = `"pgb_describe"`
	rejectedBy    = "42"
	unsupport     = "0A"
)

var parameterNames = []string{
	"server_version",
	"server_encoding",
	"DateStyle",
	"TimeZone",
	"integer_datetimes",
	"standard_conforming_strings",
}

// Login is what a client presented when it connected.
type Login struct {
	Target      port.Target
	Password    string
	Application string
	Client      string
	Hangup      func()
}

// Key identifies a session for cancel requests and for the web UI.
type Key struct {
	PID    int32
	Secret int32
}

// String renders the key the way the web UI shows it.
func (k Key) String() string {
	return fmt.Sprintf("%d:%d", k.PID, k.Secret)
}

type gauge struct {
	application atomic.Pointer[string]
	backend     atomic.Pointer[port.Backend]
	queries     atomic.Int64
	lastActive  atomic.Int64
}

// Session is one client connection and the backend it drives while it is not idle.
type Session struct {
	bridge  *Bridge
	log     *slog.Logger
	key     Key
	name    string
	client  string
	hangup  func()
	target  port.Target
	started time.Time
	gauge   gauge

	mu                sync.Mutex
	backend           port.Backend
	scope             port.Scope
	sets              []string
	facts             facts
	params            map[string]string
	version           string
	active            int
	lastActive        time.Time
	incrementalMark   time.Time
	cursors           int
	pendingClose      []string
	ownsTx            bool
	hasHiddenSettings bool
}

// Key returns the cancel key of the session.
func (s *Session) Key() Key {
	return s.key
}

// Params returns the settings a client is told about at connect.
func (s *Session) Params() map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()

	params := make(map[string]string, len(s.params)+1)
	maps.Copy(params, s.params)

	params[encodingKey] = encodingUTF8

	return params
}

// Tx returns the transaction state a client is told after each statement.
func (s *Session) Tx() port.TxStatus {
	if current := s.gauge.backend.Load(); current != nil {
		return (*current).Tx()
	}

	return port.TxIdle
}

// Execute answers one statement: from what the bridge knows, or by running it on the backend.
func (s *Session) Execute(ctx context.Context, query Query) (*Reply, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	started := time.Now()
	stmt := analyze(query.SQL)

	s.gauge.queries.Add(1)

	reply, err := s.answer(ctx, stmt, query.MaxRows, started)
	if err != nil {
		return nil, s.failed(stmt, err, started)
	}

	reply.session, reply.stmt = s, stmt
	reply.fail = func(err error) { _ = s.failed(stmt, err, started) }
	s.active++

	return reply, nil
}

// Describe tells which columns a query returns, by running it for no rows; false when that cannot be known.
func (s *Session) Describe(ctx context.Context, sql string) ([]port.Column, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	stmt := analyze(sql)
	if !stmt.isWrappable() || s.Tx() == port.TxFailed {
		return nil, false
	}

	probe := wrapPlan(stmt, 0, pagingNone).sql
	if s.Tx() == port.TxActive {
		return s.describeInTx(ctx, probe)
	}

	answer, err := s.buffered(ctx, probe, port.PriorityInteractive)

	return answer.Columns, err == nil && answer.IsRowset
}

// describeInTx keeps a query that cannot be described from aborting the client's transaction.
func (s *Session) describeInTx(ctx context.Context, probe string) ([]port.Column, bool) {
	answer, err := s.buffered(ctx, "SAVEPOINT "+describePoint+"; "+probe, port.PriorityInteractive)
	if err != nil {
		// when even this fails the transaction is lost, which the client learns from its next statement
		_, _ = s.buffered(ctx, "ROLLBACK TO SAVEPOINT "+describePoint, port.PriorityInteractive)

		return nil, false
	}

	_, err = s.buffered(ctx, "RELEASE SAVEPOINT "+describePoint, port.PriorityInteractive)

	return answer.Columns, err == nil && answer.IsRowset
}

// Sync ends what the bridge opened on its own to page through a result.
func (s *Session) Sync(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.ownsTx {
		return nil
	}

	s.ownsTx = false

	_, err := s.buffered(ctx, "COMMIT", port.PriorityInteractive)

	return err
}

// Close releases the backend when the client goes away.
func (s *Session) Close(ctx context.Context) {
	s.bridge.forget(s)

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.backend != nil {
		s.detach(ctx, "client disconnected")
	}
}

func (s *Session) answer(ctx context.Context, stmt statement, maxRows int, started time.Time) (*Reply, error) {
	if s.Tx() != port.TxIdle {
		return s.remote(ctx, stmt, maxRows, started)
	}

	if answer, ok, err := s.local(ctx, stmt); ok || err != nil {
		return tableReply(answer, s.finisher(stmt, started, viaLocal)), err
	}

	if answer, via, ok, err := s.cached(ctx, stmt); ok || err != nil {
		return tableReply(answer, s.finisher(stmt, started, via)), err
	}

	return s.remote(ctx, stmt, maxRows, started)
}

// cached answers a catalog query from memory when the schema is known not to have changed.
func (s *Session) cached(ctx context.Context, stmt statement) (answer table, via string, ok bool, err error) {
	settings := s.bridge.Settings()
	if settings.Cache <= 0 || s.hasHiddenSettings || !stmt.isCatalogRead() {
		return table{}, "", false, nil
	}

	if shape, bound, isIncremental := ageBound(stmt.sql); isIncremental {
		if !settings.CanSkipUnchanged {
			return table{}, "", false, nil
		}

		answer, via, err = s.incremental(ctx, stmt, shape, bound)

		return answer, via, true, err
	}

	known, isChecked, err := s.schema(ctx, time.Now().Add(-validateEvery))
	if err != nil {
		return table{}, "", false, err
	}

	mark := ""
	if isChecked {
		mark = known.Mark
	}

	via = viaCached
	key := cacheKey{Scope: s.scope, Sets: strings.Join(s.sets, "\n"), SQL: stmt.sql}
	answer, err = s.bridge.catalog.do(key, mark, settings.Cache, func() (table, error) {
		via = viaRemote

		return s.buffered(ctx, stmt.sql, port.PriorityBackground)
	})

	return answer, via, true, err
}

// remote runs the statement on the backend, bounded by what the client and the row cap allow.
func (s *Session) remote(ctx context.Context, stmt statement, maxRows int, started time.Time) (*Reply, error) {
	chosen := s.plan(stmt, maxRows)

	wasIdle := s.Tx() == port.TxIdle

	result, err := s.run(ctx, chosen.sql, priorityOf(stmt))
	if chosen.isRewritten && wasIdle && isRejected(err) {
		chosen = plainPlan(stmt)
		result, err = s.run(ctx, chosen.sql, priorityOf(stmt))
	}

	if err != nil {
		return nil, shifted(err, chosen.offset, len(stmt.body))
	}

	s.absorb(stmt, result)

	reply := newReply(result, s.finisher(stmt, started, viaRemote))
	reply.paging, reply.limit, reply.cursor = chosen.paging, chosen.limit, chosen.cursor
	reply.rowCap = chosen.rowCap

	return reply, nil
}

// plan decides how much of the result the server may return at once.
func (s *Session) plan(stmt statement, maxRows int) plan {
	rowCap := s.bridge.Settings().RowCap
	isPaged := maxRows > 0 && (rowCap == 0 || maxRows <= rowCap)

	var chosen plan

	switch {
	case !stmt.isWrappable():
		chosen = plainPlan(stmt)
	case isPaged && s.Tx() == port.TxActive:
		chosen = cursorPlan(stmt, s.nextCursor(), 0, maxRows+1, false)
	case isPaged:
		chosen = wrapPlan(stmt, maxRows+1, pagingLimited)
	case rowCap > 0:
		chosen = wrapPlan(stmt, rowCap+1, pagingNone)
	default:
		chosen = plainPlan(stmt)
	}

	if chosen.isRewritten {
		chosen.rowCap = rowCap
	}

	return s.withPendingClose(stmt, chosen)
}

// withPendingClose closes cursors of finished pages in front of the next statement of the same transaction.
func (s *Session) withPendingClose(stmt statement, chosen plan) plan {
	pending := s.pendingClose
	s.pendingClose = []string{}

	if len(pending) == 0 || stmt.kind == kindTx || s.Tx() != port.TxActive {
		return chosen
	}

	var prefix strings.Builder
	for _, name := range pending {
		fmt.Fprintf(&prefix, "CLOSE %q; ", name)
	}

	chosen.sql = prefix.String() + chosen.sql
	chosen.offset += prefix.Len()
	chosen.isRewritten = true

	return chosen
}

// refill asks the server for the next page of a reply that the client keeps reading.
func (s *Session) refill(ctx context.Context, reply *Reply, want int) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	fetch := want + 1
	if want <= 0 {
		fetch = cursorChunk
	}

	sql := fmt.Sprintf("FETCH FORWARD %d FROM %q", fetch, reply.cursor)

	if reply.paging == pagingLimited {
		isOwnTx := s.Tx() == port.TxIdle
		chosen := cursorPlan(reply.stmt, s.nextCursor(), reply.count, fetch, isOwnTx)
		sql, reply.cursor, reply.paging = chosen.sql, chosen.cursor, pagingCursor
		s.ownsTx = s.ownsTx || isOwnTx
	}

	result, err := s.run(ctx, sql, port.PriorityInteractive)
	if err != nil {
		return err
	}

	reply.feed(result, fetch)

	return nil
}

// release is called when a reply is closed.
func (s *Session) release(reply *Reply) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.active--
	s.touch()

	isOpenCursor := reply.paging == pagingCursor && !reply.isDone
	if isOpenCursor && !s.ownsTx {
		s.pendingClose = append(s.pendingClose, reply.cursor)
	}
}

// absorb keeps the session's picture of itself and of the schema in step with what just ran.
func (s *Session) absorb(stmt statement, result *port.Result) {
	isSet := strings.HasSuffix(strings.TrimSpace(result.Status), statusSet) && !transientSet.MatchString(stmt.sql)

	switch {
	case discardAll.MatchString(stmt.skeleton):
		s.sets = []string{}
	case stmt.hidesSettings() || (isSet && s.Tx() != port.TxIdle):
		s.hasHiddenSettings = true
	case isSet:
		variable := setVariable(stmt.sql)
		s.sets = slices.DeleteFunc(s.sets, func(set string) bool { return setVariable(set) == variable })
		s.sets = append(s.sets, stmt.sql)
	}

	if stmt.changesSession() {
		s.facts.isValid = false
	}

	if stmt.changesCatalog() {
		s.bridge.catalog.expire(s.scope)
	}

	if stmt.readsTxid() {
		s.incrementalMark = time.Now()
	}
}

// run sends SQL to the backend, opening one first when the session has none.
func (s *Session) run(ctx context.Context, sql string, priority port.Priority) (*port.Result, error) {
	if s.backend == nil {
		if err := s.attach(ctx); err != nil {
			return nil, err
		}
	}

	s.touch()

	wasIdle := s.backend.Tx() == port.TxIdle
	result, err := s.backend.Run(ctx, sql, priority)

	lost, isLost := errors.AsType[*port.LostError](err)
	if !isLost || !lost.IsSafe || !wasIdle {
		return result, err
	}

	s.note(event.MarkReleased, s.name+": backend vanished before the statement ran, re-attaching")
	s.drop(ctx)

	if err := s.attach(ctx); err != nil {
		return nil, err
	}

	return s.backend.Run(ctx, sql, priority)
}

// buffered runs SQL and keeps every row.
func (s *Session) buffered(ctx context.Context, sql string, priority port.Priority) (table, error) {
	result, err := s.run(ctx, sql, priority)
	if err != nil {
		return table{}, err
	}

	return collect(result)
}

func collect(result *port.Result) (table, error) {
	answer := table{Columns: result.Columns, IsRowset: result.IsRowset, Rows: []port.Row{}, Status: result.Status}

	for row, err := range result.Rows {
		if err != nil {
			return table{}, err
		}

		answer.Rows = append(answer.Rows, row)
	}

	return answer, nil
}

// attach opens a backend and brings it to the state the session had.
func (s *Session) attach(ctx context.Context) error {
	backend, err := s.bridge.gateway.Open(ctx, s.target)
	if err != nil {
		return fmt.Errorf("opening a backend: %w", err)
	}

	s.backend, s.scope, s.hasHiddenSettings = backend, backend.Scope(), false
	s.gauge.backend.Store(&backend)

	if err := s.introduce(ctx); err != nil {
		s.drop(ctx)

		return err
	}

	return nil
}

// introduce replays the session's settings and reads who and where it is.
func (s *Session) introduce(ctx context.Context) error {
	row, err := s.probe(ctx)
	if err != nil {
		return err
	}

	if s.backend.Tx() != port.TxIdle {
		s.note(event.MarkReleased, s.name+": pgAdmin autocommit is off, enabling it")

		if err := s.backend.Autocommit(ctx); err != nil {
			return fmt.Errorf("enabling autocommit: %w", err)
		}

		if _, err := s.backend.Run(ctx, "ROLLBACK", port.PriorityInteractive); err != nil {
			return fmt.Errorf("leaving the transaction pgAdmin opened: %w", err)
		}

		if row, err = s.probe(ctx); err != nil {
			return err
		}
	}

	return s.adopt(row)
}

func (s *Session) probe(ctx context.Context) (port.Row, error) {
	prefix := append(s.bridge.Settings().setup(), s.sets...)
	hasMark := !s.bridge.catalog.view(s.scope).IsUnsupported

	answer, err := s.ask(ctx, probeSQL(prefix, hasMark))
	if _, isRefused := errors.AsType[*port.PgError](err); isRefused && hasMark {
		s.bridge.catalog.disable(s.scope)

		answer, err = s.ask(ctx, probeSQL(prefix, false))
	}

	if err != nil {
		return nil, err
	}

	if len(answer.Rows) != 1 || len(answer.Rows[0]) < probeFixed+len(parameterNames)+len(factColumns) {
		return nil, errors.New("pgAdmin did not describe the session")
	}

	return answer.Rows[0], nil
}

func (s *Session) ask(ctx context.Context, sql string) (table, error) {
	result, err := s.backend.Run(ctx, sql, port.PriorityInteractive)
	if err != nil {
		return table{}, err
	}

	return collect(result)
}

// adopt takes over what the probe told about the backend.
func (s *Session) adopt(row port.Row) error {
	if row[0].Text != s.scope.Database {
		return fmt.Errorf("pgAdmin opened database %q instead of %q", row[0].Text, s.scope.Database)
	}

	s.version = row[1].Text
	s.params = make(map[string]string, len(parameterNames))

	for i, name := range parameterNames {
		s.params[name] = row[probeFixed+i].Text
	}

	rest := row[probeFixed+len(parameterNames):]
	s.facts = factsFrom(row[0], rest[:len(factColumns)])

	if mark := rest[len(factColumns):]; len(mark) == probeFixed {
		s.observe(mark[0], mark[1])
	}

	return nil
}

func probeSQL(prefix []string, hasMark bool) string {
	columns := []string{"current_database()", "version()"}
	for _, name := range parameterNames {
		columns = append(columns, "current_setting('"+name+"')")
	}

	columns = append(columns, factColumns...)
	if hasMark {
		columns = append(columns, markExpr, xidExpr)
	}

	statements := append(slices.Clone(prefix), "select "+strings.Join(columns, ", "))

	return strings.Join(statements, ";\n")
}

// detach closes the backend; the next statement opens a new one and replays the session's settings.
func (s *Session) detach(ctx context.Context, why string) {
	s.note(event.MarkReleased, fmt.Sprintf("%s: backend released (%s)", s.name, why))
	s.drop(ctx)
}

func (s *Session) drop(ctx context.Context) {
	s.backend.Close(ctx)
	s.backend, s.ownsTx = nil, false
	s.pendingClose = []string{}
	s.gauge.backend.Store(nil)
}

// releaseIfIdle frees the backend of a session that has been silent for longer than idle.
func (s *Session) releaseIfIdle(ctx context.Context, idle time.Duration) {
	if !s.mu.TryLock() {
		return
	}
	defer s.mu.Unlock()

	isQuiet := s.backend != nil && s.active == 0 && s.backend.Tx() == port.TxIdle
	if isQuiet && time.Since(s.lastActive) > idle {
		s.detach(ctx, fmt.Sprintf("idle %d min", int(idle.Minutes())))
	}
}

// cancel asks the server to stop what the session is running.
func (s *Session) cancel(ctx context.Context) {
	if current := s.gauge.backend.Load(); current != nil {
		s.note(event.MarkCanceled, s.name+": cancel requested")
		(*current).Cancel(ctx)
	}
}

func (s *Session) touch() {
	s.lastActive = time.Now()
	s.gauge.lastActive.Store(s.lastActive.UnixNano())
}

func (s *Session) nextCursor() string {
	s.cursors++

	return fmt.Sprintf("%s%d", cursorPrefix, s.cursors)
}

func (s *Session) note(mark, text string) {
	s.log.Info(event.Session, event.KeyMark, mark, event.KeyText, text)
}

// finisher returns what to do when a reply is complete: write the statement to the log and count it.
func (s *Session) finisher(stmt statement, started time.Time, via string) func(tag string) {
	return func(tag string) {
		s.bridge.traffic.count(via)
		s.log.Info(
			event.Statement,
			event.KeyTarget, s.name,
			event.KeyTook, time.Since(started),
			event.KeyTag, tag+via,
			event.KeySQL, stmt.sql,
		)
	}
}

// failed writes a failed statement to the log and passes the error on.
func (s *Session) failed(stmt statement, err error, started time.Time) error {
	code := "XX000"
	if refused, ok := errors.AsType[*port.PgError](err); ok {
		code = refused.Code
	}

	s.log.Info(
		event.Statement,
		event.KeyTarget, s.name,
		event.KeyTook, time.Since(started),
		event.KeyTag, "ERROR "+code,
		event.KeySQL, stmt.sql,
	)

	return err
}

func priorityOf(stmt statement) port.Priority {
	if stmt.touchesCatalog() {
		return port.PriorityBackground
	}

	return port.PriorityInteractive
}

// isRejected reports an error raised before anything ran, so the original statement can be tried instead.
func isRejected(err error) bool {
	refused, ok := errors.AsType[*port.PgError](err)

	return ok && (strings.HasPrefix(refused.Code, rejectedBy) || strings.HasPrefix(refused.Code, unsupport))
}

// shifted moves an error position from the SQL the bridge sent back to the SQL the client wrote.
func shifted(err error, offset, length int) error {
	refused, ok := errors.AsType[*port.PgError](err)
	if !ok || offset == 0 || refused.Position <= offset {
		return err
	}

	moved := *refused
	moved.Position = min(refused.Position-offset, length+1)

	return &moved
}

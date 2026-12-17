package pgwire

import (
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"net"
	"strings"
	"time"

	"github.com/malinatrash/pgadmin-bridge/v2/internal/core"
	"github.com/malinatrash/pgadmin-bridge/v2/internal/event"
	"github.com/malinatrash/pgadmin-bridge/v2/internal/port"
)

const closeTimeout = 10 * time.Second

type prepared struct {
	sql  string
	oids []uint32
}

// portal is a bound statement; it runs once, when first described or executed.
type portal struct {
	sql     string
	wanted  []int16
	formats []int16
	reply   *core.Reply
	isEmpty bool
}

// conn is one client connection.
type conn struct {
	server    *Server
	socket    net.Conn
	wire      *wire
	session   *core.Session
	prepared  map[string]prepared
	described map[string]core.Shape
	portals   map[string]*portal
	hasFailed bool
}

func newConn(server *Server, socket net.Conn) *conn {
	return &conn{
		server:    server,
		socket:    socket,
		wire:      newWire(socket),
		prepared:  map[string]prepared{},
		described: map[string]core.Shape{},
		portals:   map[string]*portal{},
	}
}

// serve runs the connection from the startup packet to the last message.
func (c *conn) serve(ctx context.Context) {
	defer c.socket.Close()

	if err := c.greet(ctx); err != nil {
		c.refuse(err)

		return
	}

	if c.session == nil {
		return
	}

	defer c.leave(ctx)

	if err := c.loop(ctx); err != nil && !errors.Is(err, errClientGone) {
		c.server.log.Info(event.Problem, event.KeyText, err.Error())
		c.refuse(err)
	}
}

// greet reads the startup packet, checks the password and opens the session.
func (c *conn) greet(ctx context.Context) error {
	params, key, isCancel, err := c.wire.startup()
	if err != nil {
		return err
	}

	if isCancel {
		c.server.bridge.Cancel(ctx, key)

		return nil
	}

	if err := c.server.bridge.CanLogin(); err != nil {
		return err
	}

	password, err := c.wire.password()
	if err != nil {
		return err
	}

	session, err := c.server.bridge.Connect(ctx, core.Login{
		Target:      port.Target{User: params["user"], Database: params["database"]},
		Password:    password,
		Application: params["application_name"],
		Client:      c.socket.RemoteAddr().String(),
		Hangup:      func() { _ = c.socket.Close() },
	})
	if err != nil {
		return err
	}

	c.session = session
	c.wire.welcome(session.Params(), session.Key())

	return c.wire.flush()
}

// refuse tells the client why the connection ends.
func (c *conn) refuse(err error) {
	if errors.Is(err, errClientGone) {
		return
	}

	failure := asFailure(err)
	if failure.Severity != severityFatal {
		failure = &port.PgError{
			Severity: severityFatal,
			Code:     codeConnection,
			Message:  failure.Message,
			Hint:     failure.Hint,
		}
	}

	c.wire.failure(failure)
	// the connection is being closed anyway
	_ = c.wire.flush()
}

func (c *conn) leave(ctx context.Context) {
	for name := range c.portals {
		c.drop(name)
	}

	closing, cancel := context.WithTimeout(context.WithoutCancel(ctx), closeTimeout)
	defer cancel()

	c.session.Close(closing)
}

func (c *conn) loop(ctx context.Context) error {
	for {
		kind, body, err := c.wire.message()
		if err != nil {
			return err
		}

		if kind == msgTerminate {
			return nil
		}

		if err := c.handle(ctx, kind, body); err != nil {
			return err
		}

		if err := c.wire.flushIfIdle(); err != nil {
			return err
		}
	}
}

func (c *conn) handle(ctx context.Context, kind byte, body []byte) error {
	switch {
	case kind == msgSync:
		return c.sync(ctx)
	case kind == msgQuery:
		return c.simple(ctx, strings.TrimRight(string(body), "\x00"))
	case kind == msgFlush:
		return c.wire.flush()
	case c.hasFailed:
		return nil
	}

	err := c.extended(ctx, kind, body)
	if err == nil {
		return nil
	}

	c.hasFailed = true

	return c.report(err)
}

// sync ends a batch of extended-protocol messages.
func (c *conn) sync(ctx context.Context) error {
	c.hasFailed = false

	if err := c.session.Sync(ctx); err != nil {
		if fatal := c.report(err); fatal != nil {
			return fatal
		}
	}

	if c.session.Tx() == port.TxIdle {
		for name := range c.portals {
			c.drop(name)
		}
	}

	c.wire.ready(c.session.Tx())

	return nil
}

// simple answers a Query message: columns, rows as they arrive, the command tag.
func (c *conn) simple(ctx context.Context, sql string) error {
	defer func() { c.wire.ready(c.session.Tx()) }()

	if strings.TrimSpace(sql) == "" {
		c.wire.send(msgEmpty, nil)

		return nil
	}

	reply, err := c.session.Execute(ctx, core.Query{SQL: sql})
	if err != nil {
		return c.report(err)
	}
	defer reply.Close()

	if reply.Notices != "" {
		c.wire.notice(reply.Notices)
	}

	formats := make([]int16, len(reply.Columns))
	if reply.IsRowset {
		c.wire.columns(reply.Columns, formats)
	}

	if err := c.stream(ctx, reply, formats, 0); err != nil {
		return c.report(err)
	}

	c.wire.complete(reply.Tag())

	return nil
}

func (c *conn) stream(ctx context.Context, reply *core.Reply, formats []int16, limit int) error {
	for row, err := range reply.Take(ctx, limit) {
		if err != nil {
			return err
		}

		if err := c.wire.row(row, reply.Columns, formats); err != nil {
			return err
		}
	}

	return nil
}

// extended handles one message of the extended query protocol.
func (c *conn) extended(ctx context.Context, kind byte, body []byte) error {
	message := &cursor{raw: body}

	switch kind {
	case msgParse:
		return c.parse(message)
	case msgBind:
		return c.bind(message)
	case msgDescribe:
		return c.describe(ctx, message)
	case msgExecute:
		return c.execute(ctx, message)
	case msgClose:
		return c.close(message)
	default:
		return malformed("unsupported message type %q", kind)
	}
}

func (c *conn) parse(message *cursor) error {
	name, sql := message.cstring(), message.cstring()
	count := int(message.int16())
	oids := make([]uint32, 0, max(count, 0))

	for range count {
		oids = append(oids, message.uint32())
	}

	if message.isShort {
		return malformed("malformed Parse message")
	}

	c.prepared[name] = prepared{sql: sql, oids: oids}
	delete(c.described, name)
	c.wire.send(msgParsed, nil)

	return nil
}

func (c *conn) bind(message *cursor) error {
	name, statement := message.cstring(), message.cstring()

	source, ok := c.prepared[statement]
	if !ok {
		return malformed("unknown prepared statement %q", statement)
	}

	params, wanted, err := parseBind(message.raw)
	if err != nil {
		return err
	}

	sql, err := substitute(source.sql, params, source.oids)
	if err != nil {
		return err
	}

	c.drop(name)
	c.portals[name] = &portal{sql: sql, wanted: wanted}
	c.wire.send(msgBound, nil)

	return nil
}

func (c *conn) describe(ctx context.Context, message *cursor) error {
	target, name := message.bytes(1), message.cstring()
	if message.isShort {
		return malformed("malformed Describe message")
	}

	if target[0] == targetStatement {
		return c.describeStatement(ctx, name)
	}

	bound, err := c.started(ctx, name, c.wire.peekExecute(name))
	if err != nil {
		return err
	}

	if bound.isEmpty || !bound.reply.IsRowset {
		c.wire.send(msgNoData, nil)

		return nil
	}

	c.wire.columns(bound.reply.Columns, bound.formats)

	return nil
}

// describeStatement tells the parameter types and the result columns of a prepared statement.
func (c *conn) describeStatement(ctx context.Context, name string) error {
	source, ok := c.prepared[name]
	if !ok {
		return malformed("unknown prepared statement %q", name)
	}

	shape, isKnown := c.described[name]
	if !isKnown {
		shape = c.shapeOf(ctx, &source)
		c.prepared[name], c.described[name] = source, shape
	}

	body := binary.BigEndian.AppendUint16(nil, uint16(len(source.oids)))

	for _, oid := range source.oids {
		if oid == 0 {
			oid = oidText
		}

		body = binary.BigEndian.AppendUint32(body, oid)
	}

	c.wire.send(msgParameters, body)

	if !shape.IsRowset {
		c.wire.send(msgNoData, nil)

		return nil
	}

	c.wire.columns(shape.Columns, make([]int16, len(shape.Columns)))

	return nil
}

// shapeOf asks what the statement takes and returns, and fills in the parameter types the driver left open.
func (c *conn) shapeOf(ctx context.Context, source *prepared) core.Shape {
	oids := make([]uint32, max(len(source.oids), placeholders(source.sql)))
	copy(oids, source.oids)
	source.oids = oids

	blank, err := substitute(source.sql, make([]parameter, len(oids)), oids)
	if err != nil {
		return core.Shape{}
	}

	types := make([]string, 0, len(oids))
	for _, oid := range oids {
		types = append(types, cmp.Or(typeName(oid), "unknown"))
	}

	shape := c.session.Describe(ctx, core.Outline{SQL: source.sql, Blank: blank, Types: types})

	for i, inferred := range shape.Params {
		if i < len(oids) && oids[i] == 0 {
			oids[i] = inferred
		}
	}

	return shape
}

func (c *conn) execute(ctx context.Context, message *cursor) error {
	name := message.cstring()
	limit := max(int(int32(message.uint32())), 0)

	if message.isShort {
		return malformed("malformed Execute message")
	}

	bound, err := c.started(ctx, name, limit)
	if err != nil {
		return err
	}

	if bound.isEmpty {
		c.wire.send(msgEmpty, nil)

		return nil
	}

	if err := c.stream(ctx, bound.reply, bound.formats, limit); err != nil {
		return err
	}

	if bound.reply.IsDone() {
		c.wire.complete(bound.reply.Tag())

		return nil
	}

	c.wire.send(msgSuspended, nil)

	return nil
}

func (c *conn) close(message *cursor) error {
	target, name := message.bytes(1), message.cstring()
	if message.isShort {
		return malformed("malformed Close message")
	}

	if target[0] == targetStatement {
		delete(c.prepared, name)
		delete(c.described, name)
	} else {
		c.drop(name)
	}

	c.wire.send(msgClosed, nil)

	return nil
}

// started returns a portal with its statement running, starting it on first use.
func (c *conn) started(ctx context.Context, name string, limit int) (*portal, error) {
	bound, ok := c.portals[name]
	if !ok {
		return nil, malformed("unknown portal %q", name)
	}

	if bound.reply != nil || bound.isEmpty {
		return bound, nil
	}

	if strings.TrimSpace(bound.sql) == "" {
		bound.isEmpty = true

		return bound, nil
	}

	reply, err := c.session.Execute(ctx, core.Query{SQL: bound.sql, MaxRows: limit})
	if err != nil {
		return nil, err
	}

	if reply.Notices != "" {
		c.wire.notice(reply.Notices)
	}

	bound.reply = reply
	bound.formats = formatsFor(reply.Columns, bound.wanted)

	return bound, nil
}

func (c *conn) drop(name string) {
	if bound, ok := c.portals[name]; ok && bound.reply != nil {
		bound.reply.Close()
	}

	delete(c.portals, name)
}

// report tells the client about a failed statement; a lost backend or client ends the connection instead.
func (c *conn) report(err error) error {
	_, isLost := errors.AsType[*port.LostError](err)
	if isLost || errors.Is(err, errClientGone) || errors.Is(err, context.Canceled) {
		return err
	}

	c.wire.failure(asFailure(err))

	return nil
}

func asFailure(err error) *port.PgError {
	if refused, ok := errors.AsType[*port.PgError](err); ok {
		return refused
	}

	if gone, ok := errors.AsType[*port.LostError](err); ok {
		return &port.PgError{Code: codeConnection, Message: gone.Reason}
	}

	if _, ok := errors.AsType[*protocolError](err); ok {
		return &port.PgError{Code: codeProtocol, Message: err.Error()}
	}

	return &port.PgError{Code: codeInternal, Message: err.Error()}
}

// formatsFor gives each column the format the client asked for, where its type can be sent that way.
func formatsFor(columns []port.Column, wanted []int16) []int16 {
	formats := make([]int16, len(columns))

	for i, column := range columns {
		want := int16(formatText)

		switch {
		case len(wanted) > 1 && i < len(wanted):
			want = wanted[i]
		case len(wanted) == 1:
			want = wanted[0]
		}

		if want == formatBinary && isBinary(columnType(column.Type)) {
			formats[i] = formatBinary
		}
	}

	return formats
}

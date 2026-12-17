// Package pgwiretest is a bare PostgreSQL client that shows tests exactly which messages a server sent.
package pgwiretest

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

const (
	protocolV3  = 196608
	ioTimeout   = 10 * time.Second
	headerSize  = 5
	cancelCode  = 80877102
	cancelBytes = 16
)

// Message is one message from the server.
type Message struct {
	Kind byte
	Body []byte
}

// Answer is everything the server sent up to ReadyForQuery.
type Answer struct {
	Kinds    string
	Tx       string
	Rows     [][]*string
	Failure  map[string]string
	Messages []Message
}

// Client is a connected session.
type Client struct {
	tb     testing.TB
	conn   net.Conn
	Params map[string]string
	PID    uint32
	Secret uint32
}

// Connect opens a session, or returns the fields of the server's refusal.
func Connect(tb testing.TB, address, user, database, password string) (*Client, map[string]string) {
	tb.Helper()

	conn := dial(tb, address)
	tb.Cleanup(func() { _ = conn.Close() })

	client := &Client{tb: tb, conn: conn, Params: map[string]string{}}
	params := fmt.Sprintf("user\x00%s\x00database\x00%s\x00\x00", user, database)
	startup := binary.BigEndian.AppendUint32(nil, uint32(len(params)+8))
	startup = binary.BigEndian.AppendUint32(startup, protocolV3)
	client.write(append(startup, params...))

	first := client.read()
	if first.Kind == 'E' {
		return nil, Fields(first.Body)
	}

	client.Send(Pack('p', append([]byte(password), 0)))

	for {
		message := client.read()

		switch message.Kind {
		case 'E':
			return nil, Fields(message.Body)
		case 'S':
			parts := strings.Split(string(message.Body), "\x00")
			client.Params[parts[0]] = parts[1]
		case 'K':
			client.PID = binary.BigEndian.Uint32(message.Body)
			client.Secret = binary.BigEndian.Uint32(message.Body[4:])
		case 'Z':
			return client, nil
		}
	}
}

// Cancel asks the server, on a connection of its own, to stop what this session runs.
func (c *Client) Cancel(address string) {
	c.tb.Helper()

	conn := dial(c.tb, address)
	defer conn.Close()

	packet := binary.BigEndian.AppendUint32(nil, cancelBytes)
	packet = binary.BigEndian.AppendUint32(packet, cancelCode)
	packet = binary.BigEndian.AppendUint32(packet, c.PID)
	packet = binary.BigEndian.AppendUint32(packet, c.Secret)

	if _, err := conn.Write(packet); err != nil {
		c.tb.Fatalf("sending the cancel request: %v", err)
	}
}

// Query runs a statement through the simple protocol.
func (c *Client) Query(sql string) Answer {
	c.tb.Helper()

	return c.Roundtrip(Pack('Q', append([]byte(sql), 0)))
}

// Roundtrip sends messages and reads up to ReadyForQuery.
func (c *Client) Roundtrip(messages ...[]byte) Answer {
	c.tb.Helper()

	c.Send(messages...)

	answer := Answer{Rows: [][]*string{}, Messages: []Message{}}

	for {
		message := c.read()
		answer.Messages = append(answer.Messages, message)
		answer.Kinds += string(message.Kind)

		switch message.Kind {
		case 'D':
			answer.Rows = append(answer.Rows, textCells(message.Body))
		case 'E':
			answer.Failure = Fields(message.Body)
		case 'Z':
			answer.Tx = string(message.Body)

			return answer
		}
	}
}

// Send writes packed messages in one piece, the way a driver flushes a batch.
func (c *Client) Send(messages ...[]byte) {
	c.tb.Helper()

	batch := []byte{}
	for _, message := range messages {
		batch = append(batch, message...)
	}

	c.write(batch)
}

// Close says goodbye and closes the connection.
func (c *Client) Close() {
	_, _ = c.conn.Write(Pack('X', nil))
	_ = c.conn.Close()
}

// Hangup drops the connection without a word.
func (c *Client) Hangup() {
	_ = c.conn.Close()
}

// IsClosed reports whether the server closed the connection.
func (c *Client) IsClosed() bool {
	_ = c.conn.SetReadDeadline(time.Now().Add(ioTimeout))

	_, err := c.conn.Read(make([]byte, 1))

	return errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed)
}

func (c *Client) write(data []byte) {
	c.tb.Helper()

	_ = c.conn.SetWriteDeadline(time.Now().Add(ioTimeout))

	if _, err := c.conn.Write(data); err != nil {
		c.tb.Fatalf("writing to the server: %v", err)
	}
}

func (c *Client) read() Message {
	c.tb.Helper()

	_ = c.conn.SetReadDeadline(time.Now().Add(ioTimeout))

	header := make([]byte, headerSize)
	if _, err := io.ReadFull(c.conn, header); err != nil {
		c.tb.Fatalf("reading from the server: %v", err)
	}

	body := make([]byte, binary.BigEndian.Uint32(header[1:])-4)
	if _, err := io.ReadFull(c.conn, body); err != nil {
		c.tb.Fatalf("reading from the server: %v", err)
	}

	return Message{Kind: header[0], Body: body}
}

func dial(tb testing.TB, address string) net.Conn {
	tb.Helper()

	dialer := net.Dialer{Timeout: ioTimeout}

	conn, err := dialer.DialContext(tb.Context(), "tcp", address)
	if err != nil {
		tb.Fatalf("dialing %s: %v", address, err)
	}

	return conn
}

// Pack frames a message.
func Pack(kind byte, body []byte) []byte {
	message := []byte{kind}
	message = binary.BigEndian.AppendUint32(message, uint32(len(body)+4))

	return append(message, body...)
}

// Parse packs a Parse message.
func Parse(name, sql string, oids ...uint32) []byte {
	body := append([]byte(name), 0)
	body = append(append(body, sql...), 0)
	body = binary.BigEndian.AppendUint16(body, uint16(len(oids)))

	for _, oid := range oids {
		body = binary.BigEndian.AppendUint32(body, oid)
	}

	return Pack('P', body)
}

// Bind packs a Bind message; a nil parameter is NULL.
func Bind(portal, statement string, params [][]byte, paramFormats, resultFormats []int16) []byte {
	body := append([]byte(portal), 0)
	body = append(append(body, statement...), 0)
	body = appendInt16s(body, paramFormats)
	body = binary.BigEndian.AppendUint16(body, uint16(len(params)))

	for _, param := range params {
		if param == nil {
			body = binary.BigEndian.AppendUint32(body, 0xFFFFFFFF)

			continue
		}

		body = binary.BigEndian.AppendUint32(body, uint32(len(param)))
		body = append(body, param...)
	}

	return Pack('B', appendInt16s(body, resultFormats))
}

// Describe packs a Describe message for a statement ('S') or a portal ('P').
func Describe(target byte, name string) []byte {
	return Pack('D', append(append([]byte{target}, name...), 0))
}

// Execute packs an Execute message.
func Execute(portal string, maxRows uint32) []byte {
	return Pack('E', binary.BigEndian.AppendUint32(append([]byte(portal), 0), maxRows))
}

// ClosePortal packs a Close message for a statement ('S') or a portal ('P').
func ClosePortal(target byte, name string) []byte {
	return Pack('C', append(append([]byte{target}, name...), 0))
}

// Sync packs a Sync message.
func Sync() []byte {
	return Pack('S', nil)
}

// Flush packs a Flush message.
func Flush() []byte {
	return Pack('H', nil)
}

// Cells splits a DataRow into its values; nil is NULL.
func Cells(body []byte) [][]byte {
	count := int(binary.BigEndian.Uint16(body))
	cells := make([][]byte, 0, count)
	rest := body[2:]

	for range count {
		size := int32(binary.BigEndian.Uint32(rest))
		rest = rest[4:]

		if size < 0 {
			cells = append(cells, nil)

			continue
		}

		cells = append(cells, rest[:size])
		rest = rest[size:]
	}

	return cells
}

// Fields splits an ErrorResponse or NoticeResponse into its fields by letter.
func Fields(body []byte) map[string]string {
	fields := map[string]string{}

	for field := range strings.SplitSeq(string(body), "\x00") {
		if field != "" {
			fields[field[:1]] = field[1:]
		}
	}

	return fields
}

func textCells(body []byte) []*string {
	raw := Cells(body)
	cells := make([]*string, 0, len(raw))

	for _, value := range raw {
		if value == nil {
			cells = append(cells, nil)

			continue
		}

		text := string(value)
		cells = append(cells, &text)
	}

	return cells
}

func appendInt16s(body []byte, values []int16) []byte {
	body = binary.BigEndian.AppendUint16(body, uint16(len(values)))
	for _, value := range values {
		body = binary.BigEndian.AppendUint16(body, uint16(value))
	}

	return body
}

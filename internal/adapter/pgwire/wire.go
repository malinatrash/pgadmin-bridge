package pgwire

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"regexp"
	"strconv"
	"strings"

	"github.com/malinatrash/pgadmin-bridge/v2/internal/core"
	"github.com/malinatrash/pgadmin-bridge/v2/internal/port"
)

const (
	sslRequest     = 80877103
	gssRequest     = 80877104
	cancelRequest  = 80877102
	maxMessage     = 1 << 28
	headerSize     = 5
	bufferSize     = 64 << 10
	authCleartext  = 3
	authOK         = 0
	codeProtocol   = "08P01"
	codeConnection = "08006"
	codeInternal   = "XX000"
	severityError  = "ERROR"
	severityFatal  = "FATAL"
	severityNotice = "NOTICE"
	codeSuccess    = "00000"
	anySize        = 0xFFFF
	noModifier     = 0xFFFFFFFF
	nullLength     = 0xFFFFFFFF
)

const (
	msgAuth          = 'R'
	msgParameter     = 'S'
	msgKey           = 'K'
	msgReady         = 'Z'
	msgRowHeader     = 'T'
	msgRow           = 'D'
	msgComplete      = 'C'
	msgError         = 'E'
	msgNotice        = 'N'
	msgEmpty         = 'I'
	msgParsed        = '1'
	msgBound         = '2'
	msgClosed        = '3'
	msgNoData        = 'n'
	msgParameters    = 't'
	msgSuspended     = 's'
	msgPassword      = 'p'
	msgQuery         = 'Q'
	msgParse         = 'P'
	msgBind          = 'B'
	msgDescribe      = 'D'
	msgExecute       = 'E'
	msgClose         = 'C'
	msgSync          = 'S'
	msgFlush         = 'H'
	msgTerminate     = 'X'
	targetStatement  = 'S'
	sslNotSupported  = 'N'
	txIdleByte       = 'I'
	txActiveByte     = 'T'
	txFailedByte     = 'E'
	startupIsCancel  = true
	startupIsSession = false
)

var (
	errClientGone = errors.New("pgwire: client closed the connection")
	noticeLine    = regexp.MustCompile(`(?m)^NOTICE:\s+(.+)`)
)

// wire reads and writes protocol messages on one client connection.
type wire struct {
	in  *bufio.Reader
	out *bufio.Writer
}

func newWire(conn net.Conn) *wire {
	return &wire{in: bufio.NewReaderSize(conn, bufferSize), out: bufio.NewWriterSize(conn, bufferSize)}
}

// message reads the next message of the client.
func (w *wire) message() (kind byte, body []byte, err error) {
	header := make([]byte, headerSize)
	if _, err := io.ReadFull(w.in, header); err != nil {
		return 0, nil, errClientGone
	}

	size := int(binary.BigEndian.Uint32(header[1:])) - 4
	if size < 0 || size > maxMessage {
		return 0, nil, malformed("message of %d bytes", size)
	}

	body = make([]byte, size)
	if _, err := io.ReadFull(w.in, body); err != nil {
		return 0, nil, errClientGone
	}

	return header[0], body, nil
}

// startup reads the first packet: connection settings, or a request to cancel another session's statement.
func (w *wire) startup() (params map[string]string, cancel core.Key, isCancel bool, err error) {
	for {
		head := make([]byte, 4)
		if _, err := io.ReadFull(w.in, head); err != nil {
			return nil, core.Key{}, false, errClientGone
		}

		size := int(binary.BigEndian.Uint32(head)) - 4
		if size < 4 || size > maxMessage {
			return nil, core.Key{}, false, malformed("startup packet of %d bytes", size)
		}

		payload := make([]byte, size)
		if _, err := io.ReadFull(w.in, payload); err != nil {
			return nil, core.Key{}, false, errClientGone
		}

		switch code := binary.BigEndian.Uint32(payload); {
		case code == sslRequest || code == gssRequest:
			if err := w.raw([]byte{sslNotSupported}); err != nil {
				return nil, core.Key{}, false, err
			}
		case code == cancelRequest && size >= 12:
			pid, secret := binary.BigEndian.Uint32(payload[4:]), binary.BigEndian.Uint32(payload[8:])

			return nil, core.Key{PID: int32(pid), Secret: int32(secret)}, startupIsCancel, nil
		default:
			return startupParams(payload[4:]), core.Key{}, startupIsSession, nil
		}
	}
}

func startupParams(raw []byte) map[string]string {
	parts := strings.Split(string(raw), "\x00")
	params := make(map[string]string, len(parts)/2)

	for i := 0; i+1 < len(parts); i += 2 {
		if parts[i] != "" {
			params[parts[i]] = parts[i+1]
		}
	}

	return params
}

// password asks for the password in clear text; the bridge only listens on loopback.
func (w *wire) password() (string, error) {
	w.send(msgAuth, binary.BigEndian.AppendUint32(nil, authCleartext))

	if err := w.flush(); err != nil {
		return "", err
	}

	kind, body, err := w.message()
	if err != nil {
		return "", err
	}

	if kind != msgPassword {
		return "", malformed("expected a password message")
	}

	return strings.ToValidUTF8(strings.TrimRight(string(body), "\x00"), "�"), nil
}

// welcome tells the client it is in: settings, the cancel key and the first ready.
func (w *wire) welcome(params map[string]string, key core.Key) {
	w.send(msgAuth, binary.BigEndian.AppendUint32(nil, authOK))

	for name, value := range params {
		w.send(msgParameter, []byte(name+"\x00"+value+"\x00"))
	}

	body := binary.BigEndian.AppendUint32(nil, uint32(key.PID))
	w.send(msgKey, binary.BigEndian.AppendUint32(body, uint32(key.Secret)))
	w.ready(port.TxIdle)
}

func (w *wire) columns(columns []port.Column, formats []int16) {
	body := binary.BigEndian.AppendUint16(nil, uint16(len(columns)))

	for i, column := range columns {
		body = append(body, column.Name...)
		body = append(body, 0)
		body = binary.BigEndian.AppendUint32(body, column.Table)
		body = binary.BigEndian.AppendUint16(body, uint16(column.Attribute))
		body = binary.BigEndian.AppendUint32(body, columnType(column.Type))
		body = binary.BigEndian.AppendUint16(body, anySize)
		body = binary.BigEndian.AppendUint32(body, noModifier)
		body = binary.BigEndian.AppendUint16(body, uint16(formats[i]))
	}

	w.send(msgRowHeader, body)
}

// row writes one DataRow, in text or in the binary form of the column type.
func (w *wire) row(row port.Row, columns []port.Column, formats []int16) error {
	body := binary.BigEndian.AppendUint16(nil, uint16(len(row)))

	for i, cell := range row {
		if cell.IsNull {
			body = binary.BigEndian.AppendUint32(body, nullLength)

			continue
		}

		value := []byte(cell.Text)

		if i < len(formats) && formats[i] == formatBinary {
			encoded, err := encode(cell.Text, columnType(columns[i].Type))
			if err != nil {
				return fmt.Errorf("sending %q of column %s in binary: %w", cell.Text, columns[i].Name, err)
			}

			value = encoded
		}

		body = binary.BigEndian.AppendUint32(body, uint32(len(value)))
		body = append(body, value...)
	}

	w.send(msgRow, body)

	return nil
}

func (w *wire) complete(tag string) {
	w.send(msgComplete, append([]byte(tag), 0))
}

// failure reports an error to the client.
func (w *wire) failure(failure *port.PgError) {
	w.send(msgError, fields(failure))
}

// notice passes on what the server said besides the result.
func (w *wire) notice(text string) {
	w.send(msgNotice, fields(&port.PgError{Severity: severityNotice, Code: codeSuccess, Message: noticeText(text)}))
}

func (w *wire) ready(tx port.TxStatus) {
	status := byte(txIdleByte)

	switch tx {
	case port.TxActive:
		status = txActiveByte
	case port.TxFailed:
		status = txFailedByte
	case port.TxIdle, port.TxUnknown:
	}

	w.send(msgReady, []byte{status})
}

func (w *wire) send(kind byte, body []byte) {
	header := []byte{kind, 0, 0, 0, 0}
	binary.BigEndian.PutUint32(header[1:], uint32(len(body)+4))
	// a write error surfaces at the next flush or read
	_, _ = w.out.Write(header)
	_, _ = w.out.Write(body)
}

func (w *wire) raw(data []byte) error {
	// reported by flush right below
	_, _ = w.out.Write(data)

	return w.flush()
}

func (w *wire) flush() error {
	if err := w.out.Flush(); err != nil {
		return errClientGone
	}

	return nil
}

// flushIfIdle sends what is buffered unless the client already has more messages on the way.
func (w *wire) flushIfIdle() error {
	if w.in.Buffered() > 0 {
		return nil
	}

	return w.flush()
}

// peekExecute tells the row limit of an Execute for this portal that the client has already sent.
func (w *wire) peekExecute(portal string) int {
	header, err := w.in.Peek(min(headerSize, w.in.Buffered()))
	if err != nil || len(header) < headerSize || header[0] != msgExecute {
		return 0
	}

	size := int(binary.BigEndian.Uint32(header[1:])) + 1
	if size > w.in.Buffered() {
		return 0
	}

	message, err := w.in.Peek(size)
	if err != nil {
		return 0
	}

	body := &cursor{raw: message[headerSize:]}
	if body.cstring() != portal {
		return 0
	}

	return max(int(int32(body.uint32())), 0)
}

func fields(failure *port.PgError) []byte {
	severity := failure.Severity
	if severity == "" {
		severity = severityError
	}

	code := failure.Code
	if code == "" {
		code = codeInternal
	}

	position := ""
	if failure.Position > 0 {
		position = strconv.Itoa(failure.Position)
	}

	var body []byte

	for _, f := range []struct {
		key   byte
		value string
	}{
		{'S', severity},
		{'V', severity},
		{'C', code},
		{'M', failure.Message},
		{'D', failure.Detail},
		{'H', failure.Hint},
		{'P', position},
	} {
		if f.value != "" {
			body = append(body, f.key)
			body = append(body, f.value...)
			body = append(body, 0)
		}
	}

	return append(body, 0)
}

// noticeText returns the first notice out of what pgAdmin collected, without its label.
func noticeText(text string) string {
	if m := noticeLine.FindStringSubmatch(text); m != nil {
		return strings.TrimSpace(m[1])
	}

	return strings.TrimSpace(text)
}

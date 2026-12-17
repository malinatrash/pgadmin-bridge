package pgwire

import (
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/malinatrash/pgadmin-bridge/v2/internal/sqltext"
)

var placeholder = regexp.MustCompile(`\$(\d+)`)

// protocolError is a client message the bridge cannot handle; it is reported with SQLSTATE 08P01.
type protocolError struct {
	message string
}

func (e *protocolError) Error() string {
	return e.message
}

func malformed(format string, args ...any) error {
	return &protocolError{message: fmt.Sprintf(format, args...)}
}

// parameter is one value of a Bind message; without a value it stands for one not known yet.
type parameter struct {
	format int16
	value  []byte
	isNull bool
}

// placeholders returns the highest parameter number a statement uses.
func placeholders(sql string) int {
	highest := 0

	for _, m := range placeholder.FindAllStringSubmatch(sqltext.Skeleton(sql), -1) {
		if n, err := strconv.Atoi(m[1]); err == nil {
			highest = max(highest, n)
		}
	}

	return highest
}

// substitute writes the parameters into the statement as literals, because pgAdmin only takes SQL text.
func substitute(sql string, params []parameter, oids []uint32) (string, error) {
	var out strings.Builder

	last := 0

	for _, at := range placeholder.FindAllStringSubmatchIndex(sqltext.Skeleton(sql), -1) {
		n, err := strconv.Atoi(sql[at[2]:at[3]])
		if err != nil || n < 1 || n > len(params) {
			return "", malformed("there is no parameter $%s", sql[at[2]:at[3]])
		}

		var oid uint32
		if n <= len(oids) {
			oid = oids[n-1]
		}

		text, err := literal(params[n-1], oid)
		if err != nil {
			return "", err
		}

		out.WriteString(sql[last:at[0]])
		out.WriteString(text)

		last = at[1]
	}

	out.WriteString(sql[last:])

	return out.String(), nil
}

func literal(p parameter, oid uint32) (string, error) {
	cast := ""
	if name := typeName(oid); name != "" {
		cast = "::" + name
	}

	if p.isNull || p.value == nil {
		return "NULL" + cast, nil
	}

	if oid == oidBytea && p.format == formatBinary {
		return `'\x` + hex.EncodeToString(p.value) + `'::bytea`, nil
	}

	text := strings.ToValidUTF8(string(p.value), "�")

	if p.format == formatBinary {
		decoded, err := decode(p.value, oid)
		if err != nil {
			return "", err
		}

		text = decoded
	}

	return "'" + strings.ReplaceAll(text, "'", "''") + "'" + cast, nil
}

// parseBind reads what follows the two names in a Bind message: parameters and result formats.
func parseBind(raw []byte) (params []parameter, results []int16, err error) {
	reader := &cursor{raw: raw}
	formats := reader.int16s()
	count := int(reader.int16())
	params = make([]parameter, 0, count)

	for i := range count {
		p := parameter{}

		switch {
		case len(formats) > 1 && i < len(formats):
			p.format = formats[i]
		case len(formats) == 1:
			p.format = formats[0]
		}

		size := int(int32(reader.uint32()))
		if size < 0 {
			p.isNull = true
		} else {
			p.value = reader.bytes(size)
		}

		params = append(params, p)
	}

	results = reader.int16s()
	if reader.isShort {
		return nil, nil, malformed("malformed Bind message")
	}

	return params, results, nil
}

// cursor reads big-endian fields and remembers running out of bytes instead of failing each read.
type cursor struct {
	raw     []byte
	isShort bool
}

func (c *cursor) bytes(n int) []byte {
	if n < 0 || n > len(c.raw) {
		c.isShort, c.raw = true, nil

		return nil
	}

	out := c.raw[:n]
	c.raw = c.raw[n:]

	return out
}

func (c *cursor) uint32() uint32 {
	if raw := c.bytes(4); raw != nil {
		return binary.BigEndian.Uint32(raw)
	}

	return 0
}

func (c *cursor) int16() int16 {
	if raw := c.bytes(2); raw != nil {
		return int16(binary.BigEndian.Uint16(raw))
	}

	return 0
}

func (c *cursor) int16s() []int16 {
	count := int(c.int16())
	if count < 0 || count*2 > len(c.raw) {
		c.isShort = true

		return []int16{}
	}

	values := make([]int16, 0, count)
	for range count {
		values = append(values, c.int16())
	}

	return values
}

// cstring reads a zero-terminated string.
func (c *cursor) cstring() string {
	end := strings.IndexByte(string(c.raw), 0)
	if end < 0 {
		c.isShort = true

		return ""
	}

	out := string(c.raw[:end])
	c.raw = c.raw[end+1:]

	return out
}

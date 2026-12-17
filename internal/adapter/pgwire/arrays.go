package pgwire

import (
	"encoding/binary"
	"errors"
	"strings"
)

const (
	arrayNull    = "NULL"
	lowerBound   = 1
	maxArrayDims = 6
)

var errBadArray = errors.New("pgwire: malformed array")

// arrayElements maps the array types drivers ask for in binary to the type of their elements.
var arrayElements = map[uint32]uint32{
	199:  oidJSON,
	1000: oidBool,
	1001: oidBytea,
	1002: oidChar,
	1003: oidName,
	1005: oidInt2,
	1007: oidInt4,
	1009: oidText,
	1014: oidBpchar,
	1015: oidVarchar,
	1016: oidInt8,
	1021: oidFloat4,
	1022: oidFloat8,
	1028: oidOID,
	1115: oidTimestamp,
	1182: oidDate,
	1183: oidTime,
	1185: oidTimestampTZ,
	1187: oidInterval,
	1231: oidNumeric,
	2951: oidUUID,
	3807: oidJSONB,
}

// arrayItem is one element of an array in text form.
type arrayItem struct {
	text   string
	isNull bool
}

// encodeArray turns the text form of an array, such as {1,2,NULL}, into its binary form.
func encodeArray(text string, element uint32) ([]byte, error) {
	if _, body, hasBounds := strings.Cut(text, "="); hasBounds && strings.HasPrefix(text, "[") {
		text = body
	}

	items, dims, err := parseArray(text)
	if err != nil {
		return nil, err
	}

	hasNull := uint32(0)

	for _, item := range items {
		if item.isNull {
			hasNull = 1
		}
	}

	out := binary.BigEndian.AppendUint32(nil, uint32(len(dims)))
	out = binary.BigEndian.AppendUint32(out, hasNull)
	out = binary.BigEndian.AppendUint32(out, element)

	for _, size := range dims {
		out = binary.BigEndian.AppendUint32(out, uint32(size))
		out = binary.BigEndian.AppendUint32(out, lowerBound)
	}

	for _, item := range items {
		if item.isNull {
			out = binary.BigEndian.AppendUint32(out, nullLength)

			continue
		}

		value, err := encode(item.text, element)
		if err != nil {
			return nil, err
		}

		out = binary.BigEndian.AppendUint32(out, uint32(len(value)))
		out = append(out, value...)
	}

	return out, nil
}

// arrayShape tracks the braces of an array while it is read.
type arrayShape struct {
	dims   []int
	counts []int
	depth  int
}

func (s *arrayShape) open() error {
	s.depth++
	if s.depth > maxArrayDims {
		return errBadArray
	}

	if s.depth > len(s.counts) {
		s.counts = append(s.counts, 0)
	}

	return nil
}

func (s *arrayShape) close() error {
	if s.depth == 0 {
		return errBadArray
	}

	if len(s.dims) < s.depth {
		s.dims = append([]int{s.counts[s.depth-1] + 1}, s.dims...)
	}

	s.counts[s.depth-1] = 0
	s.depth--

	return nil
}

func (s *arrayShape) next() error {
	if s.depth == 0 {
		return errBadArray
	}

	s.counts[s.depth-1]++

	return nil
}

// parseArray reads PostgreSQL's array output: elements in reading order and the size of each dimension.
func parseArray(text string) (items []arrayItem, dims []int, err error) {
	items = []arrayItem{}
	shape := &arrayShape{dims: []int{}, counts: make([]int, 0, maxArrayDims)}

	for i := 0; i < len(text) && err == nil; {
		switch text[i] {
		case '{':
			err = shape.open()
			i++
		case '}':
			err = shape.close()
			i++
		case ',':
			err = shape.next()
			i++
		default:
			var item arrayItem

			if item, i, err = parseItem(text, i); shape.depth == 0 {
				err = errBadArray
			}

			items = append(items, item)
		}
	}

	if err != nil || shape.depth != 0 || len(shape.counts) == 0 {
		return nil, nil, errBadArray
	}

	if len(items) == 0 {
		return items, []int{}, nil
	}

	return items, shape.dims, nil
}

// parseItem reads one element starting at i and returns where the next token starts.
func parseItem(text string, i int) (arrayItem, int, error) {
	if text[i] != '"' {
		end := i + strings.IndexAny(text[i:], ",}")
		if end < i {
			return arrayItem{}, 0, errBadArray
		}

		raw := text[i:end]

		return arrayItem{text: raw, isNull: raw == arrayNull}, end, nil
	}

	var value strings.Builder

	for j := i + 1; j < len(text); j++ {
		switch text[j] {
		case '\\':
			j++
			if j == len(text) {
				return arrayItem{}, 0, errBadArray
			}

			value.WriteByte(text[j])
		case '"':
			return arrayItem{text: value.String()}, j + 1, nil
		default:
			value.WriteByte(text[j])
		}
	}

	return arrayItem{}, 0, errBadArray
}

// decodeArray turns a binary array parameter into its text form.
func decodeArray(raw []byte, element uint32) (string, error) {
	reader := &cursor{raw: raw}
	dimensions := int(reader.uint32())
	reader.uint32()

	if sent := reader.uint32(); sent != element {
		element = sent
	}

	sizes := make([]int, 0, dimensions)
	for range min(dimensions, maxArrayDims) {
		sizes = append(sizes, int(reader.uint32()))
		reader.uint32()
	}

	if reader.isShort || dimensions > maxArrayDims {
		return "", malformed("malformed binary array")
	}

	if dimensions == 0 {
		return "{}", nil
	}

	var out strings.Builder
	if err := writeDimension(&out, reader, sizes, element); err != nil {
		return "", err
	}

	return out.String(), nil
}

func writeDimension(out *strings.Builder, reader *cursor, sizes []int, element uint32) error {
	out.WriteByte('{')

	for i := range sizes[0] {
		if i > 0 {
			out.WriteByte(',')
		}

		if len(sizes) > 1 {
			if err := writeDimension(out, reader, sizes[1:], element); err != nil {
				return err
			}

			continue
		}

		if err := writeElement(out, reader, element); err != nil {
			return err
		}
	}

	out.WriteByte('}')

	return nil
}

func writeElement(out *strings.Builder, reader *cursor, element uint32) error {
	size := int(int32(reader.uint32()))
	if size < 0 {
		out.WriteString(arrayNull)

		return nil
	}

	value := reader.bytes(size)
	if reader.isShort {
		return malformed("malformed binary array")
	}

	text, err := decode(value, element)
	if err != nil {
		return err
	}

	out.WriteByte('"')
	out.WriteString(strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(text))
	out.WriteByte('"')

	return nil
}

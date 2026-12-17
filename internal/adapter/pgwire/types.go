// Package pgwire serves PostgreSQL clients: the wire protocol in, statements for the bridge out.
package pgwire

import (
	"cmp"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"uuid"
)

const (
	oidBool        = 16
	oidBytea       = 17
	oidInt8        = 20
	oidInt2        = 21
	oidInt4        = 23
	oidText        = 25
	oidOID         = 26
	oidPoint       = 600
	oidBox         = 603
	oidFloat4      = 700
	oidFloat8      = 701
	oidDate        = 1082
	oidTime        = 1083
	oidTimestamp   = 1114
	oidTimestampTZ = 1184
	oidTimeTZ      = 1266
	oidVarchar     = 1043
	oidBpchar      = 1042
	oidChar        = 18
	oidName        = 19
	oidJSON        = 114
	oidJSONB       = 3802
	oidInterval    = 1186
	oidNumeric     = 1700
	oidUUID        = 2950
)

const (
	formatText      = 0
	formatBinary    = 1
	microsPerSecond = 1_000_000
	secondsPerDay   = 86_400
	numericBase     = 4
	numericNegative = 0x4000
	numericNaN      = 0xC000
	numericPlusInf  = 0xD000
	numericMinusInf = 0xF000
	infinity        = "infinity"
	minusInfinity   = "-infinity"
	dateLayout      = "2006-01-02"
	timeLayout      = "15:04:05.999999"
	stampLayout     = "2006-01-02 15:04:05.999999"
)

var errUnsupportedType = errors.New("pgwire: type has no binary form here")

var numericSpecials = map[uint16]string{
	numericNaN:      "NaN",
	numericPlusInf:  "Infinity",
	numericMinusInf: "-Infinity",
}

var (
	epoch      = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	stampZones = []string{"-07:00:00", "-07:00", "-07"}
	typeNames  = map[uint32]string{
		16: "bool", 17: "bytea", 18: "char", 19: "name", 20: "int8", 21: "int2", 23: "int4", 25: "text", 26: "oid",
		114: "json", 700: "float4", 701: "float8", 1042: "bpchar", 1043: "varchar", 1082: "date", 1083: "time",
		1114: "timestamp", 1184: "timestamptz", 1186: "interval", 1700: "numeric", 2950: "uuid", 3802: "jsonb",
	}
	textOnlyTypes = map[uint32]bool{oidPoint: true, oidBox: true, oidTimeTZ: true}
	plainTypes    = map[uint32]string{
		oidText: "", oidVarchar: "", oidBpchar: "", oidName: "", oidChar: "", oidJSON: "", oidJSONB: jsonbVersion,
	}
	binaryTypes = map[uint32]bool{
		oidBool: true, oidBytea: true, oidInt8: true, oidInt2: true, oidInt4: true, oidOID: true, oidFloat4: true,
		oidFloat8: true, oidDate: true, oidTime: true, oidTimestamp: true, oidTimestampTZ: true, oidNumeric: true,
		oidUUID: true, oidText: true, oidVarchar: true, oidBpchar: true, oidName: true, oidChar: true, oidJSON: true,
		oidJSONB: true, oidInterval: true,
	}
)

// columnType is the type a column is announced with; what cannot be sent in binary is announced as text.
func columnType(oid uint32) uint32 {
	if oid == 0 || textOnlyTypes[oid] {
		return oidText
	}

	return oid
}

// typeName returns the SQL name of a type the bridge knows, or nothing.
func typeName(oid uint32) string {
	if element, isArray := arrayElements[oid]; isArray {
		return typeNames[element] + "[]"
	}

	return typeNames[oid]
}

// isBinary reports whether the bridge can send a column of this type in binary.
func isBinary(oid uint32) bool {
	_, isArray := arrayElements[oid]

	return isArray || binaryTypes[oid]
}

// decode turns a binary parameter into its text form.
func decode(raw []byte, oid uint32) (string, error) {
	if element, isArray := arrayElements[oid]; isArray {
		return decodeArray(raw, element)
	}

	if prefix, isPlain := plainTypes[oid]; isPlain {
		return strings.ToValidUTF8(strings.TrimPrefix(string(raw), prefix), "\uFFFD"), nil
	}

	switch oid {
	case oidInterval:
		return decodeInterval(raw)
	case oidBytea:
		return `\x` + hex.EncodeToString(raw), nil
	case oidNumeric:
		return decodeNumeric(raw)
	case oidBool:
		return strconv.FormatBool(len(raw) != 1 || raw[0] != 0), nil
	case oidInt2, oidInt4, oidInt8, oidOID:
		return decodeInt(raw)
	case oidFloat4, oidFloat8:
		return decodeFloat(raw)
	case oidUUID:
		return decodeUUID(raw)
	case oidDate, oidTime, oidTimestamp, oidTimestampTZ:
		return decodeTemporal(raw, oid)
	default:
		return "", malformed("binary parameter of type %s is not supported", cmp.Or(typeName(oid), strconv.FormatUint(uint64(oid), 10)))
	}
}

func decodeInt(raw []byte) (string, error) {
	switch len(raw) {
	case 2:
		return strconv.Itoa(int(int16(binary.BigEndian.Uint16(raw)))), nil
	case 4:
		return strconv.Itoa(int(int32(binary.BigEndian.Uint32(raw)))), nil
	case 8:
		return strconv.FormatInt(int64(binary.BigEndian.Uint64(raw)), 10), nil
	default:
		return "", malformed("integer parameter of %d bytes", len(raw))
	}
}

func decodeFloat(raw []byte) (string, error) {
	switch len(raw) {
	case 4:
		return strconv.FormatFloat(float64(math.Float32frombits(binary.BigEndian.Uint32(raw))), 'g', -1, 32), nil
	case 8:
		return strconv.FormatFloat(math.Float64frombits(binary.BigEndian.Uint64(raw)), 'g', -1, 64), nil
	default:
		return "", malformed("float parameter of %d bytes", len(raw))
	}
}

func decodeUUID(raw []byte) (string, error) {
	if len(raw) != len(uuid.UUID{}) {
		return "", malformed("uuid parameter of %d bytes", len(raw))
	}

	return uuid.UUID(raw).String(), nil
}

func decodeTemporal(raw []byte, oid uint32) (string, error) {
	if oid == oidDate {
		if len(raw) != 4 {
			return "", malformed("date parameter of %d bytes", len(raw))
		}

		days := int64(int32(binary.BigEndian.Uint32(raw)))

		return time.Unix(epoch.Unix()+days*secondsPerDay, 0).UTC().Format(dateLayout), nil
	}

	if len(raw) != 8 {
		return "", malformed("time parameter of %d bytes", len(raw))
	}

	micros := int64(binary.BigEndian.Uint64(raw))
	seconds, rest := micros/microsPerSecond, micros%microsPerSecond

	if rest < 0 {
		seconds, rest = seconds-1, rest+microsPerSecond
	}

	moment := time.Unix(epoch.Unix()+seconds, rest*int64(time.Microsecond)).UTC()

	switch oid {
	case oidTime:
		return moment.Format(timeLayout), nil
	case oidTimestampTZ:
		return moment.Format(stampLayout) + "+00:00", nil
	default:
		return moment.Format(stampLayout), nil
	}
}

// encode turns a value in text form into the binary form of its type.
func encode(text string, oid uint32) ([]byte, error) {
	if element, isArray := arrayElements[oid]; isArray {
		return encodeArray(text, element)
	}

	if prefix, isPlain := plainTypes[oid]; isPlain {
		return []byte(prefix + text), nil
	}

	switch oid {
	case oidInterval:
		return encodeInterval(text)
	case oidBool:
		return []byte{boolByte(text)}, nil
	case oidInt2, oidInt4, oidInt8, oidOID:
		return encodeInt(text, oid)
	case oidFloat4, oidFloat8:
		return encodeFloat(text, oid)
	case oidUUID:
		id, err := uuid.Parse(text)

		return id[:], err
	case oidBytea:
		return encodeBytea(text)
	case oidDate, oidTime, oidTimestamp, oidTimestampTZ:
		return encodeTemporal(text, oid)
	case oidNumeric:
		return encodeNumeric(text)
	default:
		return nil, errUnsupportedType
	}
}

func boolByte(text string) byte {
	if text == "t" || text == "true" {
		return 1
	}

	return 0
}

func encodeInt(text string, oid uint32) ([]byte, error) {
	if oid == oidOID {
		n, err := strconv.ParseUint(text, 10, 32)

		return binary.BigEndian.AppendUint32(nil, uint32(n)), err
	}

	bits := map[uint32]int{oidInt2: 16, oidInt4: 32, oidInt8: 64}[oid]

	n, err := strconv.ParseInt(text, 10, bits)
	if err != nil {
		return nil, err
	}

	switch oid {
	case oidInt2:
		return binary.BigEndian.AppendUint16(nil, uint16(n)), nil
	case oidInt4:
		return binary.BigEndian.AppendUint32(nil, uint32(n)), nil
	default:
		return binary.BigEndian.AppendUint64(nil, uint64(n)), nil
	}
}

func encodeFloat(text string, oid uint32) ([]byte, error) {
	if oid == oidFloat4 {
		f, err := strconv.ParseFloat(text, 32)

		return binary.BigEndian.AppendUint32(nil, math.Float32bits(float32(f))), err
	}

	f, err := strconv.ParseFloat(text, 64)

	return binary.BigEndian.AppendUint64(nil, math.Float64bits(f)), err
}

func encodeBytea(text string) ([]byte, error) {
	if hexed, isHex := strings.CutPrefix(text, `\x`); isHex {
		return hex.DecodeString(hexed)
	}

	raw := make([]byte, 0, len(text))
	for _, r := range text {
		raw = append(raw, byte(r))
	}

	return raw, nil
}

func encodeTemporal(text string, oid uint32) ([]byte, error) {
	switch oid {
	case oidDate:
		return encodeDate(text)
	case oidTime:
		clock, err := time.Parse(timeLayout, text)
		if err != nil {
			return nil, err
		}

		seconds := int64((clock.Hour()*60+clock.Minute())*60 + clock.Second())
		micros := seconds*microsPerSecond + int64(clock.Nanosecond())/int64(time.Microsecond)

		return binary.BigEndian.AppendUint64(nil, uint64(micros)), nil
	default:
		return encodeStamp(text)
	}
}

func encodeDate(text string) ([]byte, error) {
	switch text {
	case infinity:
		return binary.BigEndian.AppendUint32(nil, math.MaxInt32), nil
	case minusInfinity:
		return binary.BigEndian.AppendUint32(nil, 1<<31), nil
	}

	day, err := time.Parse(dateLayout, text)
	if err != nil {
		return nil, err
	}

	days := (day.Unix() - epoch.Unix()) / secondsPerDay

	return binary.BigEndian.AppendUint32(nil, uint32(int32(days))), nil
}

func encodeStamp(text string) ([]byte, error) {
	switch text {
	case infinity:
		return binary.BigEndian.AppendUint64(nil, math.MaxInt64), nil
	case minusInfinity:
		return binary.BigEndian.AppendUint64(nil, 1<<63), nil
	}

	moment, err := parseStamp(text)
	if err != nil {
		return nil, err
	}

	micros := (moment.Unix()-epoch.Unix())*microsPerSecond + int64(moment.Nanosecond())/int64(time.Microsecond)

	return binary.BigEndian.AppendUint64(nil, uint64(micros)), nil
}

// parseStamp reads a timestamp with or without a time zone offset.
func parseStamp(text string) (time.Time, error) {
	for _, zone := range stampZones {
		if moment, err := time.Parse(stampLayout+zone, text); err == nil {
			return moment, nil
		}
	}

	return time.Parse(stampLayout, text)
}

// encodeNumeric writes a decimal number as PostgreSQL's base-10000 digits.
func encodeNumeric(text string) ([]byte, error) {
	switch strings.ToLower(text) {
	case "nan":
		return numericHeader(0, 0, numericNaN, 0), nil
	case infinity:
		return numericHeader(0, 0, numericPlusInf, 0), nil
	case minusInfinity:
		return numericHeader(0, 0, numericMinusInf, 0), nil
	}

	sign := 0
	if strings.HasPrefix(text, "-") {
		sign = numericNegative
	}

	whole, fraction, _ := strings.Cut(strings.TrimLeft(text, "+-"), ".")
	whole = strings.TrimLeft(whole, "0")
	whole = strings.Repeat("0", (numericBase-len(whole)%numericBase)%numericBase) + whole
	padded := fraction + strings.Repeat("0", (numericBase-len(fraction)%numericBase)%numericBase)

	digits, err := numericDigits(whole + padded)
	if err != nil {
		return nil, err
	}

	weight := len(whole)/numericBase - 1
	for len(digits) > 0 && digits[0] == 0 {
		digits, weight = digits[1:], weight-1
	}

	for len(digits) > 0 && digits[len(digits)-1] == 0 {
		digits = digits[:len(digits)-1]
	}

	if len(digits) == 0 {
		weight = 0
	}

	out := numericHeader(len(digits), weight, sign, len(fraction))
	for _, digit := range digits {
		out = binary.BigEndian.AppendUint16(out, digit)
	}

	return out, nil
}

// decodeNumeric writes PostgreSQL's base-10000 digits as a decimal number.
func decodeNumeric(raw []byte) (string, error) {
	reader := &cursor{raw: raw}
	count, weight := int(reader.int16()), int(reader.int16())
	sign, scale := uint16(reader.int16()), int(reader.int16())

	if special, isSpecial := numericSpecials[sign]; isSpecial {
		return special, nil
	}

	digits := make([]int, 0, max(count, 0))
	for range count {
		digits = append(digits, int(reader.int16()))
	}

	if reader.isShort || count < 0 || scale < 0 {
		return "", malformed("malformed binary numeric")
	}

	text := numericText(digits, weight, scale)
	if sign == numericNegative {
		text = "-" + text
	}

	return text, nil
}

// numericText lays base-10000 digits out around the decimal point.
func numericText(digits []int, weight, scale int) string {
	group := func(position int) string {
		if position < 0 || position >= len(digits) {
			return "0000"
		}

		return fmt.Sprintf("%04d", digits[position])
	}

	var whole strings.Builder
	for position := 0; position <= weight; position++ {
		whole.WriteString(group(position))
	}

	text := cmp.Or(strings.TrimLeft(whole.String(), "0"), "0")
	if scale == 0 {
		return text
	}

	var fraction strings.Builder
	for position := weight + 1; fraction.Len() < scale; position++ {
		fraction.WriteString(group(position))
	}

	return text + "." + fraction.String()[:scale]
}

func numericDigits(text string) ([]uint16, error) {
	digits := make([]uint16, 0, len(text)/numericBase)

	for i := 0; i < len(text); i += numericBase {
		digit, err := strconv.ParseUint(text[i:i+numericBase], 10, 16)
		if err != nil {
			return nil, err
		}

		digits = append(digits, uint16(digit))
	}

	return digits, nil
}

func numericHeader(count, weight, sign, scale int) []byte {
	out := make([]byte, 0, 8+2*count)
	out = binary.BigEndian.AppendUint16(out, uint16(count))
	out = binary.BigEndian.AppendUint16(out, uint16(int16(weight)))
	out = binary.BigEndian.AppendUint16(out, uint16(sign))

	return binary.BigEndian.AppendUint16(out, uint16(scale))
}

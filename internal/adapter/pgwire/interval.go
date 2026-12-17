package pgwire

import (
	"encoding/binary"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

const (
	jsonbVersion  = "\x01"
	intervalSize  = 16
	monthsPerYear = 12
)

var (
	errBadInterval = errors.New("pgwire: interval in a style the bridge cannot read")
	intervalUnit   = regexp.MustCompile(`^([+-]?\d+) (year|mon|day)s?(?: |$)`)
	intervalClock  = regexp.MustCompile(`^([+-]?)(\d+):(\d{2}):(\d{2})(?:\.(\d{1,6}))?$`)
)

// encodeInterval turns the default text form, such as 1 year 2 mons -3 days 04:05:06.7, into microseconds, days, months.
func encodeInterval(text string) ([]byte, error) {
	var days, months int

	rest := text

	for m := intervalUnit.FindStringSubmatch(rest); m != nil; m = intervalUnit.FindStringSubmatch(rest) {
		count, err := strconv.Atoi(m[1])
		if err != nil {
			return nil, errBadInterval
		}

		switch m[2] {
		case "year":
			months += count * monthsPerYear
		case "mon":
			months += count
		default:
			days += count
		}

		rest = rest[len(m[0]):]
	}

	micros, err := clockMicros(rest)
	if err != nil {
		return nil, err
	}

	out := binary.BigEndian.AppendUint64(make([]byte, 0, intervalSize), uint64(micros))
	out = binary.BigEndian.AppendUint32(out, uint32(int32(days)))

	return binary.BigEndian.AppendUint32(out, uint32(int32(months))), nil
}

func clockMicros(text string) (int64, error) {
	if text == "" {
		return 0, nil
	}

	m := intervalClock.FindStringSubmatch(text)
	if m == nil {
		return 0, errBadInterval
	}

	total := int64(0)

	for _, part := range []string{m[2], m[3], m[4]} {
		n, err := strconv.ParseInt(part, 10, 32)
		if err != nil {
			return 0, errBadInterval
		}

		total = total*60 + n
	}

	fraction, err := strconv.ParseInt((m[5] + strings.Repeat("0", 6))[:6], 10, 64)
	if err != nil {
		return 0, errBadInterval
	}

	total = total*microsPerSecond + fraction
	if m[1] == "-" {
		total = -total
	}

	return total, nil
}

func decodeInterval(raw []byte) (string, error) {
	if len(raw) != intervalSize {
		return "", malformed("interval parameter of %d bytes", len(raw))
	}

	micros := int64(binary.BigEndian.Uint64(raw))
	days, months := int32(binary.BigEndian.Uint32(raw[8:])), int32(binary.BigEndian.Uint32(raw[12:]))

	return fmt.Sprintf("%d mons %d days %d microseconds", months, days, micros), nil
}

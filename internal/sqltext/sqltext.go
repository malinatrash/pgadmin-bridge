// Package sqltext tells SQL code from the literals, quoted names and comments inside it.
package sqltext

import "strings"

// Skeleton upper-cases a statement and blanks comments and the inside of quotes, keeping offsets.
func Skeleton(sql string) string {
	out := []byte(sql)

	for i := 0; i < len(out); {
		end := literalEnd(sql, i)
		if end == i {
			if out[i] >= 'a' && out[i] <= 'z' {
				out[i] -= 'a' - 'A'
			}

			i++

			continue
		}

		isComment := sql[i] == '-' || sql[i] == '/'
		isClosed := end-1 > i && sql[end-1] == sql[i]

		for j := i; j < end; j++ {
			isQuote := j == i || (isClosed && j == end-1)
			if isComment || !isQuote {
				out[j] = ' '
			}
		}

		i = end
	}

	return string(out)
}

// literalEnd returns where the literal, quoted name or comment starting at i ends, or i when none starts there.
func literalEnd(sql string, i int) int {
	rest := sql[i:]

	switch {
	case rest[0] == '\'':
		return i + quotedLen(rest, '\'', i > 0 && (sql[i-1] == 'E' || sql[i-1] == 'e'))
	case rest[0] == '"':
		return i + quotedLen(rest, '"', false)
	case strings.HasPrefix(rest, "--"):
		return i + lineLen(rest)
	case strings.HasPrefix(rest, "/*"):
		return i + blockLen(rest)
	case rest[0] == '$':
		return i + dollarLen(rest)
	default:
		return i
	}
}

func quotedLen(s string, quote byte, hasEscapes bool) int {
	for i := 1; i < len(s); i++ {
		switch {
		case hasEscapes && s[i] == '\\':
			i++
		case s[i] == quote && i+1 < len(s) && s[i+1] == quote:
			i++
		case s[i] == quote:
			return i + 1
		}
	}

	return len(s)
}

func lineLen(s string) int {
	if end := strings.IndexByte(s, '\n'); end >= 0 {
		return end
	}

	return len(s)
}

func blockLen(s string) int {
	depth := 0

	for i := 0; i+1 < len(s); i++ {
		switch s[i : i+2] {
		case "/*":
			depth++
			i++
		case "*/":
			depth--
			i++
		}

		if depth == 0 {
			return i + 1
		}
	}

	return len(s)
}

func dollarLen(s string) int {
	closing := strings.IndexByte(s[1:], '$')
	if closing < 0 {
		return 0
	}

	tag := s[:closing+2]
	if strings.ContainsAny(tag[1:len(tag)-1], " \t\r\n()'\",;") {
		return 0
	}

	if isParameter(tag) {
		return 0
	}

	end := strings.Index(s[len(tag):], tag)
	if end < 0 {
		return len(s)
	}

	return len(tag) + end + len(tag)
}

func isParameter(tag string) bool {
	inner := tag[1 : len(tag)-1]
	if inner == "" {
		return false
	}

	return strings.Trim(inner, "0123456789") == ""
}

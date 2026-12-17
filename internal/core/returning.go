package core

import (
	"fmt"
	"slices"
	"strings"
)

// columnsQuery returns a query with the columns of the statement and no rows, or nothing when there is none.
func (s statement) columnsQuery() string {
	if s.isWrappable() {
		return wrapPlan(s, 0, pagingNone).sql
	}

	return s.returningQuery()
}

// returningQuery reads the RETURNING list from the target table, because running the statement would write.
func (s statement) returningQuery() string {
	if s.isMulti || s.kind != kindWrite {
		return ""
	}

	words := topWords(s.skeleton[:len(s.body)])

	list, hasList := s.between(words, "RETURNING")
	if !hasList {
		return ""
	}

	var target, joined string

	switch s.first {
	case "INSERT":
		target, _ = s.between(words, "INTO", "(", "VALUES", wordSelect, "DEFAULT", "OVERRIDING", "WITH", "TABLE")
	case "UPDATE":
		target, _ = s.between(words, "UPDATE", "SET")
		joined, _ = s.between(words, "FROM", "WHERE", "RETURNING")
	case "DELETE":
		target, _ = s.between(words, "FROM", "USING", "WHERE", "RETURNING")
		joined, _ = s.between(words, "USING", "WHERE", "RETURNING")
	}

	if target == "" {
		return ""
	}

	if joined != "" {
		target += ", " + joined
	}

	return fmt.Sprintf("select %s from %s limit 0", list, target)
}

// word is a keyword, a name or an opening parenthesis outside any parentheses.
type word struct {
	text  string
	start int
	end   int
}

// between returns the text after the first such word up to the next of the stop words, or to the end.
func (s statement) between(words []word, after string, stops ...string) (string, bool) {
	from := -1

	for _, w := range words {
		if from < 0 {
			if w.text == after {
				from = w.end
			}

			continue
		}

		if slices.Contains(stops, w.text) {
			return strings.TrimSpace(s.body[from:w.start]), true
		}
	}

	if from < 0 {
		return "", false
	}

	return strings.TrimSpace(s.body[from:]), true
}

func topWords(skeleton string) []word {
	words := []word{}
	depth := 0

	for i := 0; i < len(skeleton); i++ {
		switch c := skeleton[i]; {
		case c == '(':
			if depth == 0 {
				words = append(words, word{text: "(", start: i, end: i + 1})
			}

			depth++
		case c == ')':
			depth--
		case depth == 0 && isWordByte(c):
			start := i
			for i+1 < len(skeleton) && isWordByte(skeleton[i+1]) {
				i++
			}

			words = append(words, word{text: skeleton[start : i+1], start: start, end: i + 1})
		}
	}

	return words
}

func isWordByte(c byte) bool {
	isLetter := c >= 'A' && c <= 'Z'
	isDigit := c >= '0' && c <= '9'

	return isLetter || isDigit || c == '_' || c == '$' || c >= 0x80
}

package core

import (
	"context"
	"regexp"
	"strconv"
	"time"

	"github.com/malinatrash/pgadmin-bridge/v2/internal/port"
)

const sampleEvery = 20

var ageSite = regexp.MustCompile(`(?i)(\bage\s*(?:\(\s*[\w.]+\s*\))?\s*<=\s*)(\d+)`)

// ageBound finds the "changed in the last N transactions" filters of an incremental catalog query.
func ageBound(sql string) (shape string, bound int64, ok bool) {
	for _, m := range ageSite.FindAllStringSubmatch(sql, -1) {
		n, err := strconv.ParseInt(m[2], 10, 64)
		if err != nil {
			return "", 0, false
		}

		bound, ok = max(bound, n), true
	}

	return ageSite.ReplaceAllString(sql, "${1}?"), bound, ok
}

// incremental answers "what changed since my last look" with nothing when the schema provably did not change.
func (s *Session) incremental(ctx context.Context, stmt statement, shape string, bound int64) (table, string, error) {
	if s.incrementalMark.IsZero() {
		s.incrementalMark = time.Now()
	}

	known, isChecked, err := s.schema(ctx, s.incrementalMark)
	if err != nil {
		return table{}, "", err
	}

	library := s.bridge.catalog
	learned, isKnown := library.recall(shape)
	isProven := isChecked && bound <= known.CheckedXid-known.Since
	isTrusted := isKnown && learned.Confirmed > 0 && !learned.IsRefuted

	if isProven && isTrusted {
		if uses := library.use(shape); uses%sampleEvery != 0 {
			return table{Columns: learned.Columns, IsRowset: true, Rows: []port.Row{}}, viaSkipped, nil
		}
	}

	answer, err := s.buffered(ctx, stmt.sql, port.PriorityBackground)
	if err != nil {
		return table{}, "", err
	}

	if isProven {
		library.learn(shape, answer.Columns, len(answer.Rows) == 0)
	}

	return answer, viaRemote, nil
}

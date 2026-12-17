package core

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/malinatrash/pgadmin-bridge/v2/internal/port"
)

const (
	describePoint = `"pgb_describe"`
	unknownType   = "unknown"
	maxShapes     = 256
)

// Outline is a prepared statement a driver asks about before it has any values.
type Outline struct {
	SQL   string
	Blank string
	Types []string
}

// Shape is what a driver learns about a prepared statement: parameter types and result columns.
type Shape struct {
	Params   []uint32
	Columns  []port.Column
	IsRowset bool
}

// Describe tells the shape of a statement without running it; what cannot be known is left empty.
func (s *Session) Describe(ctx context.Context, outline Outline) Shape {
	s.mu.Lock()
	defer s.mu.Unlock()

	key := outline.SQL + "\x00" + strings.Join(outline.Types, ",")
	if known, ok := s.shapes[key]; ok {
		return known
	}

	stmt := analyze(outline.Blank)
	if s.Tx() == port.TxFailed || !stmt.isPreparable() {
		return Shape{}
	}

	params, cleanup := s.parameterTypes(ctx, outline)
	shape := Shape{Params: params}

	if query := stmt.columnsQuery(); query != "" {
		answer, ok := s.look(ctx, cleanup+query)
		shape.Columns, shape.IsRowset = answer.Columns, ok
	} else if cleanup != "" {
		s.look(ctx, cleanup+"select 1")
	}

	if len(s.shapes) >= maxShapes {
		clear(s.shapes)
	}

	s.shapes[key] = shape

	return shape
}

// parameterTypes lets the server infer the types the driver left open; cleanup drops what that took.
func (s *Session) parameterTypes(ctx context.Context, outline Outline) (types []uint32, cleanup string) {
	if !slices.Contains(outline.Types, unknownType) {
		return nil, ""
	}

	name := s.nextCursor()
	body := analyze(outline.SQL).body
	answer, ok := s.look(ctx, fmt.Sprintf(
		"PREPARE %q (%s) AS %s; SELECT parameter_types::oid[]::text FROM pg_catalog.pg_prepared_statements WHERE name = '%s'",
		name, strings.Join(outline.Types, ", "), body, name,
	))

	if !ok || len(answer.Rows) != 1 {
		return nil, ""
	}

	for part := range strings.SplitSeq(strings.Trim(answer.Rows[0][0].Text, "{}"), ",") {
		oid, err := strconv.ParseUint(part, 10, 32)
		if err != nil {
			return nil, fmt.Sprintf("DEALLOCATE %q; ", name)
		}

		types = append(types, uint32(oid))
	}

	return types, fmt.Sprintf("DEALLOCATE %q; ", name)
}

// look runs a query of the bridge's own, keeping its failure from aborting the client's transaction.
func (s *Session) look(ctx context.Context, sql string) (table, bool) {
	if s.Tx() != port.TxActive {
		answer, err := s.buffered(ctx, sql, port.PriorityInteractive)

		return answer, err == nil && answer.IsRowset
	}

	answer, err := s.buffered(ctx, "SAVEPOINT "+describePoint+"; "+sql, port.PriorityInteractive)
	if err != nil {
		// when even this fails the transaction is lost, which the client learns from its next statement
		_, _ = s.buffered(ctx, "ROLLBACK TO SAVEPOINT "+describePoint, port.PriorityInteractive)

		return table{}, false
	}

	_, err = s.buffered(ctx, "RELEASE SAVEPOINT "+describePoint, port.PriorityInteractive)

	return answer, err == nil && answer.IsRowset
}

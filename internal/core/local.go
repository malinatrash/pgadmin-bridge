package core

import (
	"context"
	"regexp"
	"slices"
	"strings"

	"github.com/malinatrash/pgadmin-bridge/v2/internal/port"
)

const (
	oidName      = 19
	oidInt4      = 23
	oidText      = 25
	oidNameArray = 1003
	statusSet    = "SET"
	encodingKey  = "client_encoding"
	encodingUTF8 = "UTF8"
	isolationKey = "transaction_isolation"
	pathKey      = "search_path"
)

var (
	pingQuery      = regexp.MustCompile(`(?i)^\s*select\s+1\s*;?\s*$`)
	versionQuery   = regexp.MustCompile(`(?i)^\s*select\s+version\s*\(\s*\)\s*;?\s*$`)
	constantQuery  = regexp.MustCompile(`(?i)^\s*select\s+'([^'\\]*)'\s*;?\s*$`)
	showQuery      = regexp.MustCompile(`(?i)^\s*show\s+(\w+)\s*;?\s*$`)
	isolationQuery = regexp.MustCompile(`(?i)^\s*show\s+transaction\s+isolation\s+level\s*;?\s*$`)
	placeQuery     = regexp.MustCompile(`(?i)^\s*select\s+current_database\(\)\s+as\s+(\w+)\s*,` +
		`\s*current_schemas\(\s*false\s*\)\s+as\s+(\w+)\s*;?\s*$`)
	identityQuery = regexp.MustCompile(`(?i)^\s*select\s+current_database\(\)\s*,\s*current_schema\(\)\s*,` +
		`\s*current_user\s*;?\s*$`)
	cosmeticSet = regexp.MustCompile(`(?is)^\s*set\s+(?:session\s+)?(application_name|client_encoding|extra_float_digits)` +
		`\s*(?:=|\bto\b)\s*(.+?)\s*;?\s*$`)
	transientSet = regexp.MustCompile(`(?i)^\s*set\s+(local|transaction|session\s+char)`)
)

var factColumns = []string{
	"current_user",
	"current_schema()",
	"current_schemas(false)::text",
	"current_setting('transaction_isolation')",
	"current_setting('search_path')",
}

// facts is what the session knows about itself without asking the server.
type facts struct {
	database  port.Cell
	user      port.Cell
	schema    port.Cell
	schemas   port.Cell
	isolation port.Cell
	path      port.Cell
	isValid   bool
}

func factsFrom(database port.Cell, cells port.Row) facts {
	return facts{
		database:  database,
		user:      cells[0],
		schema:    cells[1],
		schemas:   cells[2],
		isolation: cells[3],
		path:      cells[4],
		isValid:   true,
	}
}

func oneCell(name string, oid uint32, value port.Cell) table {
	return table{
		Columns:  []port.Column{{Name: name, Type: oid}},
		IsRowset: true,
		Rows:     []port.Row{{value}},
	}
}

// local answers a statement without the server when the answer is already known.
func (s *Session) local(ctx context.Context, stmt statement) (table, bool, error) {
	if answer, ok := s.constant(stmt.sql); ok {
		return answer, true, nil
	}

	ask := factQuestion(stmt.sql)
	if ask == nil {
		return table{}, false, nil
	}

	if !s.facts.isValid {
		if err := s.refreshFacts(ctx); err != nil {
			return table{}, false, err
		}
	}

	return ask(s.facts), true, nil
}

// constant answers what does not depend on the state of the session.
func (s *Session) constant(sql string) (table, bool) {
	if pingQuery.MatchString(sql) {
		return oneCell("?column?", oidInt4, port.Text("1")), true
	}

	if versionQuery.MatchString(sql) {
		return oneCell("version", oidText, port.Text(s.version)), true
	}

	if m := constantQuery.FindStringSubmatch(sql); m != nil {
		return oneCell("?column?", oidText, port.Text(m[1])), true
	}

	if m := cosmeticSet.FindStringSubmatch(sql); m != nil {
		if strings.EqualFold(m[1], "application_name") {
			name := strings.Trim(strings.TrimSpace(m[2]), `'"`)
			s.gauge.application.Store(&name)
		}

		return table{Status: statusSet}, true
	}

	return s.shown(sql)
}

// shown answers SHOW for the settings reported at connect that this session did not change.
func (s *Session) shown(sql string) (table, bool) {
	m := showQuery.FindStringSubmatch(sql)
	if m == nil || s.hasHiddenSettings {
		return table{}, false
	}

	name := strings.ToLower(m[1])
	isChanged := slices.ContainsFunc(s.sets, func(set string) bool { return setVariable(set) == name })

	if name == encodingKey && !isChanged {
		return oneCell(name, oidText, port.Text(encodingUTF8)), true
	}

	for key, value := range s.params {
		if strings.ToLower(key) == name && !isChanged {
			return oneCell(name, oidText, port.Text(value)), true
		}
	}

	return table{}, false
}

// factQuestion returns how to answer a statement from the session facts, or nil.
func factQuestion(sql string) func(facts) table {
	if isolationQuery.MatchString(sql) {
		return func(f facts) table { return oneCell(isolationKey, oidText, f.isolation) }
	}

	if m := showQuery.FindStringSubmatch(sql); m != nil {
		return shownFact(strings.ToLower(m[1]))
	}

	if m := placeQuery.FindStringSubmatch(sql); m != nil {
		return func(f facts) table {
			return table{
				Columns:  []port.Column{{Name: m[1], Type: oidName}, {Name: m[2], Type: oidNameArray}},
				IsRowset: true,
				Rows:     []port.Row{{f.database, f.schemas}},
			}
		}
	}

	if identityQuery.MatchString(sql) {
		return identity
	}

	return nil
}

func shownFact(name string) func(facts) table {
	switch name {
	case isolationKey:
		return func(f facts) table { return oneCell(name, oidText, f.isolation) }
	case pathKey:
		return func(f facts) table { return oneCell(name, oidText, f.path) }
	default:
		return nil
	}
}

func identity(f facts) table {
	return table{
		Columns: []port.Column{
			{Name: "current_database", Type: oidName},
			{Name: "current_schema", Type: oidName},
			{Name: "current_user", Type: oidName},
		},
		IsRowset: true,
		Rows:     []port.Row{{f.database, f.schema, f.user}},
	}
}

// refreshFacts asks the server who and where the session is.
func (s *Session) refreshFacts(ctx context.Context) error {
	if s.backend == nil {
		return s.attach(ctx)
	}

	query := "select current_database(), " + strings.Join(factColumns, ", ")

	answer, err := s.buffered(ctx, query, port.PriorityInteractive)
	if err != nil {
		return err
	}

	if len(answer.Rows) == 1 && len(answer.Rows[0]) == len(factColumns)+1 {
		s.facts = factsFrom(answer.Rows[0][0], answer.Rows[0][1:])
	}

	return nil
}

// setVariable returns the setting a SET statement changes.
func setVariable(sql string) string {
	words := strings.Fields(strings.ToLower(strings.ReplaceAll(sql, "=", " = ")))
	if len(words) > 2 && words[1] == "session" {
		words = words[1:]
	}

	if len(words) < 2 {
		return ""
	}

	return strings.TrimRight(words[1], ";")
}

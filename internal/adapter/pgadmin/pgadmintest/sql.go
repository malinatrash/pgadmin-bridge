package pgadmintest

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

const (
	oidBool        = 16
	oidInt8        = 20
	oidInt4        = 23
	oidText        = 25
	oidFloat8      = 701
	oidInt4Array   = 1007
	oidDate        = 1082
	oidTimestampTZ = 1184
	oidNumeric     = 1700
	oidUUID        = 2950
)

var (
	wrapped  = regexp.MustCompile(`(?is)^select \* from \(\n(.*)\n\) "pgb" limit (\d+)$`)
	declared = regexp.MustCompile(`(?is)^declare "(\w+)" no scroll cursor for (.*)$`)
	moved    = regexp.MustCompile(`(?i)^move forward (\d+) in "(\w+)"$`)
	fetched  = regexp.MustCompile(`(?i)^fetch forward (\d+) from "(\w+)"$`)
	closed   = regexp.MustCompile(`(?i)^close "(\w+)"$`)
	setting  = regexp.MustCompile(`(?is)^set\s+(\w+)\s*(?:=|to)\s*(.*)$`)
	aged     = regexp.MustCompile(`(?i)age\([\w.]+\)\s*<=\s*(\d+)`)
)

// column is how pgAdmin describes a result column.
type column struct {
	Name        string `json:"name"`
	DisplayName string `json:"display_name,omitempty"`
	Type        int    `json:"type_code"`
}

// outcome is the result of one statement.
type outcome struct {
	columns []column
	rows    [][]any
	status  string
	notices string
	failure string
}

type cursor struct {
	columns []column
	rows    [][]any
}

// tool is one Query Tool of the fake.
type tool struct {
	database   string
	path       string
	sql        string
	polled     int
	tx         int
	rest       [][]any
	all        [][]any
	cursors    map[string]*cursor
	isCanceled bool
}

func newTool(database string) *tool {
	return &tool{database: database, path: `"$user", public`, cursors: map[string]*cursor{}}
}

// run executes the batch the way PostgreSQL does and returns the result of its last statement.
func (t *tool) run(f *Fake) outcome {
	var last outcome

	for statement := range strings.SplitSeq(strings.TrimRight(strings.TrimSpace(t.sql), ";"), ";") {
		last = t.eval(f, strings.TrimSpace(statement))
		if last.failure != "" {
			if t.tx == txActive {
				t.tx = txFailed
			}

			return last
		}
	}

	return last
}

func (t *tool) eval(f *Fake, sql string) outcome {
	lower := strings.ToLower(sql)

	switch {
	case lower == "begin":
		t.tx = txActive

		return outcome{status: "BEGIN"}
	case lower == "commit" || lower == "rollback":
		t.tx, t.cursors = txIdle, map[string]*cursor{}

		return outcome{status: strings.ToUpper(lower)}
	case strings.HasPrefix(lower, "savepoint "), strings.HasPrefix(lower, "release savepoint "):
		return outcome{status: strings.ToUpper(strings.Fields(lower)[0])}
	case strings.HasPrefix(lower, "rollback to savepoint "):
		t.tx = txActive

		return outcome{status: "ROLLBACK"}
	case strings.HasPrefix(lower, "set "):
		return t.set(sql)
	case strings.HasPrefix(lower, "echo "):
		return rowset([]column{{Name: "sql", Type: oidText}}, [][]any{{t.sql}})
	default:
		return t.query(f, sql)
	}
}

func (t *tool) set(sql string) outcome {
	if m := setting.FindStringSubmatch(sql); m != nil && strings.EqualFold(m[1], "search_path") {
		t.path = strings.TrimSpace(m[2])
	}

	return outcome{status: "SET"}
}

// query answers what reads rows: cursors, the bridge's wrapper and the canned selects.
func (t *tool) query(f *Fake, sql string) outcome {
	if m := wrapped.FindStringSubmatch(sql); m != nil {
		inner := t.eval(f, strings.TrimSpace(m[1]))
		limit, _ := strconv.Atoi(m[2])

		if inner.failure == "" && len(inner.rows) > limit {
			inner.rows = inner.rows[:limit]
		}

		return inner
	}

	if m := declared.FindStringSubmatch(sql); m != nil {
		inner := t.eval(f, strings.TrimSpace(m[2]))
		if inner.failure != "" {
			return inner
		}

		t.cursors[m[1]] = &cursor{columns: inner.columns, rows: inner.rows}

		return outcome{status: "DECLARE CURSOR"}
	}

	if m := closed.FindStringSubmatch(sql); m != nil {
		delete(t.cursors, m[1])

		return outcome{status: "CLOSE CURSOR"}
	}

	if m := moved.FindStringSubmatch(sql); m != nil {
		return t.advance(m[2], m[1], false)
	}

	if m := fetched.FindStringSubmatch(sql); m != nil {
		return t.advance(m[2], m[1], true)
	}

	return t.canned(f, sql)
}

func (t *tool) advance(name, count string, isFetch bool) outcome {
	open, isOpen := t.cursors[name]
	if !isOpen {
		return outcome{failure: fmt.Sprintf("ERROR:  cursor \"%s\" does not exist\nSQL state: 34000", name)}
	}

	n, _ := strconv.Atoi(count)
	n = min(n, len(open.rows))
	rows := open.rows[:n]
	open.rows = open.rows[n:]

	if !isFetch {
		return outcome{status: fmt.Sprintf("MOVE %d", n)}
	}

	return rowset(open.columns, rows)
}

// canned answers the statements the tests use, by how they start.
func (t *tool) canned(f *Fake, sql string) outcome {
	lower := strings.ToLower(sql)

	switch {
	case strings.HasPrefix(lower, "select current_database(), version()"):
		return t.probe(f, strings.Contains(lower, "txid_snapshot_xmax"))
	case strings.HasPrefix(lower, "select current_database(), current_user"):
		return rowset(textColumns(6), [][]any{append([]any{t.database}, t.facts()...)})
	case strings.HasPrefix(lower, "select (select concat("):
		return rowset(textColumns(2), [][]any{{f.mark, strconv.FormatInt(f.xid, 10)}})
	case strings.HasPrefix(lower, "select typed"):
		return typed()
	case strings.HasPrefix(lower, "select two"):
		return two(lower, f)
	case strings.HasPrefix(lower, "select empty"):
		return rowset([]column{{Name: "id", Type: oidInt8}}, [][]any{})
	case strings.HasPrefix(lower, "select many"):
		return many()
	case strings.HasPrefix(lower, "select * from nope"):
		return outcome{failure: missingTable}
	case strings.HasPrefix(lower, "update"):
		return outcome{status: "UPDATE 3"}
	case strings.HasPrefix(lower, "do"):
		return outcome{status: "NOTICE:  hello\nDO", notices: "NOTICE:  hello\n"}
	case strings.HasPrefix(lower, "select txid_current"):
		return rowset(textColumns(1), [][]any{{strconv.FormatInt(f.xid, 10)}})
	case strings.HasPrefix(lower, "create"):
		f.changeSchema()

		return outcome{status: "CREATE TABLE"}
	default:
		return outcome{status: "UNKNOWN " + lower}
	}
}

func (t *tool) probe(f *Fake, hasMark bool) outcome {
	row := []any{t.database, "PostgreSQL 16.4 (fake)", "16.4", "UTF8", "ISO, MDY", "UTC", "on", "on"}
	row = append(row, t.facts()...)

	if hasMark {
		row = append(row, f.mark, strconv.FormatInt(f.xid, 10))
	}

	return rowset(textColumns(len(row)), [][]any{row})
}

func (t *tool) facts() []any {
	schema := strings.Trim(strings.Split(t.path, ",")[len(strings.Split(t.path, ","))-1], ` "'`)

	return []any{"fake", schema, "{" + schema + "}", "read committed", t.path}
}

// two returns two rows; an incremental catalog query returns them only when the schema changed recently enough.
func two(lower string, f *Fake) outcome {
	columns := []column{
		{Name: "n", Type: oidInt4},
		{Name: "a", Type: oidBool},
		{Name: "a-2", DisplayName: "a", Type: oidText},
	}

	if m := aged.FindStringSubmatch(lower); m != nil {
		if bound, _ := strconv.ParseInt(m[1], 10, 64); f.xid-f.changedAt > bound {
			return rowset(columns, [][]any{})
		}
	}

	return rowset(columns, [][]any{{1, true, nil}, {2, false, "x"}})
}

func typed() outcome {
	columns := []column{
		{Name: "i", Type: oidInt4},
		{Name: "b", Type: oidInt8},
		{Name: "f", Type: oidFloat8},
		{Name: "ok", Type: oidBool},
		{Name: "n", Type: oidNumeric},
		{Name: "d", Type: oidDate},
		{Name: "ts", Type: oidTimestampTZ},
		{Name: "u", Type: oidUUID},
		{Name: "arr", Type: oidInt4Array},
	}
	row := []any{
		7, int64(9007199254740993), 1.5, true, "-123.4500", "2024-02-29",
		"2026-10-21 12:00:00.5+05", "123e4567-e89b-12d3-a456-426614174000", "{1,2}",
	}

	return rowset(columns, [][]any{row})
}

func many() outcome {
	rows := make([][]any, 0, Many)
	for n := 1; n <= Many; n++ {
		rows = append(rows, []any{n})
	}

	return rowset([]column{{Name: "n", Type: oidInt4}}, rows)
}

func rowset(columns []column, rows [][]any) outcome {
	return outcome{columns: columns, rows: rows}
}

func textColumns(count int) []column {
	columns := make([]column, 0, count)
	for i := range count {
		columns = append(columns, column{Name: fmt.Sprintf("c%d", i), Type: oidText})
	}

	return columns
}

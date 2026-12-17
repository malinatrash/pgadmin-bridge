package core

import (
	"regexp"
	"strings"

	"github.com/malinatrash/pgadmin-bridge/v2/internal/sqltext"
)

type kind uint8

const (
	kindUnknown kind = iota
	kindRead
	kindWrite
	kindTx
	kindSet
	kindOther
)

var (
	firstWord    = regexp.MustCompile(`^[\s(]*([A-Z_]+)`)
	secondStmt   = regexp.MustCompile(`;\s*\S`)
	writeWords   = regexp.MustCompile(`\b(INSERT|UPDATE|DELETE|MERGE|INTO)\b`)
	lockWords    = regexp.MustCompile(`\bFOR\s+(UPDATE|SHARE|NO\s+KEY|KEY\s+SHARE)\b`)
	configWords  = regexp.MustCompile(`\bSET_CONFIG\b`)
	settingWords = regexp.MustCompile(`\b(SET|RESET|DISCARD|DO|CALL)\b`)
	discardAll   = regexp.MustCompile(`^\s*DISCARD\s+ALL\b`)
	txidWords    = regexp.MustCompile(`\b(TXID_\w+|PG_CURRENT_XACT_ID\w*|PG_CURRENT_SNAPSHOT|PG_LOCKS)\b`)
	catalogWords = regexp.MustCompile(`(?i)\b(pg_catalog\.|information_schema\.|pg_(class|namespace|attribute|attrdef` +
		`|type|proc|constraint|index|description|shdescription|database|roles|authid|user|tablespace|am|collation` +
		`|enum|range|extension|depend|trigger|rewrite|inherits|language|operator|opclass|opfamily|cast|conversion` +
		`|settings|available_extensions|policy|publication|subscription|sequence|partitioned_table|foreign_\w+` +
		`|event_trigger|aggregate|get_\w+|table_is_visible|\w+_is_visible)\b)`)
	volatileWords = regexp.MustCompile(`(?i)\b(pg_stat\w*|pg_lock\w*|pg_sleep\w*|nextval|setval|now|current_timestamp` +
		`|clock_timestamp|statement_timestamp|transaction_timestamp|pg_backend_pid|txid_\w+|pg_current_\w+` +
		`|pg_last_\w+|random|gen_random_uuid|pg_advisory\w*|pg_try_advisory\w*|pg_notify|pg_cancel_backend` +
		`|pg_terminate_backend|pg_reload_conf|pg_rotate_logfile|pg_is_in_recovery|pg_postmaster_start_time` +
		`|pg_conf_load_time|pg_blocking_pids|pg_cursors|pg_prepared_\w+|pg_listening_channels|pg_relation_size` +
		`|pg_total_relation_size|pg_table_size|pg_indexes_size|pg_database_size|pg_tablespace_size|pg_size_pretty` +
		`|txid|current_setting|set_config|for\s+(update|share|no key)|into|insert|update|delete|create|alter|drop` +
		`|truncate|grant|revoke|lock|copy|call|do|refresh|vacuum|analyze|cluster|reindex|listen|notify|execute` +
		`|prepare|deallocate|declare|fetch|move)\b`)
)

var kinds = map[string]kind{
	wordSelect: kindRead, "WITH": kindRead, "TABLE": kindRead, "VALUES": kindRead,
	"SHOW": kindRead, "EXPLAIN": kindRead, "FETCH": kindRead, "MOVE": kindRead,
	"INSERT": kindWrite, "UPDATE": kindWrite, "DELETE": kindWrite, "MERGE": kindWrite, "COPY": kindWrite,
	"BEGIN": kindTx, "START": kindTx, "COMMIT": kindTx, "END": kindTx, "ROLLBACK": kindTx,
	"ABORT": kindTx, "SAVEPOINT": kindTx, "RELEASE": kindTx,
	"SET": kindSet, "RESET": kindSet, "DISCARD": kindSet,
}

// statement is one client statement with what the bridge needs to know about it.
type statement struct {
	sql      string
	skeleton string
	body     string
	first    string
	kind     kind
	isMulti  bool
}

func analyze(sql string) statement {
	skeleton := sqltext.Skeleton(sql)
	stmt := statement{sql: sql, skeleton: skeleton, kind: kindOther}
	stmt.body = sql[:len(strings.TrimRight(skeleton, "; \t\r\n"))]
	stmt.isMulti = secondStmt.MatchString(skeleton)

	if m := firstWord.FindStringSubmatch(skeleton); m != nil {
		stmt.first = m[1]
	}

	if known, ok := kinds[stmt.first]; ok && !stmt.isMulti {
		stmt.kind = known
	}

	return stmt
}

// isQuery reports a statement that reads tables or makes rows up.
func (s statement) isQuery() bool {
	return s.first == wordSelect || s.first == "WITH" || s.first == "TABLE" || s.first == "VALUES"
}

// isWrappable reports whether the statement can be read through a subquery or a cursor.
func (s statement) isWrappable() bool {
	isPlain := !s.isMulti && !writeWords.MatchString(s.skeleton) && !lockWords.MatchString(s.skeleton)

	return s.isQuery() && isPlain
}

// isPreparable reports whether the server can tell the shape of the statement without running it.
func (s statement) isPreparable() bool {
	isWrite := s.kind == kindWrite && s.first != "COPY"

	return !s.isMulti && (isWrite || s.isQuery())
}

// changesSession reports whether settings such as the search path may differ afterwards.
func (s statement) changesSession() bool {
	isStateful := s.kind == kindTx || s.kind == kindSet || s.kind == kindOther

	return isStateful || configWords.MatchString(s.skeleton)
}

// hidesSettings reports whether it may change settings in a way the bridge cannot name and replay.
func (s statement) hidesSettings() bool {
	isBlock := s.first == "DO" || s.first == "CALL"
	isMixed := s.isMulti && settingWords.MatchString(s.skeleton)

	return isBlock || isMixed || configWords.MatchString(s.skeleton)
}

// changesCatalog reports whether the schema may differ afterwards.
func (s statement) changesCatalog() bool {
	return s.kind == kindOther || s.first == "COMMIT" || s.first == "END"
}

// readsTxid reports whether the client learns a transaction id from the statement.
func (s statement) readsTxid() bool {
	return txidWords.MatchString(s.skeleton)
}

// isCatalogRead reports a read-only statement over the system catalogs with nothing volatile in it.
func (s statement) isCatalogRead() bool {
	text := strings.TrimRight(strings.TrimSpace(s.sql), ";")
	isQuery := s.first == wordSelect || s.first == "WITH"
	isSingle := !strings.Contains(text, ";")

	return isQuery && isSingle && catalogWords.MatchString(text) && !volatileWords.MatchString(text)
}

// touchesCatalog reports a statement an IDE sends on its own, which may wait behind the user's.
func (s statement) touchesCatalog() bool {
	return s.kind == kindRead && catalogWords.MatchString(s.sql)
}

package core

import "testing"

func TestAnalyze(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		sql      string
		first    string
		kind     kind
		body     string
		expected bool
	}{
		{name: "select", sql: "select 1;", first: "SELECT", kind: kindRead, body: "select 1"},
		{name: "leading comment", sql: "/* x */ select 1 -- tail\n", first: "SELECT", kind: kindRead, body: "/* x */ select 1"},
		{name: "parenthesized", sql: "(select 1) union (select 2)", first: "SELECT", kind: kindRead},
		{name: "insert", sql: "insert into t values (1)", first: "INSERT", kind: kindWrite},
		{name: "begin", sql: "BEGIN", first: "BEGIN", kind: kindTx},
		{name: "set", sql: "set search_path to app", first: "SET", kind: kindSet},
		{name: "ddl", sql: "create table t ()", first: "CREATE", kind: kindOther},
		{name: "literal at the end", sql: "select a from t where b = 'paid' ;", first: "SELECT", kind: kindRead, body: "select a from t where b = 'paid'"},
		{name: "quoted name at the end", sql: `select a from "T" -- x`, first: "SELECT", kind: kindRead, body: `select a from "T"`},
		{name: "dollar quote at the end", sql: "select $$x$$;", first: "SELECT", kind: kindRead, body: "select $$x$$"},
		{name: "two statements", sql: "select 1; select 2", first: "SELECT", kind: kindOther, expected: true},
		{name: "semicolon in a literal", sql: "select ';' ; ", first: "SELECT", kind: kindRead},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := analyze(tt.sql)
			if got.first != tt.first || got.kind != tt.kind || got.isMulti != tt.expected {
				t.Errorf("analyze(%q) = first %q kind %d multi %v", tt.sql, got.first, got.kind, got.isMulti)
			}

			if tt.body != "" && got.body != tt.body {
				t.Errorf("analyze(%q).body = %q, want %q", tt.sql, got.body, tt.body)
			}
		})
	}
}

func TestStatement_isWrappable(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		sql      string
		expected bool
	}{
		{name: "select", sql: "select * from t", expected: true},
		{name: "with", sql: "with x as (select 1) select * from x", expected: true},
		{name: "values", sql: "values (1), (2)", expected: true},
		{name: "table", sql: "table t", expected: true},
		{name: "keyword inside a literal", sql: "select 'update' from t", expected: true},
		{name: "column that looks like a keyword", sql: "select update_rule from t", expected: true},
		{name: "select into", sql: "select * into copy from t", expected: false},
		{name: "for update", sql: "select * from t for update", expected: false},
		{name: "for no key update", sql: "select * from t for no key update", expected: false},
		{name: "writing cte", sql: "with x as (delete from t returning *) select * from x", expected: false},
		{name: "two statements", sql: "select 1; select 2", expected: false},
		{name: "show", sql: "show search_path", expected: false},
		{name: "explain", sql: "explain select 1", expected: false},
		{name: "update returning", sql: "update t set a = 1 returning *", expected: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := analyze(tt.sql).isWrappable(); got != tt.expected {
				t.Errorf("isWrappable(%q) = %v, want %v", tt.sql, got, tt.expected)
			}
		})
	}
}

func TestStatement_changesSession(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		sql      string
		expected bool
	}{
		{name: "select", sql: "select 1", expected: false},
		{name: "update", sql: "update t set a = 1", expected: false},
		{name: "set", sql: "set search_path to app", expected: true},
		{name: "reset", sql: "reset all", expected: true},
		{name: "rollback", sql: "rollback", expected: true},
		{name: "set_config in a select", sql: "select set_config('search_path', 'app', false)", expected: true},
		{name: "set_config in a literal", sql: "select 'set_config'", expected: false},
		{name: "ddl", sql: "create schema app", expected: true},
		{name: "procedure", sql: "call work()", expected: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := analyze(tt.sql).changesSession(); got != tt.expected {
				t.Errorf("changesSession(%q) = %v, want %v", tt.sql, got, tt.expected)
			}
		})
	}
}

func TestStatement_changesCatalog(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		sql      string
		expected bool
	}{
		{name: "select", sql: "select 1", expected: false},
		{name: "insert", sql: "insert into t values (1)", expected: false},
		{name: "begin", sql: "begin", expected: false},
		{name: "commit", sql: "commit", expected: true},
		{name: "create", sql: "create table t ()", expected: true},
		{name: "alter", sql: "alter table t add c int", expected: true},
		{name: "anonymous block", sql: "do $$ begin end $$", expected: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := analyze(tt.sql).changesCatalog(); got != tt.expected {
				t.Errorf("changesCatalog(%q) = %v, want %v", tt.sql, got, tt.expected)
			}
		})
	}
}

func TestStatement_isCatalogRead(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		sql      string
		expected bool
	}{
		{name: "catalog table", sql: "select relname from pg_catalog.pg_class", expected: true},
		{name: "unqualified catalog", sql: "select * from pg_namespace", expected: true},
		{name: "information schema", sql: "select * from information_schema.tables", expected: true},
		{name: "user table", sql: "select * from orders", expected: false},
		{name: "statistics", sql: "select * from pg_stat_activity", expected: false},
		{name: "current transaction", sql: "select txid_current() from pg_class", expected: false},
		{name: "settings function", sql: "select current_setting('x') from pg_class", expected: false},
		{name: "show", sql: "show search_path", expected: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := analyze(tt.sql).isCatalogRead(); got != tt.expected {
				t.Errorf("isCatalogRead(%q) = %v, want %v", tt.sql, got, tt.expected)
			}
		})
	}
}

func TestStatement_readsTxid(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		sql      string
		expected bool
	}{
		{name: "current txid", sql: "select txid_current()", expected: true},
		{name: "new name", sql: "select pg_current_xact_id()", expected: true},
		{name: "oldest lock", sql: "select transactionid from pg_catalog.pg_locks", expected: true},
		{name: "plain select", sql: "select 1", expected: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := analyze(tt.sql).readsTxid(); got != tt.expected {
				t.Errorf("readsTxid(%q) = %v, want %v", tt.sql, got, tt.expected)
			}
		})
	}
}

func TestStatement_hidesSettings(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		sql      string
		expected bool
	}{
		{name: "plain set is tracked", sql: "set search_path to app", expected: false},
		{name: "set in a batch", sql: "set search_path to app; select 1", expected: true},
		{name: "batch without settings", sql: "select 1; select 2", expected: false},
		{name: "set_config", sql: "select set_config('search_path', 'app', false)", expected: true},
		{name: "anonymous block", sql: "do $$ begin end $$", expected: true},
		{name: "procedure", sql: "call work()", expected: true},
		{name: "ddl", sql: "alter table t alter c set not null", expected: false},
		{name: "update", sql: "update t set a = 1", expected: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := analyze(tt.sql).hidesSettings(); got != tt.expected {
				t.Errorf("hidesSettings(%q) = %v, want %v", tt.sql, got, tt.expected)
			}
		})
	}
}

func TestSetVariable(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		sql      string
		expected string
	}{
		{name: "to", sql: "SET search_path TO app", expected: "search_path"},
		{name: "equals without spaces", sql: "set DateStyle='ISO'", expected: "datestyle"},
		{name: "session", sql: "SET SESSION TimeZone = 'UTC'", expected: "timezone"},
		{name: "reset", sql: "RESET search_path;", expected: "search_path"},
		{name: "nothing", sql: "set", expected: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := setVariable(tt.sql); got != tt.expected {
				t.Errorf("setVariable(%q) = %q, want %q", tt.sql, got, tt.expected)
			}
		})
	}
}

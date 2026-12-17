package app_test

import (
	"testing"

	"github.com/malinatrash/pgadmin-bridge/v2/internal/adapter/pgadmin/pgadmintest"
	"github.com/malinatrash/pgadmin-bridge/v2/internal/config"
)

const (
	catalogQuery     = "select two from pg_catalog.pg_class"
	incrementalQuery = "select two from pg_catalog.pg_class T where pg_catalog.age(T.xmin) <= 50"
	fingerprintStart = "select (select concat("
)

func cached(file *config.File) {
	file.Cache = 60
}

func skipping(file *config.File) {
	file.Cache, file.CanSkipUnchanged = 60, true
}

func TestApp_CatalogCacheAndCoalescing(t *testing.T) {
	t.Parallel()

	s := start(t, cached)
	first, second := s.connect(), s.connect()

	expect(t, "rows for the second client", texts(second.Query(catalogQuery).Rows), texts(first.Query(catalogQuery).Rows))
	expect(t, "statements for two identical catalog queries", s.started(catalogQuery), 1)

	state, _ := s.api("/api/state", nil)["cache"].(map[string]any)
	expect(t, "cache hits", state["hits"], 1)
	expect(t, "cache misses", state["misses"], 1)

	expect(t, "kinds of a volatile catalog query", first.Query("select two from pg_stat_activity").Kinds, "TDDCZ")

	state, _ = s.api("/api/state", nil)["cache"].(map[string]any)
	expect(t, "cache misses after a volatile query", state["misses"], 1)
}

func TestApp_CatalogCacheIsDroppedByDDL(t *testing.T) {
	t.Parallel()

	s := start(t, cached)
	client := s.connect()
	client.Query(catalogQuery)
	client.Query(catalogQuery)
	expect(t, "statements while the schema is the same", s.started(catalogQuery), 1)
	expect(t, "schema checks while it was just read", s.started(fingerprintStart), 0)

	client.Query("create table fresh ()")
	client.Query(catalogQuery)
	expect(t, "schema checks after ddl", s.started(fingerprintStart), 1)
	expect(t, "statements after ddl", s.started(catalogQuery), 2)

	client.Query(catalogQuery)
	expect(t, "statements once the new schema is cached", s.started(catalogQuery), 2)
}

func TestApp_CatalogCacheSurvivesRestart(t *testing.T) {
	t.Parallel()

	fake := pgadmintest.New(t, pgadmintest.Server{ID: 7, Label: "main", Database: "postgres"})
	dir := t.TempDir()

	before := startOn(t, fake, dir, cached)
	before.connect().Query(catalogQuery)
	before.stop()

	after := startOn(t, fake, dir, cached)
	expect(t, "rows from the saved cache", len(after.connect().Query(catalogQuery).Rows), 2)
	expect(t, "statements over both runs", after.started(catalogQuery), 1)

	fake.ChangeSchema()

	changed := startOn(t, fake, t.TempDir(), cached)
	changed.connect().Query(catalogQuery)
	expect(t, "statements once the schema changed", changed.started(catalogQuery), 2)
}

func TestApp_UnchangedIncrementalIntrospectionIsSkipped(t *testing.T) {
	t.Parallel()

	s := start(t, skipping)
	client := s.connect()

	round := func(advance int64) [][]string {
		s.fake.Advance(advance)
		client.Query("select txid_current()")

		return texts(client.Query(incrementalQuery).Rows)
	}

	expect(t, "rows of the round the bridge learns the query in", len(round(100)), 0)
	expect(t, "statements while learning", s.started(incrementalQuery), 1)

	expect(t, "rows once nothing changed", len(round(100)), 0)
	expect(t, "statements once the bridge trusts the query", s.started(incrementalQuery), 1)
	expect(t, "kinds of an answer without pgAdmin", client.Query(incrementalQuery).Kinds, "TCZ")

	s.fake.ChangeSchema()
	expect(t, "rows after the schema changed", len(round(0)), 2)
	expect(t, "statements after the schema changed", s.started(incrementalQuery), 2)

	expect(t, "rows while the change is still recent", len(round(10)), 2)
	expect(t, "statements while the change is recent", s.started(incrementalQuery), 3)
}

func TestApp_IncrementalIntrospectionIsNotSkippedByDefault(t *testing.T) {
	t.Parallel()

	s := start(t, cached)
	client := s.connect()

	for range 3 {
		s.fake.Advance(100)
		client.Query("select txid_current()")
		client.Query(incrementalQuery)
	}

	expect(t, "statements with skipping off", s.started(incrementalQuery), 3)
}

func TestApp_CatalogCacheIsNotUsedWithHiddenSettings(t *testing.T) {
	t.Parallel()

	s := start(t, cached)
	client := s.connect()
	client.Query(catalogQuery)

	client.Query("begin")
	client.Query("set search_path to app")
	client.Query("commit")
	client.Query(catalogQuery)
	client.Query(catalogQuery)
	expect(t, "statements once the search path changed inside a transaction", s.started(catalogQuery), 3)

	s.connect().Query(catalogQuery)
	expect(t, "statements for a client that changed nothing", s.started(catalogQuery), 3)
}

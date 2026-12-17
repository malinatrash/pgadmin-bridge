package core

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/malinatrash/pgadmin-bridge/v2/internal/port"
)

type memory struct {
	mu    sync.Mutex
	files map[string][]byte
}

func newMemory() *memory {
	return &memory{files: map[string][]byte{}}
}

func (m *memory) Read(name string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	data, ok := m.files[name]
	if !ok {
		return nil, port.ErrNotFound
	}

	return data, nil
}

func (m *memory) Write(name string, data []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.files[name] = data

	return nil
}

func isFlying(library *catalog, key cacheKey) bool {
	library.mu.Lock()
	defer library.mu.Unlock()

	_, isUp := library.flights[key]

	return isUp
}

func answerOf(value string) table {
	return table{
		Columns:  []port.Column{{Name: "v", Type: oidText}},
		IsRowset: true,
		Rows:     []port.Row{{port.Text(value), port.Null()}},
	}
}

func TestCatalog_do(t *testing.T) {
	t.Parallel()

	key := cacheKey{Scope: port.Scope{Instance: "i", Server: 1, Database: "d"}, SQL: "select 1"}
	runs := 0
	fetch := func() (table, error) {
		runs++

		return answerOf("fresh"), nil
	}

	library := newCatalog()

	steps := []struct {
		name     string
		mark     string
		maxAge   time.Duration
		expected int
	}{
		{name: "first ask runs", mark: "m1", maxAge: time.Hour, expected: 1},
		{name: "same schema is served from memory", mark: "m1", maxAge: time.Hour, expected: 1},
		{name: "changed schema runs again", mark: "m2", maxAge: time.Hour, expected: 2},
		{name: "the old schema is forgotten", mark: "m1", maxAge: time.Hour, expected: 3},
		{name: "too old runs again", mark: "m1", maxAge: 0, expected: 4},
	}

	for _, step := range steps {
		if _, err := library.do(key, step.mark, step.maxAge, fetch); err != nil {
			t.Fatal(err)
		}

		if runs != step.expected {
			t.Errorf("%s: fetched %d times, want %d", step.name, runs, step.expected)
		}
	}
}

func TestCatalog_doSharesOneFlight(t *testing.T) {
	t.Parallel()

	library := newCatalog()
	key := cacheKey{SQL: "select 1"}
	release := make(chan struct{})

	var runs atomic.Int32

	fetch := func() (table, error) {
		runs.Add(1)
		<-release

		return answerOf("shared"), nil
	}

	var asking sync.WaitGroup

	for range 5 {
		asking.Go(func() {
			if answer, err := library.do(key, "m", time.Hour, fetch); err != nil || answer.Rows[0][0].Text != "shared" {
				t.Errorf("do = %v, %v", answer, err)
			}
		})
	}

	for !isFlying(library, key) {
		time.Sleep(time.Millisecond)
	}

	close(release)
	asking.Wait()

	if runs.Load() > 2 {
		t.Errorf("fetched %d times for five askers at once", runs.Load())
	}
}

func TestCatalog_doRunsAgainForFollowersOfAFailure(t *testing.T) {
	t.Parallel()

	library := newCatalog()
	key := cacheKey{SQL: "select 1"}
	failure := errors.New("backend lost")
	runs := 0

	if _, err := library.do(key, "m", time.Hour, func() (table, error) { return table{}, failure }); !errors.Is(err, failure) {
		t.Errorf("do = %v, want the failure of the fetch", err)
	}

	if _, err := library.do(key, "m", time.Hour, func() (table, error) {
		runs++

		return answerOf("ok"), nil
	}); err != nil || runs != 1 {
		t.Errorf("after a failure do = %v with %d runs, want a fresh fetch", err, runs)
	}
}

func TestCatalog_observe(t *testing.T) {
	t.Parallel()

	scope := port.Scope{Instance: "i", Server: 1, Database: "d"}
	library := newCatalog()

	library.observe(scope, "m1", 100)
	library.observe(scope, "m1", 180)

	if known := library.view(scope); known.Since != 100 || known.CheckedXid != 180 {
		t.Errorf("unchanged schema is known since %d, checked at %d", known.Since, known.CheckedXid)
	}

	library.observe(scope, "m2", 200)

	if known := library.view(scope); known.Since != 200 || known.Mark != "m2" {
		t.Errorf("changed schema is known since %d as %q", known.Since, known.Mark)
	}

	library.expire(scope)

	if known := library.view(scope); !known.CheckedAt.IsZero() || known.Since != 200 {
		t.Errorf("an expired schema keeps checked_at %v, since %d", known.CheckedAt, known.Since)
	}
}

func TestCatalog_saveAndLoad(t *testing.T) {
	t.Parallel()

	scope := port.Scope{Instance: "i", Server: 1, Database: "d"}
	key := cacheKey{Scope: scope, Sets: "SET x", SQL: "select 1"}
	storage := newMemory()

	saved := newCatalog()
	saved.observe(scope, "m1", 100)
	saved.learn("shape", []port.Column{{Name: "id", Type: oidInt4}}, true)

	if _, err := saved.do(key, "m1", time.Hour, func() (table, error) { return answerOf("kept"), nil }); err != nil {
		t.Fatal(err)
	}

	if err := saved.save(storage); err != nil {
		t.Fatal(err)
	}

	loaded := newCatalog()
	if err := loaded.load(storage); err != nil {
		t.Fatal(err)
	}

	answer, err := loaded.do(key, "m1", time.Hour, func() (table, error) { return table{}, errors.New("not cached") })
	if err != nil {
		t.Fatalf("a saved answer was not restored: %v", err)
	}

	if cells := answer.Rows[0]; cells[0].Text != "kept" || !cells[1].IsNull {
		t.Errorf("restored row = %v", cells)
	}

	if known := loaded.view(scope); known.Mark != "m1" || known.Since != 100 {
		t.Errorf("restored schema = %+v", known)
	}

	if learned, ok := loaded.recall("shape"); !ok || learned.Confirmed != 1 || learned.Columns[0].Name != "id" {
		t.Errorf("restored pattern = %+v, %v", learned, ok)
	}
}

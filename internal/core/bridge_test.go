package core

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/malinatrash/pgadmin-bridge/v2/internal/port"
)

const testPassword = "pw"

// scripted is a backend that answers the probe and records what it was asked.
type scripted struct {
	mu             sync.Mutex
	ran            []string
	tx             port.TxStatus
	autocommits    int
	isClosed       bool
	refusesMark    bool
	needAutocommit bool
}

func (b *scripted) String() string {
	return "scripted"
}

func (b *scripted) Scope() port.Scope {
	return port.Scope{Instance: "i", Server: 1, Database: "app"}
}

func (b *scripted) Tx() port.TxStatus {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.tx
}

func (b *scripted) Cancel(context.Context) {}

func (b *scripted) Close(context.Context) {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.isClosed = true
}

func (b *scripted) Autocommit(context.Context) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.autocommits++
	b.needAutocommit = false

	return nil
}

func (b *scripted) Run(_ context.Context, sql string, _ port.Priority) (*port.Result, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.ran = append(b.ran, sql)
	last := sql[strings.LastIndex(sql, ";\n")+1:]

	if b.refusesMark && strings.Contains(sql, "hashtext") {
		return nil, &port.PgError{Code: "42501", Message: "permission denied for table pg_statistic_ext"}
	}

	b.tx = port.TxIdle
	if b.needAutocommit && sql != "ROLLBACK" {
		b.tx = port.TxActive
	}

	if !strings.Contains(last, "current_database(), version()") {
		return rowsOf(port.Row{port.Text("1")}), nil
	}

	row := port.Row{port.Text("app"), port.Text("PostgreSQL 16 (scripted)")}
	for range len(parameterNames) + len(factColumns) {
		row = append(row, port.Text("x"))
	}

	if strings.Contains(sql, "hashtext") {
		row = append(row, port.Text("mark"), port.Text("100"))
	}

	return rowsOf(row), nil
}

func (b *scripted) history() []string {
	b.mu.Lock()
	defer b.mu.Unlock()

	return append([]string{}, b.ran...)
}

func rowsOf(rows ...port.Row) *port.Result {
	return &port.Result{
		Columns:  []port.Column{{Name: "c", Type: oidText}},
		IsRowset: true,
		Rows: func(yield func(port.Row, error) bool) {
			for _, row := range rows {
				if !yield(row, nil) {
					return
				}
			}
		},
	}
}

// scriptedGateway hands out the backends a test prepared, in order.
type scriptedGateway struct {
	mu       sync.Mutex
	prepared []*scripted
	opened   int
}

func (g *scriptedGateway) Open(context.Context, port.Target) (port.Backend, error) {
	g.mu.Lock()
	defer g.mu.Unlock()

	backend := g.prepared[min(g.opened, len(g.prepared)-1)]
	g.opened++

	return backend, nil
}

func (g *scriptedGateway) Servers() []port.Server               { return []port.Server{} }
func (g *scriptedGateway) Rescan(context.Context) []port.Server { return []port.Server{} }
func (g *scriptedGateway) Configure([]port.Instance, int)       {}
func (g *scriptedGateway) Stats() []port.InstanceStats          { return []port.InstanceStats{} }
func (g *scriptedGateway) Probe(context.Context, port.Instance) ([]string, error) {
	return []string{}, nil
}

func connected(t *testing.T, settings Settings, backends ...*scripted) (*Bridge, *Session, *scriptedGateway) {
	t.Helper()

	gateway := &scriptedGateway{prepared: backends}
	bridge := New(gateway, newMemory(), slog.New(slog.DiscardHandler))
	settings.Password = testPassword
	bridge.Apply(settings)

	session, err := bridge.Connect(t.Context(), Login{
		Target:   port.Target{User: "main", Database: "app"},
		Password: testPassword,
		Hangup:   func() {},
	})
	if err != nil {
		t.Fatal(err)
	}

	return bridge, session, gateway
}

func TestBridge_reap(t *testing.T) {
	t.Parallel()

	first, second := &scripted{}, &scripted{}
	bridge, session, gateway := connected(t, Settings{Idle: time.Minute}, first, second)

	bridge.reap(t.Context())

	if first.isClosed {
		t.Fatal("a backend that was just used is released")
	}

	session.mu.Lock()
	session.lastActive = time.Now().Add(-time.Hour)
	session.mu.Unlock()

	bridge.reap(t.Context())

	if !first.isClosed || bridge.Status().Connections[0].HasBackend {
		t.Fatal("an idle backend is kept")
	}

	reply, err := session.Execute(t.Context(), Query{SQL: "select 2"})
	if err != nil {
		t.Fatal(err)
	}

	reply.Close()

	if gateway.opened != 2 || len(second.history()) != 2 {
		t.Errorf("the next statement opened %d backends and ran %v", gateway.opened, second.history())
	}
}

func TestBridge_reapKeepsBusySessions(t *testing.T) {
	t.Parallel()

	backend := &scripted{}
	bridge, session, _ := connected(t, Settings{Idle: time.Minute}, backend)

	reply, err := session.Execute(t.Context(), Query{SQL: "select 2"})
	if err != nil {
		t.Fatal(err)
	}

	session.mu.Lock()
	session.lastActive = time.Now().Add(-time.Hour)
	session.mu.Unlock()

	bridge.reap(t.Context())

	if backend.isClosed {
		t.Error("a backend with an open reply is released")
	}

	reply.Close()
}

func TestSession_attachTurnsAutocommitOn(t *testing.T) {
	t.Parallel()

	backend := &scripted{needAutocommit: true}
	connected(t, Settings{}, backend)

	history := backend.history()
	if backend.autocommits != 1 || len(history) != 3 || history[1] != "ROLLBACK" {
		t.Errorf("autocommit was turned on %d times; the backend ran %d statements", backend.autocommits, len(history))
	}
}

func TestSession_attachWithoutFingerprint(t *testing.T) {
	t.Parallel()

	first, second := &scripted{refusesMark: true}, &scripted{refusesMark: true}
	bridge, session, _ := connected(t, Settings{Cache: time.Hour}, first, second)

	if history := first.history(); len(history) != 2 || strings.Contains(history[1], "hashtext") {
		t.Fatalf("the probe was not retried without the schema mark: %d statements", len(history))
	}

	if !bridge.catalog.view(session.scope).IsUnsupported {
		t.Error("the database is not remembered as one that cannot be fingerprinted")
	}

	session.mu.Lock()
	session.drop(t.Context())
	session.mu.Unlock()

	for range 2 {
		reply, err := session.Execute(t.Context(), Query{SQL: "select relname from pg_catalog.pg_class"})
		if err != nil {
			t.Fatal(err)
		}

		reply.Close()
	}

	history := second.history()
	if len(history) != 2 || strings.Contains(history[0], "hashtext") {
		t.Errorf("the second backend ran %d statements, want a probe without the mark and one catalog query", len(history))
	}
}

func TestBridge_Connect(t *testing.T) {
	t.Parallel()

	gateway := &scriptedGateway{prepared: []*scripted{{}}}
	bridge := New(gateway, newMemory(), slog.New(slog.DiscardHandler))

	if err := bridge.CanLogin(); err == nil {
		t.Error("clients can log in before a proxy password is set")
	}

	bridge.Apply(Settings{Password: testPassword})

	if err := bridge.CanLogin(); err != nil {
		t.Errorf("CanLogin = %v with a password set", err)
	}

	if _, err := bridge.Connect(t.Context(), Login{Password: "other", Hangup: func() {}}); err == nil {
		t.Error("a wrong password is accepted")
	}
}

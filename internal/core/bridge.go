package core

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/binary"
	"fmt"
	"log/slog"
	"math"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/malinatrash/pgadmin-bridge/v2/internal/event"
	"github.com/malinatrash/pgadmin-bridge/v2/internal/port"
)

const (
	reapEvery      = 30 * time.Second
	codeNoPassword = "28000"
	codeBadLogin   = "28P01"
	severityFatal  = "FATAL"
)

// Connection is one client session as the web UI shows it.
type Connection struct {
	Key         string
	Client      string
	Target      string
	Application string
	HasBackend  bool
	IsInTx      bool
	Idle        time.Duration
	Age         time.Duration
	Queries     int64
}

// CacheStats counts what the catalog cache holds and saved.
type CacheStats struct {
	Entries int
	Hits    uint64
	Misses  uint64
}

// Status is a live view of the bridge.
type Status struct {
	Servers     []port.Server
	Connections []Connection
	Cache       CacheStats
	Traffic     Traffic
	Instances   []port.InstanceStats
}

// Bridge holds the sessions and everything they share.
type Bridge struct {
	gateway  port.Gateway
	storage  port.Storage
	log      *slog.Logger
	settings atomic.Pointer[Settings]
	catalog  *catalog
	traffic  traffic
	mu       sync.Mutex
	sessions map[Key]*Session
}

// New returns a bridge that reaches pgAdmin through gateway and keeps its cache in storage.
func New(gateway port.Gateway, storage port.Storage, logger *slog.Logger) *Bridge {
	bridge := &Bridge{
		gateway:  gateway,
		storage:  storage,
		log:      logger,
		catalog:  newCatalog(),
		sessions: map[Key]*Session{},
	}
	bridge.settings.Store(&Settings{})

	if err := bridge.catalog.load(storage); err != nil {
		logger.Info(event.Problem, event.KeyText, err.Error())
	}

	return bridge
}

// Apply puts new settings into effect; open sessions keep their backend.
func (b *Bridge) Apply(settings Settings) {
	b.settings.Store(&settings)
	b.gateway.Configure(settings.Instances, settings.Lanes)
}

// Settings returns the settings in effect.
func (b *Bridge) Settings() Settings {
	return *b.settings.Load()
}

// CanLogin reports why no client can connect yet, if so.
func (b *Bridge) CanLogin() error {
	if b.Settings().Password == "" {
		return &port.PgError{
			Severity: severityFatal,
			Code:     codeNoPassword,
			Message:  "proxy password is not set yet: open the web UI",
		}
	}

	return nil
}

// Connect checks the proxy password and opens a session with a backend.
func (b *Bridge) Connect(ctx context.Context, login Login) (*Session, error) {
	expected := []byte(b.Settings().Password)
	if subtle.ConstantTimeCompare([]byte(login.Password), expected) != 1 {
		return nil, &port.PgError{
			Severity: severityFatal,
			Code:     codeBadLogin,
			Message:  "wrong password (the proxy password from the web UI)",
		}
	}

	key, err := newKey()
	if err != nil {
		return nil, err
	}

	session := &Session{
		bridge:       b,
		log:          b.log,
		key:          key,
		name:         login.Target.User + "/" + login.Target.Database,
		client:       login.Client,
		hangup:       login.Hangup,
		target:       login.Target,
		started:      time.Now(),
		sets:         []string{},
		pendingClose: []string{},
		shapes:       map[string]Shape{},
	}
	session.gauge.application.Store(&login.Application)
	session.touch()

	if err := session.attach(ctx); err != nil {
		b.log.Info(event.Problem, event.KeyText, session.name+": "+err.Error())

		return nil, err
	}

	b.mu.Lock()
	b.sessions[key] = session
	b.mu.Unlock()

	session.note(event.MarkOpened, fmt.Sprintf("%s (%s)", session.name, session.backend))

	return session, nil
}

// Cancel stops the statement of the session with this key.
func (b *Bridge) Cancel(ctx context.Context, key Key) {
	b.mu.Lock()
	session, ok := b.sessions[key]
	b.mu.Unlock()

	if ok {
		session.cancel(ctx)
	}
}

// Kill disconnects the client whose key renders as text.
func (b *Bridge) Kill(text string) {
	for _, session := range b.list() {
		if session.key.String() == text {
			session.hangup()
		}
	}
}

// Rescan walks the pgAdmin trees again.
func (b *Bridge) Rescan(ctx context.Context) []port.Server {
	return b.gateway.Rescan(ctx)
}

// Probe signs in to an instance that is not saved yet and lists its servers.
func (b *Bridge) Probe(ctx context.Context, instance port.Instance) ([]string, error) {
	return b.gateway.Probe(ctx, instance)
}

// Status returns a live view for the web UI.
func (b *Bridge) Status() Status {
	now := time.Now()
	sessions := b.list()
	connections := make([]Connection, 0, len(sessions))

	for _, session := range sessions {
		connections = append(connections, session.describe(now))
	}

	sort.Slice(connections, func(i, j int) bool { return connections[i].Age > connections[j].Age })

	entries, hits, misses := b.catalog.counters()

	return Status{
		Servers:     b.gateway.Servers(),
		Connections: connections,
		Cache:       CacheStats{Entries: entries, Hits: hits, Misses: misses},
		Traffic:     b.traffic.snapshot(),
		Instances:   b.gateway.Stats(),
	}
}

// Run does the housekeeping until ctx ends: frees idle backends and saves the cache.
func (b *Bridge) Run(ctx context.Context) {
	ticker := time.NewTicker(reapEvery)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			b.reap(ctx)
			b.persist()
		}
	}
}

// Shutdown disconnects every client and saves the cache.
func (b *Bridge) Shutdown(ctx context.Context) {
	for _, session := range b.list() {
		session.hangup()
		session.Close(ctx)
	}

	b.persist()
}

func (b *Bridge) reap(ctx context.Context) {
	idle := b.Settings().Idle
	if idle <= 0 {
		return
	}

	for _, session := range b.list() {
		session.releaseIfIdle(ctx, idle)
	}
}

func (b *Bridge) persist() {
	if err := b.catalog.save(b.storage); err != nil {
		b.log.Info(event.Problem, event.KeyText, err.Error())
	}
}

func (b *Bridge) list() []*Session {
	b.mu.Lock()
	defer b.mu.Unlock()

	sessions := make([]*Session, 0, len(b.sessions))
	for _, session := range b.sessions {
		sessions = append(sessions, session)
	}

	return sessions
}

func (b *Bridge) forget(session *Session) {
	b.mu.Lock()
	defer b.mu.Unlock()

	delete(b.sessions, session.key)
}

func (s *Session) describe(now time.Time) Connection {
	current := s.gauge.backend.Load()

	return Connection{
		Key:         s.key.String(),
		Client:      s.client,
		Target:      s.name,
		Application: *s.gauge.application.Load(),
		HasBackend:  current != nil,
		IsInTx:      current != nil && (*current).Tx() != port.TxIdle,
		Idle:        now.Sub(time.Unix(0, s.gauge.lastActive.Load())),
		Age:         now.Sub(s.started),
		Queries:     s.gauge.queries.Load(),
	}
}

func newKey() (Key, error) {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return Key{}, fmt.Errorf("generating a cancel key: %w", err)
	}

	pid := binary.BigEndian.Uint32(raw[:4])%math.MaxInt32 + 1
	secret := binary.BigEndian.Uint32(raw[4:])%math.MaxInt32 + 1

	return Key{PID: int32(pid), Secret: int32(secret)}, nil
}

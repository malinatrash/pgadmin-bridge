package pgadmin

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/malinatrash/pgadmin-bridge/v2/internal/event"
	"github.com/malinatrash/pgadmin-bridge/v2/internal/port"
)

const (
	rescanEvery = time.Minute
	probeLanes  = 1
)

// place is what a name a client may use resolves to.
type place struct {
	node        node
	isAmbiguous bool
}

// Gateway maps the User of a client to a server in one of the configured pgAdmin instances.
type Gateway struct {
	storage port.Storage
	log     *slog.Logger

	mu      sync.RWMutex
	clients map[string]*Client
	order   []string
	places  map[string]place
	scanned time.Time

	scanning sync.Mutex
}

var _ port.Gateway = (*Gateway)(nil)

// New returns a gateway with no instances yet; cookies of its logins are kept in storage.
func New(storage port.Storage, logger *slog.Logger) *Gateway {
	return &Gateway{
		storage: storage,
		log:     logger,
		clients: map[string]*Client{},
		order:   []string{},
		places:  map[string]place{},
	}
}

// Configure keeps the logins of unchanged instances and forgets the trees, which are read again on next use.
func (g *Gateway) Configure(instances []port.Instance, lanes int) {
	g.mu.Lock()
	defer g.mu.Unlock()

	clients := make(map[string]*Client, len(instances))
	order := make([]string, 0, len(instances))

	for _, instance := range instances {
		client, isKnown := g.clients[instance.Name]
		if !isKnown || !client.isSame(instance, lanes) {
			fresh, err := newClient(instance, lanes, g.storage, g.log)
			if err != nil {
				g.log.Info(event.Problem, event.KeyText, err.Error())

				continue
			}

			client = fresh
		}

		clients[instance.Name] = client
		order = append(order, instance.Name)
	}

	g.clients, g.order = clients, order
	g.places, g.scanned = map[string]place{}, time.Time{}
}

// Open starts a Query Tool on the server and database a client named.
func (g *Gateway) Open(ctx context.Context, target port.Target) (port.Backend, error) {
	client, n, err := g.locate(ctx, target.User)
	if err != nil {
		return nil, err
	}

	return client.open(ctx, n, target.Database)
}

// Servers lists the servers found in the trees, with whether the bare name is enough.
func (g *Gateway) Servers() []port.Server {
	g.mu.RLock()
	defer g.mu.RUnlock()

	servers := []port.Server{}

	for name, found := range g.places {
		if found.isAmbiguous || !strings.Contains(name, "/") {
			continue
		}

		bare, isBare := g.places[strings.ToLower(found.node.Label)]
		servers = append(servers, port.Server{
			Instance: found.node.Instance,
			Name:     found.node.Label,
			IsUnique: isBare && !bare.isAmbiguous,
		})
	}

	sort.Slice(servers, func(i, j int) bool {
		a, b := servers[i], servers[j]
		if !strings.EqualFold(a.Instance, b.Instance) {
			return strings.ToLower(a.Instance) < strings.ToLower(b.Instance)
		}

		return strings.ToLower(a.Name) < strings.ToLower(b.Name)
	})

	return servers
}

// Rescan walks the trees of all instances at the same time.
func (g *Gateway) Rescan(ctx context.Context) []port.Server {
	g.scanning.Lock()
	g.scan(ctx)
	g.scanning.Unlock()

	return g.Servers()
}

// Probe signs in to an instance as entered and lists its servers.
func (g *Gateway) Probe(ctx context.Context, instance port.Instance) ([]string, error) {
	client, err := newClient(instance, probeLanes, nil, g.log)
	if err != nil {
		return nil, err
	}

	nodes, err := client.servers(ctx)
	if err != nil {
		return nil, err
	}

	labels := make([]string, 0, len(nodes))
	for _, n := range nodes {
		labels = append(labels, n.Label)
	}

	return labels, nil
}

// Stats reports the load per instance.
func (g *Gateway) Stats() []port.InstanceStats {
	g.mu.RLock()
	defer g.mu.RUnlock()

	stats := make([]port.InstanceStats, 0, len(g.order))
	for _, name := range g.order {
		stats = append(stats, g.clients[name].stats())
	}

	return stats
}

// Names lists what a client may put in User, for messages.
func (g *Gateway) Names() string {
	g.mu.RLock()
	defer g.mu.RUnlock()

	return g.names()
}

func (g *Gateway) names() string {
	names := []string{}

	for name, found := range g.places {
		if !found.isAmbiguous && strings.Contains(name, "/") {
			names = append(names, name)
		}
	}

	sort.Strings(names)

	return strings.Join(names, ", ")
}

// locate resolves a User; on a miss it reads the trees again, at most once a minute.
func (g *Gateway) locate(ctx context.Context, user string) (*Client, node, error) {
	key := strings.ToLower(user)

	found, ok := g.lookup(key)
	if !ok {
		g.scanning.Lock()

		if found, ok = g.lookup(key); !ok && g.isStale() {
			g.scan(ctx)

			found, ok = g.lookup(key)
		}

		g.scanning.Unlock()
	}

	if ok && found.isAmbiguous {
		text := fmt.Sprintf("'%s' exists in several pgAdmin instances; use User = instance/server", user)

		return nil, node{}, refused(text)
	}

	g.mu.RLock()
	defer g.mu.RUnlock()

	client, isKnown := g.clients[found.node.Instance]
	if !ok || !isKnown {
		return nil, node{}, refused(fmt.Sprintf("no pgAdmin server '%s'; use one of: %s", user, g.names()))
	}

	return client, found.node, nil
}

func (g *Gateway) lookup(key string) (place, bool) {
	g.mu.RLock()
	defer g.mu.RUnlock()

	found, ok := g.places[key]

	return found, ok
}

func (g *Gateway) isStale() bool {
	g.mu.RLock()
	defer g.mu.RUnlock()

	return time.Since(g.scanned) > rescanEvery
}

// scan reads every tree and rebuilds the table of names.
func (g *Gateway) scan(ctx context.Context) {
	g.mu.RLock()
	clients := make([]*Client, 0, len(g.order))

	for _, name := range g.order {
		clients = append(clients, g.clients[name])
	}

	g.mu.RUnlock()

	trees := make([][]node, len(clients))

	var walking sync.WaitGroup

	for i, client := range clients {
		walking.Go(func() {
			nodes, err := client.servers(ctx)
			if err != nil {
				g.log.Info(event.Problem, event.KeyText, fmt.Sprintf("pgAdmin %s: %v", client.name, err))

				return
			}

			trees[i] = nodes
		})
	}

	walking.Wait()

	places := map[string]place{}

	for _, nodes := range trees {
		for _, n := range nodes {
			bare := strings.ToLower(n.Label)
			_, isTaken := places[bare]
			places[strings.ToLower(n.Instance+"/"+n.Label)] = place{node: n}
			places[bare] = place{node: n, isAmbiguous: isTaken}
		}
	}

	g.mu.Lock()
	g.places, g.scanned = places, time.Now()
	g.mu.Unlock()
}

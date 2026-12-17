package pgadmin

import (
	"context"
	"crypto/tls"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/malinatrash/pgadmin-bridge/v2/internal/port"
)

const idleConnTimeout = 90 * time.Second

type support uint8

const (
	supportUnknown support = iota
	supportYes
	supportNo
)

// nodeID is the id of a tree node, which pgAdmin sends as a number or as a string.
type nodeID int

// UnmarshalJSON reads the id in either form.
func (id *nodeID) UnmarshalJSON(data []byte) error {
	number, err := strconv.Atoi(strings.Trim(string(data), `"`))
	if err != nil {
		return fmt.Errorf("reading a pgAdmin node id: %w", err)
	}

	*id = nodeID(number)

	return nil
}

// node is one server in a pgAdmin tree.
type node struct {
	ID          nodeID `json:"_id"`
	Label       string `json:"label"`
	Database    string `json:"db"`
	IsConnected bool   `json:"connected"`
	Group       nodeID `json:"-"`
	Instance    string `json:"-"`
}

type group struct {
	ID nodeID `json:"_id"`
}

type database struct {
	ID    nodeID `json:"_id"`
	Label string `json:"label"`
}

// Client talks to one pgAdmin instance through a pool of logins.
type Client struct {
	name      string
	base      string
	site      *url.URL
	email     string
	password  string
	storage   port.Storage
	log       *slog.Logger
	transport *http.Transport
	lanes     []*lane
	limit     *turnstile
	meter     *meter

	mu                 sync.Mutex
	fetchAll           support
	cursorSwitch       support
	hasAutocommitCalls bool
	databases          map[nodeID]map[string]nodeID
}

func newClient(instance port.Instance, lanes int, storage port.Storage, logger *slog.Logger) (*Client, error) {
	base := strings.TrimRight(instance.URL, "/")

	site, err := url.Parse(base)
	if err != nil {
		return nil, fmt.Errorf("parsing the url of pgAdmin '%s': %w", instance.Name, err)
	}

	lanes = max(1, lanes)
	client := &Client{
		name:      instance.Name,
		base:      base,
		site:      site,
		email:     instance.Email,
		password:  instance.Password,
		storage:   storage,
		log:       logger,
		limit:     newTurnstile(lanes, 1),
		meter:     newMeter(),
		databases: map[nodeID]map[string]nodeID{},
		transport: &http.Transport{
			MaxIdleConnsPerHost: lanes + 1,
			IdleConnTimeout:     idleConnTimeout,
			//nolint:gosec // the operator turns certificate checks off per instance, for a pgAdmin with a private CA
			TLSClientConfig: &tls.Config{InsecureSkipVerify: !instance.IsTLSVerified},
		},
	}

	for index := range lanes {
		l, err := newLane(client, index)
		if err != nil {
			return nil, err
		}

		client.lanes = append(client.lanes, l)
	}

	return client, nil
}

// isSame reports whether the client still matches what is configured.
func (c *Client) isSame(instance port.Instance, lanes int) bool {
	isSameLogin := c.email == instance.Email && c.password == instance.Password
	isSameSite := c.base == strings.TrimRight(instance.URL, "/")

	return isSameLogin && isSameSite && len(c.lanes) == max(1, lanes)
}

// reserve returns the login with the fewest Query Tools and counts one more on it.
func (c *Client) reserve() *lane {
	c.mu.Lock()
	defer c.mu.Unlock()

	chosen := c.lanes[0]
	for _, l := range c.lanes[1:] {
		if l.tools < chosen.tools {
			chosen = l
		}
	}

	chosen.tools++

	return chosen
}

func (c *Client) release(l *lane) {
	c.mu.Lock()
	defer c.mu.Unlock()

	l.tools = max(0, l.tools-1)
}

// idlest returns the login with the fewest Query Tools for a call that belongs to none.
func (c *Client) idlest() *lane {
	c.mu.Lock()
	defer c.mu.Unlock()

	chosen := c.lanes[0]
	for _, l := range c.lanes[1:] {
		if l.tools < chosen.tools {
			chosen = l
		}
	}

	return chosen
}

// servers lists every server node of the tree.
func (c *Client) servers(ctx context.Context) ([]node, error) {
	l := c.idlest()

	answer, err := l.do(ctx, call{method: http.MethodGet, path: "/browser/server_group/nodes/"})
	if err != nil {
		return nil, err
	}

	found := []node{}

	for _, g := range items[group](answer) {
		answer, err := l.do(ctx, call{method: http.MethodGet, path: fmt.Sprintf("/browser/server/nodes/%d/", g.ID)})
		if _, isLost := errors.AsType[*port.LostError](err); isLost {
			return nil, err
		}

		if err != nil {
			continue
		}

		for _, n := range items[node](answer) {
			n.Group, n.Instance = g.ID, c.name
			found = append(found, n)

			if n.IsConnected {
				l.setConnected(n.ID, true)
			}
		}
	}

	return found, nil
}

// databaseID returns pgAdmin's id of a database on a server connected on this login.
func (c *Client) databaseID(ctx context.Context, l *lane, n node, name string) (nodeID, error) {
	if id, ok := c.knownDatabase(n.ID, name); ok {
		return id, nil
	}

	path := fmt.Sprintf("/browser/database/nodes/%d/%d/", n.Group, n.ID)

	answer, err := l.do(ctx, call{method: http.MethodGet, path: path})
	if err != nil {
		return 0, err
	}

	listed := map[string]nodeID{}
	for _, d := range items[database](answer) {
		listed[d.Label] = d.ID
	}

	c.mu.Lock()
	c.databases[n.ID] = listed
	c.mu.Unlock()

	if id, ok := listed[name]; ok {
		return id, nil
	}

	return 0, refused(fmt.Sprintf("database %q does not exist on '%s' (or pgAdmin does not show it)", name, n.Label))
}

func (c *Client) knownDatabase(server nodeID, name string) (nodeID, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	id, ok := c.databases[server][name]

	return id, ok
}

func (c *Client) forgetDatabases(server nodeID) {
	c.mu.Lock()
	defer c.mu.Unlock()

	delete(c.databases, server)
}

// observe feeds the meter and narrows or widens how many calls run at once.
func (c *Client) observe(took time.Duration, isFailure bool) {
	streak := c.meter.record(took, isFailure)
	size := c.limit.size()

	if isFailure {
		c.limit.resize(max(1, size/2))

		return
	}

	if streak%growAfter == 0 && size < len(c.lanes) {
		c.limit.resize(size + 1)
	}
}

func (c *Client) stats() port.InstanceStats {
	requests, failures, p50, p95 := c.meter.summary()

	return port.InstanceStats{
		Name:     c.name,
		Requests: requests,
		Failures: failures,
		P50:      p50,
		P95:      p95,
		Limit:    c.limit.size(),
	}
}

func (c *Client) fetchAllSupport() support {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.fetchAll
}

func (c *Client) setFetchAll(known support) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.fetchAll = known
}

func (c *Client) cursorSwitchSupport() support {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.cursorSwitch
}

func (c *Client) setCursorSwitch(known support) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.cursorSwitch = known
}

func (c *Client) needsAutocommit() bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.hasAutocommitCalls
}

func (c *Client) rememberAutocommit() {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.hasAutocommitCalls = true
}

// items reads the list pgAdmin puts in "result" or in "data".
func items[T any](answer *envelope) []T {
	listed := []T{}

	for _, raw := range []jsontext.Value{answer.Result, answer.Data} {
		if len(raw) == 0 || raw[0] != '[' {
			continue
		}

		if json.Unmarshal(raw, &listed, lenient) == nil && len(listed) > 0 {
			return listed
		}
	}

	return listed
}

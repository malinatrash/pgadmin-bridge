package app_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/malinatrash/pgadmin-bridge/v2/internal/adapter/datadir"
	"github.com/malinatrash/pgadmin-bridge/v2/internal/adapter/web"
	"github.com/malinatrash/pgadmin-bridge/v2/internal/config"
)

func saved(t *testing.T, dir string) config.File {
	t.Helper()

	storage, err := datadir.New(dir)
	if err != nil {
		t.Fatal(err)
	}

	return config.Load(storage)
}

func TestApp_WebStateSaveAndTest(t *testing.T) {
	t.Parallel()

	s := start(t, nil)
	state := s.api("/api/state", nil)
	settings, _ := state["config"].(map[string]any)
	servers, _ := state["servers"].([]any)

	expect(t, "password shown", settings["password"], web.Mask)
	expect(t, "first server", servers[0], map[string]any{"instance": instanceName, "server": "main", "unique": true})

	settings["timeout"] = 5
	after, _ := s.api("/api/config", settings)["config"].(map[string]any)
	expect(t, "timeout after saving", after["timeout"], 5)
	expect(t, "proxy password on disk", saved(t, s.dir).Password, proxyPassword)
	expect(t, "pgAdmin password on disk", saved(t, s.dir).Instances[0].Password, "secret")

	instances, _ := settings["instances"].([]any)
	instance, _ := instances[0].(map[string]any)
	expect(t, "servers of a working login", s.api("/api/test", instance)["servers"], []any{"main", "other"})

	instance["password"] = "wrong"
	refusal, _ := s.api("/api/test", instance)["error"].(string)

	if !strings.Contains(refusal, "login rejected") {
		t.Errorf("a wrong password is reported as %q", refusal)
	}

	_, page := s.http("/", nil)
	if !strings.Contains(string(page), "<title>pgadmin-bridge</title>") {
		t.Error("the web UI is not served at /")
	}
}

func TestApp_WebRejectsBadSettings(t *testing.T) {
	t.Parallel()

	s := start(t, nil)

	tests := []struct {
		name     string
		change   map[string]any
		expected string
	}{
		{name: "too many lanes", change: map[string]any{"lanes": 99}, expected: "lanes must be between 1 and 16"},
		{name: "negative timeout", change: map[string]any{"timeout": -1}, expected: "timeout must be a non-negative integer"},
		{
			name:     "instance without a scheme",
			change:   map[string]any{"instances": []map[string]any{{"name": "x", "url": "pgadmin.local"}}},
			expected: "instance url must start with http:// or https://",
		},
		{
			name:     "slash in a name",
			change:   map[string]any{"instances": []map[string]any{{"name": "a/b", "url": "http://x"}}},
			expected: "instance names cannot contain '/'",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			expect(t, "error", s.api("/api/config", tt.change)["error"], tt.expected)
		})
	}
}

func TestApp_WebRenameKeepsMaskedPassword(t *testing.T) {
	t.Parallel()

	s := start(t, nil)
	settings, _ := s.api("/api/state", nil)["config"].(map[string]any)
	instances, _ := settings["instances"].([]any)
	instance, _ := instances[0].(map[string]any)
	instance["was"], instance["name"] = instance["name"], "renamed"

	if failure, hasFailed := s.api("/api/config", settings)["error"]; hasFailed {
		t.Fatalf("renaming an instance failed with %v", failure)
	}

	expect(t, "name on disk", saved(t, s.dir).Instances[0].Name, "renamed")
	expect(t, "password on disk", saved(t, s.dir).Instances[0].Password, "secret")
	expect(t, "kinds through the renamed instance", s.connectTo("renamed/main", "app").Query("select two").Kinds, "TDDCZ")
}

func TestApp_WebKillDisconnectsTheClient(t *testing.T) {
	t.Parallel()

	s := start(t, nil)
	client := s.connect()
	connections, _ := s.api("/api/state", nil)["connections"].([]any)
	shown, _ := connections[0].(map[string]any)

	after, _ := s.api("/api/kill", map[string]any{"key": shown["key"]})["connections"].([]any)
	_ = after

	if !client.IsClosed() {
		t.Error("the client is still connected after being killed from the web UI")
	}

	s.eventually("the session is gone", func() bool {
		left, _ := s.api("/api/state", nil)["connections"].([]any)

		return len(left) == 0
	})
}

func TestApp_WebStaticAssets(t *testing.T) {
	t.Parallel()

	s := start(t, nil)

	tests := []struct {
		name     string
		path     string
		expected string
	}{
		{name: "module script", path: "/js/main.js", expected: "javascript"},
		{name: "stylesheet", path: "/css/base.css", expected: "text/css"},
		{name: "icon", path: "/favicon.svg", expected: "image/svg+xml"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+s.web+tt.path, nil)
			if err != nil {
				t.Fatal(err)
			}

			response, err := http.DefaultClient.Do(request)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()

			if kind := response.Header.Get("Content-Type"); !strings.Contains(kind, tt.expected) {
				t.Errorf("content type of %s = %q, want %s", tt.path, kind, tt.expected)
			}
		})
	}

	for _, escape := range []string{"/../go.mod", "/%2e%2e/go.mod", "/js/../../web.go"} {
		_, body := s.http(escape, nil)
		expect(t, "answer to "+escape, string(body), "not found")
	}
}

func TestApp_WebRefusesOtherSites(t *testing.T) {
	t.Parallel()

	s := start(t, nil)

	tests := []struct {
		name     string
		header   string
		value    string
		expected int
	}{
		{name: "another site", header: "Sec-Fetch-Site", value: "cross-site", expected: http.StatusForbidden},
		{name: "another origin", header: "Origin", value: "https://evil.example", expected: http.StatusForbidden},
		{name: "the web ui itself", header: "Origin", value: "http://" + s.web, expected: http.StatusOK},
		{name: "a script on this machine", header: "User-Agent", value: "curl", expected: http.StatusOK},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			address := "http://" + s.web + "/api/rescan"

			request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, address, strings.NewReader("{}"))
			if err != nil {
				t.Fatal(err)
			}

			request.Header.Set(tt.header, tt.value)

			response, err := http.DefaultClient.Do(request)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()

			expect(t, "status", response.StatusCode, tt.expected)
		})
	}
}

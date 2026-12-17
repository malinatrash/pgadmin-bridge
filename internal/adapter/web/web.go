// Package web serves the browser UI of the bridge and the JSON API behind it.
package web

import (
	"context"
	"embed"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/malinatrash/pgadmin-bridge/v2/internal/config"
	"github.com/malinatrash/pgadmin-bridge/v2/internal/core"
	"github.com/malinatrash/pgadmin-bridge/v2/internal/port"
)

const (
	headerTimeout   = 10 * time.Second
	shutdownTimeout = 5 * time.Second
	maxBody         = 1 << 20
	tailLines       = 500
	notFound        = "not found"
)

//go:embed all:static
var assets embed.FS

// Tailer returns the latest log lines.
type Tailer interface {
	Tail(n int) []string
}

// Options is what the web UI needs to know about the process it runs in.
type Options struct {
	Version string
	Listen  Address
	Bridge  *core.Bridge
	Storage port.Storage
	Journal Tailer
	Logger  *slog.Logger
}

// Address is where database clients connect, as shown to the user.
type Address struct {
	Host string `json:"host"`
	Port int    `json:"port"`
}

// Server is the HTTP server of the web UI.
type Server struct {
	options  Options
	static   fs.FS
	listener net.Listener
	saving   sync.Mutex
	file     config.File
}

// Listen opens the port of the web UI; file is the configuration in effect.
func Listen(ctx context.Context, address string, file config.File, options Options) (*Server, error) {
	static, err := fs.Sub(assets, "static")
	if err != nil {
		return nil, fmt.Errorf("opening the embedded web UI: %w", err)
	}

	var listening net.ListenConfig

	listener, err := listening.Listen(ctx, "tcp", address)
	if err != nil {
		return nil, fmt.Errorf("listening for the web UI on %s: %w", address, err)
	}

	return &Server{options: options, static: static, listener: listener, file: file}, nil
}

// Addr returns the address of the web UI.
func (s *Server) Addr() net.Addr {
	return s.listener.Addr()
}

// Serve answers requests until ctx ends.
func (s *Server) Serve(ctx context.Context) error {
	handler := http.NewCrossOriginProtection().Handler(s.routes())
	server := &http.Server{Handler: handler, ReadHeaderTimeout: headerTimeout}

	stop := context.AfterFunc(ctx, func() {
		closing, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
		defer cancel()
		// the process is going down either way
		_ = server.Shutdown(closing)
	})
	defer stop()

	if err := server.Serve(s.listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("serving the web UI: %w", err)
	}

	return nil
}

func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/state", s.reply(func(*http.Request) (any, error) { return s.state(), nil }))
	mux.HandleFunc("GET /api/log", s.reply(func(*http.Request) (any, error) {
		return map[string][]string{"lines": s.options.Journal.Tail(tailLines)}, nil
	}))
	mux.HandleFunc("POST /api/config", s.reply(s.save))
	mux.HandleFunc("POST /api/test", s.reply(s.test))
	mux.HandleFunc("POST /api/rescan", s.reply(func(r *http.Request) (any, error) {
		s.options.Bridge.Rescan(r.Context())

		return s.state(), nil
	}))
	mux.HandleFunc("POST /api/kill", s.reply(s.kill))
	mux.HandleFunc("/", s.asset)

	return mux
}

// reply wraps an API handler: its result as JSON, its error as a 400 the UI shows to the user.
func (s *Server) reply(handle func(*http.Request) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, maxBody)

		status := http.StatusOK

		result, err := handle(r)
		if err != nil {
			status, result = http.StatusBadRequest, map[string]string{"error": err.Error()}
		}

		body, err := json.Marshal(result)
		if err != nil {
			status, body = http.StatusInternalServerError, []byte(`{"error":"cannot encode the answer"}`)
		}

		send(w, status, "application/json", body)
	}
}

// asset serves a file of the embedded web UI.
func (s *Server) asset(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
	if name == "" {
		name = "index.html"
	}

	file, err := s.static.Open(name)
	if err != nil {
		send(w, http.StatusNotFound, "text/plain", []byte(notFound))

		return
	}
	defer file.Close()

	body, err := io.ReadAll(file)
	if err != nil {
		send(w, http.StatusNotFound, "text/plain", []byte(notFound))

		return
	}

	kind := mime.TypeByExtension(path.Ext(name))
	if kind == "" {
		kind = "application/octet-stream"
	}

	send(w, http.StatusOK, kind, body)
}

func send(w http.ResponseWriter, status int, kind string, body []byte) {
	w.Header().Set("Content-Type", kind)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	// the browser went away; nothing to tell it
	_, _ = w.Write(body)
}

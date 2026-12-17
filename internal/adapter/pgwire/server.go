package pgwire

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"sync"

	"github.com/malinatrash/pgadmin-bridge/v2/internal/core"
)

// Server accepts PostgreSQL clients and gives each one a session of the bridge.
type Server struct {
	bridge   *core.Bridge
	log      *slog.Logger
	listener net.Listener
	clients  sync.WaitGroup
}

// Listen opens the port clients connect to.
func Listen(ctx context.Context, address string, bridge *core.Bridge, logger *slog.Logger) (*Server, error) {
	var config net.ListenConfig

	listener, err := config.Listen(ctx, "tcp", address)
	if err != nil {
		return nil, fmt.Errorf("listening for postgres clients on %s: %w", address, err)
	}

	return &Server{bridge: bridge, log: logger, listener: listener}, nil
}

// Addr returns the address clients connect to.
func (s *Server) Addr() net.Addr {
	return s.listener.Addr()
}

// Serve handles clients until ctx ends, then waits for their sessions to close.
func (s *Server) Serve(ctx context.Context) error {
	stop := context.AfterFunc(ctx, func() { _ = s.listener.Close() })
	defer stop()

	for {
		socket, err := s.listener.Accept()
		if errors.Is(err, net.ErrClosed) {
			s.clients.Wait()

			return nil
		}

		if err != nil {
			return fmt.Errorf("accepting a postgres client: %w", err)
		}

		s.clients.Go(func() { newConn(s, socket).serve(ctx) })
	}
}

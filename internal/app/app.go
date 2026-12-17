// Package app wires the bridge together and runs it until it is told to stop.
package app

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/malinatrash/pgadmin-bridge/v2/internal/adapter/datadir"
	"github.com/malinatrash/pgadmin-bridge/v2/internal/adapter/journal"
	"github.com/malinatrash/pgadmin-bridge/v2/internal/adapter/pgadmin"
	"github.com/malinatrash/pgadmin-bridge/v2/internal/adapter/pgwire"
	"github.com/malinatrash/pgadmin-bridge/v2/internal/adapter/web"
	"github.com/malinatrash/pgadmin-bridge/v2/internal/config"
	"github.com/malinatrash/pgadmin-bridge/v2/internal/core"
)

// Version is the release this source builds.
const Version = "2.1.0"

const shutdownTimeout = 5 * time.Second

// Options is how the process was started.
type Options struct {
	Host      string
	Port      int
	WebPort   int
	Advertise string
	DataDir   string
	Out       io.Writer
}

// App is the bridge with its listeners open.
type App struct {
	options  Options
	storage  *datadir.Dir
	log      *slog.Logger
	gateway  *pgadmin.Gateway
	bridge   *core.Bridge
	postgres *pgwire.Server
	web      *web.Server
	hasPeers bool
}

// New loads the settings and opens both ports.
func New(ctx context.Context, options Options) (*App, error) {
	storage, err := datadir.New(options.DataDir)
	if err != nil {
		return nil, err
	}

	records := journal.New(options.Out)
	logger := records.Logger()
	gateway := pgadmin.New(storage, logger)
	bridge := core.New(gateway, storage, logger)
	file := config.Load(storage)
	bridge.Apply(file.Settings())

	postgres, err := pgwire.Listen(ctx, net.JoinHostPort(options.Host, strconv.Itoa(options.Port)), bridge, logger)
	if err != nil {
		return nil, err
	}

	listen, err := advertised(options, postgres.Addr())
	if err != nil {
		return nil, err
	}

	ui, err := web.Listen(ctx, net.JoinHostPort(options.Host, strconv.Itoa(options.WebPort)), file, web.Options{
		Version: Version,
		Listen:  listen,
		Bridge:  bridge,
		Storage: storage,
		Journal: records,
		Logger:  logger,
	})
	if err != nil {
		return nil, err
	}

	return &App{
		options:  options,
		storage:  storage,
		log:      logger,
		gateway:  gateway,
		bridge:   bridge,
		postgres: postgres,
		web:      ui,
		hasPeers: len(file.Instances) > 0,
	}, nil
}

// PostgresAddr returns where database clients connect.
func (a *App) PostgresAddr() net.Addr {
	return a.postgres.Addr()
}

// WebAddr returns where the web UI is served.
func (a *App) WebAddr() net.Addr {
	return a.web.Addr()
}

// Run serves clients until ctx ends, then closes their backends and saves the cache.
func (a *App) Run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	failures := make(chan error, 2)

	var running sync.WaitGroup

	running.Go(func() { a.bridge.Run(ctx) })
	running.Go(func() { failures <- a.postgres.Serve(ctx) })
	running.Go(func() { failures <- a.web.Serve(ctx) })

	a.announce(ctx)

	var failure error

	select {
	case <-ctx.Done():
	case failure = <-failures:
		cancel()
	}

	closing, stop := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer stop()

	a.bridge.Shutdown(closing)
	running.Wait()

	if err := a.storage.Close(); err != nil && failure == nil {
		failure = err
	}

	return failure
}

// announce writes where the bridge listens and which servers clients can name.
func (a *App) announce(ctx context.Context) {
	a.log.Info(fmt.Sprintf(
		"pgadmin-bridge %s: postgres on %s, web UI on http://%s, data in %s",
		Version, a.postgres.Addr(), a.web.Addr(), a.options.DataDir,
	))

	if !a.hasPeers {
		a.log.Info("no pgAdmin instances yet: add one in the web UI")

		return
	}

	a.gateway.Rescan(ctx)
	a.log.Info("User = pgAdmin server: " + a.gateway.Names())
}

// advertised returns the address shown to users: the one given, or the one the bridge listens on.
func advertised(options Options, listening net.Addr) (web.Address, error) {
	shown := listening.String()
	if options.Advertise != "" {
		shown = options.Advertise
	}

	host, port, err := net.SplitHostPort(shown)
	if err != nil {
		return web.Address{}, fmt.Errorf("--advertise must be HOST:PORT: %w", err)
	}

	number, err := strconv.Atoi(port)
	if err != nil {
		return web.Address{}, fmt.Errorf("--advertise must be HOST:PORT: %w", err)
	}

	return web.Address{Host: strings.Trim(host, "[]"), Port: number}, nil
}

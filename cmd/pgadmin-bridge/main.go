// Command pgadmin-bridge connects any PostgreSQL client to databases reachable only through pgAdmin.
package main

import (
	"cmp"
	"context"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"
	_ "time/tzdata"

	"github.com/malinatrash/pgadmin-bridge/v2/internal/app"
)

const (
	usage = `pgadmin-bridge: connect any PostgreSQL client to databases you can only reach through pgAdmin.

  pgadmin-bridge                                  PG on 127.0.0.1:5432, web UI on 127.0.0.1:8080
  pgadmin-bridge --host 0.0.0.0 --port 5555 --web-port 8081
  PGADMIN_BRIDGE_DATA=/data pgadmin-bridge        where config.json and cookies live (default ./data)
  PGADMIN_BRIDGE_ADVERTISE=127.0.0.1:5555         address shown to users when ports are remapped (Docker)

`
	healthTimeout = 2 * time.Second
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "pgadmin-bridge:", err)
		os.Exit(1)
	}
}

func run() error {
	flags := flag.NewFlagSet("pgadmin-bridge", flag.ExitOnError)
	flags.Usage = func() {
		fmt.Fprint(flags.Output(), usage)
		flags.PrintDefaults()
	}

	host := flags.String("host", "127.0.0.1", "address for both listeners")
	port := flags.Int("port", 5432, "PostgreSQL wire port")
	webPort := flags.Int("web-port", 8080, "web UI port")
	advertise := flags.String("advertise", os.Getenv("PGADMIN_BRIDGE_ADVERTISE"),
		"HOST:PORT clients connect to, shown in the web UI (default: the listen address)")
	isVersion := flags.Bool("version", false, "print the version and exit")
	isHealthcheck := flags.Bool("healthcheck", false, "exit 0 when the web UI on --web-port answers")

	if err := flags.Parse(os.Args[1:]); err != nil {
		return fmt.Errorf("parsing flags: %w", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	switch {
	case *isVersion:
		fmt.Println("pgadmin-bridge", app.Version)

		return nil
	case *isHealthcheck:
		return healthcheck(ctx, *webPort)
	}

	bridge, err := app.New(ctx, app.Options{
		Host:      *host,
		Port:      *port,
		WebPort:   *webPort,
		Advertise: *advertise,
		DataDir:   cmp.Or(os.Getenv("PGADMIN_BRIDGE_DATA"), os.Getenv("PGPROXY_DATA"), "data"),
		Out:       os.Stdout,
	})
	if err != nil {
		return err
	}

	return bridge.Run(ctx)
}

// healthcheck is what the container runs to know the bridge is up.
func healthcheck(ctx context.Context, webPort int) error {
	ctx, cancel := context.WithTimeout(ctx, healthTimeout)
	defer cancel()

	address := "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(webPort)) + "/api/state"

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return fmt.Errorf("building the health request: %w", err)
	}

	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return fmt.Errorf("asking the web UI: %w", err)
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("the web UI answered %s", response.Status)
	}

	return nil
}

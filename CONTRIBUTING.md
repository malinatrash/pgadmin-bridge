# Contributing

Thanks for helping. Bug reports with a pgAdmin version and the bridge's log lines are the most useful
thing you can send; see the issue templates.

## Ground rules

- **Standard library only.** The bridge runs in locked-down corporate networks; it must build with
  nothing but Go. `go.mod` has no requirements, in tests either. The web UI is plain ES modules and
  CSS: no framework, no build step, no CDN.
- **No new access.** Features must not let a client do anything the user could not do in the pgAdmin
  browser UI with the same account.
- **Never more load than a person in the browser.** Before adding a call to pgAdmin, ask whether the
  bridge already knows the answer.
- Code follows the Go skills of [samber/cc-skills-golang](https://github.com/samber/cc-skills-golang)
  and passes `golangci-lint` with the repository's [.golangci.yml](.golangci.yml). Comments are one
  line: say what the reader cannot see in the code.

## Running it

```bash
make run        # data in ./data, PG on 127.0.0.1:5432, web UI on 127.0.0.1:8080
make test       # every test with the race detector
make lint       # golangci-lint, as in CI
```

The tests start a stand-in pgAdmin 7 ([`pgadmintest`](internal/adapter/pgadmin/pgadmintest)) that
implements the login, the server tree and the Query Tool endpoints, then talk to the bridge with a raw
wire client ([`pgwiretest`](internal/adapter/pgwire/pgwiretest)) and, when it is installed, real
`psql`. When you change how the bridge calls pgAdmin, update the stand-in too, and make it answer the
way the real pgAdmin does: it once sent ids as numbers where pgAdmin sends strings.

### Checks against a real pgAdmin

The stand-in cannot tell you what pgAdmin really does: once it hid that pgAdmin 8.13 had changed how
it returns long results. CI therefore runs the live tests against real containers, and so can you:

```bash
test/pgadmin/run.sh 8.14      # or any tag of dpage/pgadmin4; "latest" by default
```

To check a bridge that is already running, point these at it. Both only read.

```bash
# paging, cursors and binary types through the wire protocol
PGB_LIVE_ADDR=127.0.0.1:5432 PGB_LIVE_USER=<server> PGB_LIVE_DB=<database> PGB_LIVE_PASSWORD=<proxy password> \
  go test -tags live -run TestLive -count=1 ./internal/app/

# the PostgreSQL JDBC driver, which is what DataGrip, DBeaver and Spring speak
PGPASSWORD=<proxy password> java -cp postgresql.jar test/jdbc/Jdbc.java <server> <database> 5432 <schema>
```

## Project layout

Ports and adapters: the core knows neither HTTP nor the wire protocol.

```
cmd/pgadmin-bridge/       flags, signals, nothing else
internal/
├── app/                  wiring and the lifecycle; the end-to-end tests live here
├── core/                 the bridge itself
│   ├── bridge.go         sessions, settings, housekeeping, the live status
│   ├── session.go        one client: attach, replay of SETs, how a statement is answered
│   ├── statement.go      what kind of statement this is and what it may change
│   ├── local.go          answers known without pgAdmin
│   ├── catalog.go        the catalog cache: answers, schema marks, saved to disk
│   ├── fingerprint.go    the schema mark and when it is read again
│   ├── incremental.go    skipping incremental introspection when nothing changed
│   └── reply.go          rows in pages: LIMIT, cursors, the row cap
├── port/                 what the core needs from outside: Gateway, Backend, Storage, and their data
├── adapter/
│   ├── pgwire/           in: PostgreSQL wire protocol v3 (messages, codecs, parameters, portals)
│   ├── pgadmin/          out: pgAdmin 4 over HTTP (logins, the queue, the Query Tool, the server tree)
│   ├── web/              in: the web UI and its JSON API; static/ is embedded
│   ├── journal/          the log: one line per record, the latest kept for the web UI
│   └── datadir/          the data directory: settings, cookies, the catalog cache
├── config/               config.json: load, upgrade, validate, save
├── event/                the names of the log records
└── sqltext/              telling SQL code from literals and comments
test/
├── pgadmin/              the live tests against real pgAdmin containers
└── jdbc/                 the JDBC check
```

## Commits and releases

- One logical change per commit, with a message that says why.
- Add a line to [CHANGELOG.md](CHANGELOG.md) under *Unreleased* for anything users notice.
- Releases are tags `vX.Y.Z` on `main`. The release workflow builds the multi-arch image for
  `ghcr.io` and creates the GitHub release from the changelog section of that version. Bump
  `Version` in [`internal/app/app.go`](internal/app/app.go) first.

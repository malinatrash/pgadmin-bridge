# Changelog

All notable changes are listed here. The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/)
and versions follow [Semantic Versioning](https://semver.org/).

## [Unreleased]

## [2.1.0] - 2026-12-17

Run your own service against a database behind pgAdmin, not only an IDE.

### Added

- Guides for every way to use a database behind pgAdmin: [docs/guides](docs/guides/README.md).
- Prepared statements tell their real parameter types, inferred by the server. Go `pgx`, Python
  `asyncpg` and other drivers that encode parameters themselves now work in their default modes; before,
  `pgx` failed on any parameter that was not a string.
- Binary `interval`, `jsonb` and character types, and arrays of every type the bridge knows, which
  `prisma db pull` needs.

### Fixed

- **A query that ends with a string, such as `where status = 'paid'`, failed inside a transaction** with
  a syntax error, and ran without the row cap outside of one. Versions 2.0.0 and 2.0.1.
- `INSERT`, `UPDATE` and `DELETE` with `RETURNING` are described. Before, the JDBC driver failed on the
  fifth execution of one that had a timestamp parameter, which is what most services do when they save a
  row with `created_at`.

## [2.0.1] - 2026-12-17

Update if your pgAdmin is 8.13 or newer.

### Fixed

- **Results were cut to 1,000 rows on pgAdmin 8.13 and later, without an error.** Those versions hand
  long results out by row numbers; the bridge now reads them that way, and reports an error if pgAdmin
  ever returns fewer rows than it promised. Version 1 has the same problem.
- The bridge connects when "Use server cursor?" is on in the preferences of pgAdmin 9.
- pgAdmin before 7.5, whose login page is different, and accounts nobody has opened in a browser yet.
- When pgAdmin has no saved password for a server, the error says so and what to do, instead of
  "pgAdmin: HTTP 401".
- The numbers in "Load on pgAdmin" no longer disappear in a narrow window.

### Changed

- The image takes 2.8 MB to pull on amd64 and 2.5 MB on arm64, down from 3.7 and 3.4. Its layers are
  compressed with zstd, which needs Docker 23 or later.
- CI runs the bridge against real pgAdmin containers from 6.21 to the latest.

## [2.0.0] - 2026-12-17

Version 2 is the bridge rewritten in Go. It reads the same `config.json`, serves the same web UI and
speaks to the same clients, so upgrading is replacing the image.

### Changed

- **Go instead of Python.** One static binary with no dependencies and a container of a few megabytes
  instead of about 200 MB. Install from source with `go install`; the `pip` install is gone.
- **One statement where an IDE sends five.** The session checks DataGrip and JDBC send around every
  query (`SHOW TRANSACTION ISOLATION LEVEL`, `current_database()` with `current_schemas()`, the
  keepalive) are answered from what the bridge knows about the session and never reach pgAdmin.
- **The catalog cache proves its answers.** An answer is reused while a fingerprint of the system
  catalogs shows the schema unchanged, so it can be kept for an hour by default and across restarts
  instead of seconds. DDL sent through the bridge drops it at once. A config written by version 1
  with the cache off gets it turned on.
- Results are read through a `LIMIT`: the page a client asked for (`setMaxRows`, `Execute` with a row
  count) is no longer cut out of a whole table that pgAdmin loaded first. Paging inside a transaction
  goes through a cursor.
- Array columns keep their own type, so `ResultSet.getArray()` works.
- Statements an IDE sends on its own wait behind yours on the same pgAdmin login, long statements are
  polled less often (up to 2 s apart after a minute), and the bridge runs fewer calls at once when
  pgAdmin starts failing.
- Backends are closed when the bridge stops, instead of holding database connections until pgAdmin's
  session expires.

### Added

- **Row cap** (default 100 000): a query that returns more ends with an error instead of filling
  pgAdmin's memory, which every result passes through whole.
- **Skip unchanged introspection** (experimental, off by default): incremental "what changed since my
  last look" catalog queries are answered with nothing when the fingerprint proves the schema did not
  change.
- Prepared statements are described (`Describe` of a statement returns its columns), so the JDBC
  driver keeps working after it switches a statement to server-side on its fifth execution.
- Binary `numeric` and array parameters, binary array results.
- The Overview page shows the load on pgAdmin: how many statements were answered without it and how
  fast each instance answers.

### Fixed

- A `PreparedStatement` with an untyped parameter failed on its fifth execution with "Received
  resultset tuples, but no field structure for them".
- `setBigDecimal` failed with "binary parameter of type numeric is not supported".
- `SET SESSION x` and `SET x=y` without spaces are told apart by the setting they change when a released
  backend is reopened.

### Security

- The web UI refuses requests sent by other web sites. Before, a page open in the same browser could
  change the bridge's settings or make it sign in to another address with the saved pgAdmin password.
  Update if you run version 1.

## [1.1.1] - 2026-12-17

### Fixed

- An expired pgAdmin CSRF token or login is renewed and the request repeated. Before, pgAdmin's
  `400 The CSRF token is invalid` made every connection fail until the bridge was restarted.
- Databases other than the server's maintenance database open on pgAdmin 7, which ignores `dbname`
  and needs the database id in the Query Tool path.

## [1.1.0] - 2026-10-31

### Changed

- Far fewer and faster round trips to pgAdmin: one keep-alive HTTP(S) connection per login instead of a
  new TCP + TLS handshake for every request, gzip-compressed answers, and the rest of a large result
  fetched in one call (`/sqleditor/fetch/<id>/1`) where pgAdmin supports it, a page at a time otherwise.
- A pool of pgAdmin logins per instance (**Parallel pgAdmin sessions**, default 4): pgAdmin serializes
  the requests of one login, so statements from different clients now run in parallel instead of
  queueing behind each other.
- Rows are streamed to the client as pgAdmin hands them out, with the next chunk requested while the
  current one is being sent; the simple protocol no longer buffers the whole result first.
- Polling for a running statement adapts to how long the tool's statements usually take and never
  sleeps longer than 500 ms, down from 2 s, so long queries return sooner.
- `auto_commit` / `auto_rollback` are no longer set on every new backend; they are only switched on
  when a backend turns out to run without autocommit.
- Server trees of several pgAdmin instances are scanned in parallel.

### Added

- Local answers for what IDEs send constantly: keepalive `SELECT 1`, `select version()`, `SHOW` of the
  settings reported at connect, and `SET application_name` / `client_encoding` / `extra_float_digits`.
  They never reach pgAdmin and no longer wake a released backend, so an idle tab costs nothing.
- **Catalog cache** (off by default): results of read-only `pg_catalog` / `information_schema` queries
  are shared by all clients for the configured number of seconds, and identical in-flight queries are
  coalesced into one. Tames the introspection storm when DataGrip or DBeaver connects.
- A backend that pgAdmin lost while the client was idle is re-attached transparently when the next
  statement had not started yet, instead of ending the client connection.

## [1.0.1] - 2026-10-25

### Fixed

- Clients could not connect when the bridge started less than a minute after the machine booted
  (fresh VMs and containers): the first lookup skipped scanning the pgAdmin server trees.

## [1.0.0] - 2026-10-25

First public release as **pgadmin-bridge** (previously developed as `pgproxy`).

### Added

- PostgreSQL wire-protocol server that runs every query through pgAdmin 4's Query Tool API: simple and
  extended query protocol, real column types, binary result formats, NOTICEs, error positions,
  transaction status and query cancel.
- Several pgAdmin instances at once; User = server name from the pgAdmin tree, or `instance/server`.
- Idle backend release with replay of session `SET`s, optional read-only sessions and statement timeout.
- Web UI: overview with a connection-string builder (psql, JDBC, URI, libpq env), pgAdmin instances
  with live login test, live connections with disconnect, settings with a floating save bar, and a
  searchable log with SQL highlighting. Light and dark themes.
- `--advertise` / `PGADMIN_BRIDGE_ADVERTISE` so the UI shows the address clients really use.
- `pip install` support with a `pgadmin-bridge` command; Docker image running as non-root with a
  healthcheck; multi-arch images on `ghcr.io`.

### Changed

- The data directory variable is now `PGADMIN_BRIDGE_DATA`; `PGPROXY_DATA` is still read.
- Renaming an instance in the UI keeps its saved password.

[Unreleased]: https://github.com/malinatrash/pgadmin-bridge/compare/v2.1.0...HEAD
[2.1.0]: https://github.com/malinatrash/pgadmin-bridge/compare/v2.0.1...v2.1.0
[2.0.1]: https://github.com/malinatrash/pgadmin-bridge/compare/v2.0.0...v2.0.1
[2.0.0]: https://github.com/malinatrash/pgadmin-bridge/compare/v1.1.1...v2.0.0
[1.1.1]: https://github.com/malinatrash/pgadmin-bridge/compare/v1.1.0...v1.1.1
[1.1.0]: https://github.com/malinatrash/pgadmin-bridge/compare/v1.0.1...v1.1.0
[1.0.1]: https://github.com/malinatrash/pgadmin-bridge/compare/v1.0.0...v1.0.1
[1.0.0]: https://github.com/malinatrash/pgadmin-bridge/releases/tag/v1.0.0

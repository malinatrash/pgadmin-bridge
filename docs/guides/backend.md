# How to run a local backend against a database that only pgAdmin can reach

You have a bug that only shows on the data of the test environment, and that database can be opened in
pgAdmin and nowhere else. Run the service on your laptop, with a debugger, and let it use that database
through [pgadmin-bridge](../../README.md). [Set the bridge up](README.md#set-it-up-once) first.

## Before you start the service

Your laptop is about to become one more instance of the service. What it does, it does to a real
database that other people use:

- **Migrations.** Turn off whatever runs on startup: `spring.flyway.enabled=false`,
  `spring.liquibase.enabled=false`, `spring.jpa.hibernate.ddl-auto=validate`.
- **Schedulers, queue consumers and outbox workers.** They will take jobs meant for the deployed
  instance. Turn them off too.
- **Writes.** If you only need to read, turn on **Read-only sessions** in the bridge's Settings. A write
  then fails with an error instead of succeeding.

## Connect

The user is the server's name in the pgAdmin tree, the password is the proxy password.

Spring Boot:

```yaml
spring:
  datasource:
    url: jdbc:postgresql://127.0.0.1:5432/shop?sslmode=disable
    username: orders-primary
    password: ${PGADMIN_BRIDGE_PASSWORD}
    hikari:
      maximum-pool-size: 3
```

Go with pgx:

```go
pool, err := pgxpool.New(ctx, "postgres://orders-primary:"+password+"@127.0.0.1:5432/shop?sslmode=disable&pool_max_conns=3")
```

Node.js:

```js
const pool = new pg.Pool({ host: "127.0.0.1", port: 5432, user: "orders-primary", password, database: "shop", max: 3 });
```

If the service runs in a container, use `host.docker.internal` instead of `127.0.0.1`.

**Keep the pool small.** Every connection of the pool is a Query Tool in pgAdmin and a connection to the
database, and pgAdmin is shared. The bridge runs four statements at a time by default, so a larger pool
only waits longer.

## What works

Checked against a real pgAdmin with the PostgreSQL JDBC driver 42.7, pgx 5 and node-postgres:
transactions, savepoints, prepared statements, generated keys and `RETURNING`, batches, advisory locks,
`SELECT … FOR UPDATE SKIP LOCKED` from two connections, arrays, `jsonb`, reading a large result in pages.

## What does not

- `COPY`, so no bulk loading through `CopyManager` or `CopyFrom`.
- `LISTEN` and `NOTIFY`.
- Reading `bytea`: pgAdmin replaces the value. Select `encode(column, 'hex')` instead.
- Temporary tables and session advisory locks survive only while the connection is used: the bridge
  gives an idle one back after ten minutes. Set **Release idle backend after** to 0 if you need them.

## How fast it is

Every statement is two HTTP calls to pgAdmin. On a laptop with pgAdmin next to it, a request of three
statements took 80 ms, and a pool of four connections served about 50 such requests a second. Over a
network, add two round trips per statement. That is enough to click through a feature or debug a
request, and not enough for a load test.

It also makes an N+1 query obvious. The Logs page of the bridge lists every statement with its duration.

## Generate code from the live schema

Tools that read the schema over a connection work the same way. Prisma, for example:

```bash
DATABASE_URL="postgresql://orders-primary:$PGADMIN_BRIDGE_PASSWORD@127.0.0.1:5432/shop?sslmode=disable" npx prisma db pull
```

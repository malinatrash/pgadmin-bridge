# How to use psql with a database that is only reachable through pgAdmin

`psql` cannot connect to pgAdmin: pgAdmin is a web application, not a PostgreSQL server.
[pgadmin-bridge](../../README.md) stands between them. [Set it up](README.md#set-it-up-once), then:

```bash
psql "host=127.0.0.1 port=5432 user=orders-primary dbname=shop sslmode=disable"
```

`user` is the name of the server in the pgAdmin tree. `psql` asks for the password: it is the proxy
password from the bridge's Settings page. To stop typing it, add a line to `~/.pgpass` (mode `0600`):

```
127.0.0.1:5432:*:orders-primary:your-proxy-password
```

If two pgAdmin instances have a server of the same name, use `user=prod/orders-primary`.

## Export a query to CSV

```bash
DB="host=127.0.0.1 port=5432 user=orders-primary dbname=shop sslmode=disable"
psql "$DB" --csv -o orders.csv -c "select * from orders where created_at > '2026-12-01'"
```

Every row arrives, not the first page that pgAdmin shows. A result is limited to 100,000 rows by
default, because pgAdmin holds all of it in memory; raise **Row cap** in Settings, or export in parts.

`\copy` and plain `pg_dump` use the `COPY` command, which cannot pass through pgAdmin's Query Tool. To
copy whole tables, see [local-copy.md](local-copy.md).

## Run a script on a schedule

```bash
# every weekday at nine
0 9 * * 1-5  psql "service=shop" --csv -f ~/reports/open-orders.sql -o ~/reports/open-orders-$(date +\%F).csv
```

with the connection in `~/.pg_service.conf`:

```ini
[shop]
host=127.0.0.1
port=5432
user=orders-primary
dbname=shop
sslmode=disable
```

## When something goes wrong

| Message | Meaning |
|---|---|
| `wrong password (the proxy password from the web UI)` | Use the proxy password, not the pgAdmin one |
| `no pgAdmin server '…'; use one of: …` | `user` has to be a server name; pick one from the list |
| `pgAdmin has no working password for server '…'` | Connect to the server in pgAdmin once and tick **Save Password** |
| `result has more than 100000 rows` | The row cap; add `LIMIT` or raise it |

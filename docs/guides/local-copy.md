# How to copy tables from a database behind pgAdmin into a local PostgreSQL

`pg_dump` needs a direct connection and the `COPY` command, and pgAdmin offers neither. PostgreSQL can
fetch the tables itself: `postgres_fdw`, an extension that ships with it, makes a remote database look
like a local schema, and [pgadmin-bridge](../../README.md) is a remote database to it.
[Set the bridge up](README.md#set-it-up-once), then start a local PostgreSQL and run in it:

```sql
create extension postgres_fdw;

create server remote foreign data wrapper postgres_fdw
  options (host 'host.docker.internal', port '5432', dbname 'shop', sslmode 'disable', fetch_size '1000');
create user mapping for current_user server remote
  options (user 'orders-primary', password 'your-proxy-password');

create schema remote;
import foreign schema public from server remote into remote;
```

`host.docker.internal` is for a PostgreSQL in a container; use `127.0.0.1` for one on your machine. The
user is the server's name in the pgAdmin tree, the password is the proxy password.

## Take a snapshot

```sql
create table customers as select * from remote.customers;
create table orders as select * from remote.orders where created_at >= '2026-12-01';
```

A filter on a constant is applied by the remote server; one on `now()` is not, and reads the whole
table. Rows arrive a thousand at a time, so neither pgAdmin nor the bridge has to hold them all. Keys, indexes and defaults are not copied; add the ones you need.

Copy personal data only if you may have it on your machine, and leave out what you do not need:

```sql
create table customers as
  select id, country, created_at, 'user' || id || '@example.com' as email from remote.customers;
```

## Join a local table with a remote one

Load the spreadsheet somebody sent you into a local table and ask about it directly:

```sql
select s.sku, s.new_price, sum(i.qty)
from new_prices s join remote.order_items i using (sku)
group by 1, 2;
```

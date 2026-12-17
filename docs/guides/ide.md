# How to connect DataGrip, IntelliJ IDEA or DBeaver to a database behind pgAdmin

These IDEs need a PostgreSQL port, and pgAdmin does not have one.
[pgadmin-bridge](../../README.md) gives them one on your own machine.
[Set it up](README.md#set-it-up-once), then create an ordinary PostgreSQL connection.

## DataGrip and the Database window of IntelliJ IDEA, GoLand, PyCharm, Rider

**New → Data Source → PostgreSQL**

| Field | Value |
|---|---|
| Host, Port | `127.0.0.1`, `5432` |
| User | the server's name in the pgAdmin tree, for example `orders-primary` |
| Password | the proxy password |
| Database | `shop` |
| URL | `jdbc:postgresql://127.0.0.1:5432/shop?sslmode=disable` |

- For production tick **Read-only** on the data source, and turn on **Read-only sessions** in the bridge.
- On the **Schemas** tab choose only the schemas you work with. The first introspection of a large
  database is the slowest thing an IDE does.
- Create one data source per pgAdmin server.

## DBeaver

**New Database Connection → PostgreSQL**, the same values. Leave SSL off.

## What to expect

Queries, autocomplete, the data editor, transactions and cancelling work as with a direct connection.
Each statement costs two HTTP calls to pgAdmin, so it feels like a database behind a slow VPN.

The checks an IDE sends around every query are answered by the bridge and do not reach pgAdmin. The
structure of the schema is read once and kept while it does not change.

An IDE asks for a page of rows at a time, and the bridge asks the server for that page only. Opening a
table of fifty million rows does not load it into pgAdmin.

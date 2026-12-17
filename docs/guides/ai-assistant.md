# How to let an AI assistant read a database behind pgAdmin

An assistant writes better SQL when it can look at the tables. Claude, Cursor and others do that through
an MCP server, and an MCP server for PostgreSQL needs a connection string.
[pgadmin-bridge](../../README.md) provides one for a database that only pgAdmin can reach.

## First, limit what it can do

- Turn on **Read-only sessions** and a **Statement timeout** in the bridge's Settings.
- **Rows the assistant reads are sent to the company that runs the model.** Point it at a test database
  without personal data, and check your company's rules before you point it at anything else.

## Connect

[Set the bridge up](README.md#set-it-up-once), then give your assistant a PostgreSQL MCP server. With
Claude Code, for example:

```bash
claude mcp add shop -- npx -y @modelcontextprotocol/server-postgres \
  "postgresql://orders-primary:your-proxy-password@127.0.0.1:5432/shop?sslmode=disable"
```

The user is the server's name in the pgAdmin tree, the password is the proxy password. Any MCP server
that takes a PostgreSQL connection string should do; this one was checked.

Then ask for what you need: which tables hold refunds, why a query is slow, a report as SQL you can read
before you run it. Everything the assistant ran is on the bridge's Logs page.

# How to use a PostgreSQL database you can only reach through pgAdmin

The database port is closed, there is no VPN route, and all you were given is a pgAdmin URL and an
account. These are your options, from the one to try first.

| Option | Good for | What it takes |
|---|---|---|
| Ask for an SSH tunnel or a VPN route | Everything, at full speed | Somebody else's decision, sometimes weeks |
| pgAdmin's Query Tool and its CSV download | A look at the data, a one-off export | Nothing |
| pgAdmin's own PSQL Tool | `psql` in a browser tab | An administrator has to set `ENABLE_PSQL`; it is off in server mode |
| [pgadmin-bridge](../../README.md) | Your own tools and programs on your own machine | Docker, and the pgAdmin account you already have |

pgadmin-bridge speaks the PostgreSQL protocol on `127.0.0.1` and runs every statement through the
Query Tool with your account. Nothing changes on the server, and you get no access you did not have.
Check that a local client is in line with your company's access policy first.

## Set it up once

```bash
docker run -d --name pgadmin-bridge --restart unless-stopped \
  -p 127.0.0.1:5432:5432 -p 127.0.0.1:8080:8080 \
  -v pgadmin-bridge-data:/data \
  ghcr.io/malinatrash/pgadmin-bridge:latest
```

Open <http://127.0.0.1:8080>, add your pgAdmin under **Instances** and set the **proxy password** under
**Settings**. From then on every client uses the same four values:

| | |
|---|---|
| Host and port | `127.0.0.1`, `5432` |
| User | the name of the server in the pgAdmin tree, for example `orders-primary` |
| Password | the proxy password, not your pgAdmin password |
| Database | any database on that server |

## Guides

- [psql: queries, scripts and CSV exports](psql.md)
- [DataGrip, IntelliJ IDEA, DBeaver and other IDEs](ide.md)
- [Run your own backend against the remote database](backend.md)
- [Python: scripts, notebooks, pandas](python.md)
- [Copy remote tables into a local PostgreSQL, or join with them](local-copy.md)
- [Let an AI assistant read the schema](ai-assistant.md)

## Less obvious things people need it for

- **Reproduce a bug on the data that causes it.** Start the service on your laptop with a debugger
  attached and point it at the test environment's database. [How](backend.md)
- **See what your ORM really sends.** The Logs page shows every statement with its duration, so an N+1
  query is hard to miss.
- **Generate code from the live schema**: Prisma, jOOQ and other generators want a connection.
  [How](backend.md#generate-code-from-the-live-schema)
- **Compare environments that live in different pgAdmins.** Add both instances and open them side by
  side in one IDE.
- **Schedule a report** with `cron` and `psql` instead of exporting from the browser every Monday.
  [How](psql.md#run-a-script-on-a-schedule)
- **Join a local table with a remote one**, for example a spreadsheet you were sent with the orders it
  is about. [How](local-copy.md)

# How to query a database behind pgAdmin from Python

pgAdmin has no public API for running queries, and scripting its web pages by hand means dealing with
logins, CSRF tokens and paging. [pgadmin-bridge](../../README.md) does that part and gives your script
an ordinary PostgreSQL connection. [Set it up](README.md#set-it-up-once), then:

```python
import psycopg

dsn = "host=127.0.0.1 port=5432 user=orders-primary dbname=shop sslmode=disable"
with psycopg.connect(dsn, password=password, autocommit=True) as conn:
    for row in conn.execute("select id, total from orders where status = %s", ("paid",)):
        print(row)
```

`user` is the server's name in the pgAdmin tree, `password` is the proxy password of the bridge.

## pandas and notebooks

```python
import pandas as pd
import sqlalchemy as sa

url = sa.URL.create("postgresql+psycopg", "orders-primary", password, "127.0.0.1", 5432, "shop", {"sslmode": "disable"})
engine = sa.create_engine(url)
orders = pd.read_sql("select date_trunc('day', created_at) as day, sum(total) from orders group by 1", engine)
```

Let the database do the grouping: pgAdmin holds a whole result in memory, and the bridge stops at
100,000 rows by default (**Row cap** in Settings).

## Other drivers

psycopg 3, psycopg2 with server-side cursors, asyncpg, SQLAlchemy with table reflection, and pandas are
checked against a real pgAdmin. `COPY` is not supported, so use `executemany` instead of `copy_from`.

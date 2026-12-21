# Database connection pooling

provider-sql reuses bounded database connection pools for the queries it issues,
instead of opening a fresh connection for every query. Pools are shared
process-wide: every managed resource that connects to the same database with
the same settings shares one pool. This caps the number of connections the
provider holds against a server.

The pool is tunable per `ProviderConfig` for all three databases - MySQL,
PostgreSQL, and MSSQL - in both their cluster-scoped (e.g.
`mysql.sql.crossplane.io`) and namespaced (e.g. `mysql.sql.m.crossplane.io`)
API groups, as well as on `ClusterProviderConfig` for the namespaced APIs.

## Configuration

Add a `connectionPool` block to the ProviderConfig spec. Every field is
optional; any field you omit (or omitting `connectionPool` entirely) uses the
default.

```yaml
apiVersion: mysql.sql.crossplane.io/v1alpha1
kind: ProviderConfig
metadata:
  name: default
spec:
  credentials:
    source: MySQLConnectionSecret
    connectionSecretRef:
      namespace: default
      name: db-conn
  connectionPool:
    maxOpenConnections: 10
    maxIdleConnections: 5
    maxConnLifetime: 1h
    maxConnIdleTime: 10m
```

| Field | Default | Meaning |
|-------|---------|---------|
| `maxOpenConnections` | `10` | Maximum open connections in a pool. `0` means unlimited. |
| `maxIdleConnections` | `5` | Maximum idle connections retained in a pool. |
| `maxConnLifetime` | `1h` | Maximum time a connection may be reused before being closed. Go duration string (e.g. `30m`, `1h`). |
| `maxConnIdleTime` | `10m` | Maximum time a connection may sit idle before being closed. Go duration string. |

These map directly to the Go `database/sql` pool knobs
(`SetMaxOpenConns`, `SetMaxIdleConns`, `SetConnMaxLifetime`,
`SetConnMaxIdleTime`).

Full examples for every driver and scope:

- [`examples/cluster/mysql/config.yaml`](../examples/cluster/mysql/config.yaml)
- [`examples/cluster/postgresql/config.yaml`](../examples/cluster/postgresql/config.yaml)
- [`examples/cluster/mssql/config.yaml`](../examples/cluster/mssql/config.yaml)
- [`examples/namespaced/mysql/config.yaml`](../examples/namespaced/mysql/config.yaml)
- [`examples/namespaced/postgresql/config.yaml`](../examples/namespaced/postgresql/config.yaml)
- [`examples/namespaced/mssql/config.yaml`](../examples/namespaced/mssql/config.yaml)

## Behavior notes

- **One pool per database and settings.** Resources share a pool when they
  connect to the same server and database with the same credentials, TLS
  configuration and pool settings. The limits apply to each pool, not to the
  server: PostgreSQL and MSSQL resources that target a specific database, such
  as a `Grant` or `Schema`, use a pool for that database, so the provider can
  hold up to `maxIdleConnections` idle connections for each database it
  manages.
- **Credential rotation.** A password change produces a new pool; the old pool
  is closed and evicted after it goes unused (30 minutes), and its idle
  connections are reaped sooner by `maxConnIdleTime`.
- **TLS certificate rotation.** When a CA or client certificate referenced by
  `tlsConfig` changes, resources switch to a new pool on their next reconcile,
  so the new certificates are used right away. The old pool's idle connections
  are closed after `maxConnIdleTime`.
- **AWS IAM authentication.** A fresh token is still signed for every new
  physical connection.
- **Dropping a database.** PostgreSQL and MSSQL refuse to drop a database while
  connections to it are open, so the provider closes its own pooled connections
  to a database before it drops it.
- **Sizing.** Each controller reconciles up to `--max-reconcile-rate` (default
  `10`) resources concurrently. If you run many resources against one database,
  keep `maxOpenConnections` high enough that reconciles are not serialized
  waiting for a free connection, but within the server's own connection limit.

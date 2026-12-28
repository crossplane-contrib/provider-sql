# Database connection pooling

provider-sql reuses bounded database connection pools. Managed resources that
connect in the same way share one pool, so the provider does not open a new
connection for every query.

The pool is tunable per `ProviderConfig` for all three databases — MySQL,
PostgreSQL, and MSSQL — in both their cluster-scoped (e.g.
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
| `maxOpenConnections` | `10` | Maximum open connections per pool. `0` means unlimited. |
| `maxIdleConnections` | `5` | Maximum idle connections retained in the pool. |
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

## Behavior

- **One pool per connection identity.** Resources share a pool if they use the
  same driver, server, credentials, database, and TLS configuration. MySQL also
  uses a separate pool for each `binlog` value.
- **One pool per database on PostgreSQL and MSSQL.** A session is bound to one
  database, so `maxOpenConnections` limits the connections per database, not per
  server.
- **No idle connections to other databases.** The provider keeps idle connections
  only to the default database: `defaultDatabase` on PostgreSQL, and the default
  database of the login on MSSQL. PostgreSQL and MSSQL refuse `DROP DATABASE`
  while a session is connected. `maxIdleConnections` has no effect on
  connections to other databases.
- **Setting changes.** A changed `connectionPool` applies at the next reconcile.
  If two ProviderConfigs share a pool, the settings of the last reconcile apply.
- **Credential rotation.** A new password creates a new pool. The provider closes
  the old pool after 30 minutes without use.
- **CA and client certificate rotation.** If the certificates in `tlsConfig`
  change, the provider closes the affected pools at the next reconcile. New
  connections use the new certificates.
- **AWS IAM authentication.** The provider signs a new token for each new
  connection, not for each query. The signing region is part of the pool identity.
- **Sizing.** If many resources use one server, set `maxOpenConnections` high
  enough that reconciles do not wait for a free connection, but below the
  connection limit of the server.

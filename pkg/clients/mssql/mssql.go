/*
Copyright 2021 The Crossplane Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package mssql

import (
	"context"
	"database/sql"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"

	mssqldb "github.com/microsoft/go-mssqldb"
	"github.com/pkg/errors"

	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/managed"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"

	"github.com/crossplane-contrib/provider-sql/pkg/clients/pool"
	"github.com/crossplane-contrib/provider-sql/pkg/clients/xsql"
)

const (
	driverName = "sqlserver"

	errNotSupported = "%s not supported by MSSQL client"
)

type mssqlDB struct {
	dsn      string
	endpoint string
	port     string
	host     string
	database string
	pool     pool.Options
}

// New returns a new mssql database client. The pool options select and tune
// the shared connection pool used for all queries issued by this client.
func New(creds map[string][]byte, database string, poolOpts pool.Options) xsql.DB {
	endpoint := string(creds[xpv2.CredentialsSecretEndpointKey])
	port := string(creds[xpv2.CredentialsSecretPortKey])

	host := endpoint
	if port != "" {
		host = fmt.Sprintf("%s:%s", endpoint, port)
	}

	query := url.Values{}
	if database != "" {
		query.Add("database", database)
	}
	u := &url.URL{
		Scheme:   driverName,
		User:     url.UserPassword(string(creds[xpv2.CredentialsSecretUserKey]), string(creds[xpv2.CredentialsSecretPasswordKey])),
		Host:     host,
		RawQuery: query.Encode(),
	}
	return mssqlDB{
		dsn:      u.String(),
		endpoint: endpoint,
		port:     port,
		host:     host,
		database: database,
		pool:     poolOpts,
	}
}

// db returns the shared connection pool for this client's connection
// settings. It is owned by the pool cache and must not be closed.
func (c mssqlDB) db() (*sql.DB, error) {
	return pool.Get(driverName+"\x00"+c.dsn, c.target(c.database), c.pool.Config, func() (*sql.DB, error) {
		connector, err := mssqldb.NewConnector(c.dsn)
		if err != nil {
			return nil, err
		}
		// The driver's own dialer uses the same keep-alive interval.
		connector.Dialer = pool.Dialer{Dialer: net.Dialer{KeepAlive: 30 * time.Second}}
		return sql.OpenDB(pool.LimitConnector(c.target("").Server, c.pool.Config.MaxOpenConnsPerServer, connector)), nil
	})
}

func (c mssqlDB) target(database string) pool.Target {
	return pool.Target{Server: driverName + "\x00" + c.host, Database: database}
}

// CloseDatabase closes the pooled connections to database on this client's
// server, so that it can be dropped.
func (c mssqlDB) CloseDatabase(database string) {
	pool.CloseDatabase(c.target(database))
}

// ExecTx is unsupported in mssql.
func (c mssqlDB) ExecTx(_ context.Context, _ []xsql.Query) error {
	return errors.Errorf(errNotSupported, "transactions")
}

// Exec the supplied query.
func (c mssqlDB) Exec(ctx context.Context, q xsql.Query) error {
	d, err := c.db()
	if err != nil {
		return err
	}

	_, err = d.ExecContext(ctx, q.String, q.Parameters...)
	return err
}

// Query the supplied query.
func (c mssqlDB) Query(ctx context.Context, q xsql.Query) (*sql.Rows, error) {
	d, err := c.db()
	if err != nil {
		return nil, err
	}

	return d.QueryContext(ctx, q.String, q.Parameters...)
}

// Scan the results of the supplied query into the supplied destination.
func (c mssqlDB) Scan(ctx context.Context, q xsql.Query, dest ...interface{}) error {
	db, err := c.db()
	if err != nil {
		return err
	}

	return db.QueryRowContext(ctx, q.String, q.Parameters...).Scan(dest...)
}

// GetConnectionDetails returns the connection details for a user of this DB
func (c mssqlDB) GetConnectionDetails(username, password string) managed.ConnectionDetails {
	return managed.ConnectionDetails{
		xpv2.CredentialsSecretUserKey:     []byte(username),
		xpv2.CredentialsSecretPasswordKey: []byte(password),
		xpv2.CredentialsSecretEndpointKey: []byte(c.endpoint),
		xpv2.CredentialsSecretPortKey:     []byte(c.port),
	}
}

// GetServerVersion returns the MSSQL server version as an integer.
// For example, SQL Server 2022 (16.0.1125) returns 160000 (major*10000 + minor*100).
// Build number is ignored as it exceeds the encoding range.
func (c mssqlDB) GetServerVersion(ctx context.Context) (int, error) {
	db, err := c.db()
	if err != nil {
		return 0, err
	}

	var version string
	if err := db.QueryRowContext(ctx, "SELECT SERVERPROPERTY('ProductVersion')").Scan(&version); err != nil {
		return 0, err
	}

	return xsql.ParseVersion(version)
}

// QuoteIdentifier for mssql queries
func QuoteIdentifier(id string) string {
	return "[" + id + "]"
}

// QuoteValue for mssql queries
func QuoteValue(id string) string {
	return "'" + strings.ReplaceAll(id, "'", "''") + "'"
}

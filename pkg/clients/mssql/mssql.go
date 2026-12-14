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
	"encoding/hex"
	"fmt"
	"net/url"
	"strings"

	"github.com/google/uuid"
	"github.com/microsoft/go-mssqldb/azuread"
	"github.com/pkg/errors"

	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/managed"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"

	"github.com/crossplane-contrib/provider-sql/pkg/clients/xsql"
)

const (
	driverName                          = "sqlserver"
	azureWorkloadIdentityAuthentication = azuread.ActiveDirectoryWorkloadIdentity

	errNotSupported = "%s not supported by MSSQL client"
)

type mssqlDB struct {
	dsn      string
	endpoint string
	port     string
	driver   string
	authMode xsql.AuthenticationMode
}

// New returns a new mssql database client.
func New(creds map[string][]byte, database string) xsql.DB {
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
	authMode, _ := xsql.AuthenticationFromCredentials(creds)
	driver := driverName
	u := &url.URL{Scheme: driverName, Host: host}
	if authMode == xsql.AuthenticationModeAzureWorkloadIdentity {
		query.Add("fedauth", azureWorkloadIdentityAuthentication)
		driver = azuread.DriverName
	} else {
		u.User = url.UserPassword(string(creds[xpv2.CredentialsSecretUserKey]), string(creds[xpv2.CredentialsSecretPasswordKey]))
	}
	u.RawQuery = query.Encode()
	return mssqlDB{
		dsn:      u.String(),
		endpoint: endpoint,
		port:     port,
		driver:   driver,
		authMode: authMode,
	}
}

// ExecTx is unsupported in mssql.
func (c mssqlDB) ExecTx(_ context.Context, _ []xsql.Query) error {
	return errors.Errorf(errNotSupported, "transactions")
}

// Exec the supplied query.
func (c mssqlDB) Exec(ctx context.Context, q xsql.Query) error {
	d, err := sql.Open(c.driver, c.dsn)
	if err != nil {
		return err
	}
	defer d.Close() //nolint:errcheck

	_, err = d.ExecContext(ctx, q.String, q.Parameters...)
	return err
}

// Query the supplied query.
func (c mssqlDB) Query(ctx context.Context, q xsql.Query) (*sql.Rows, error) {
	d, err := sql.Open(c.driver, c.dsn)
	if err != nil {
		return nil, err
	}
	defer d.Close() //nolint:errcheck

	return d.QueryContext(ctx, q.String, q.Parameters...)
}

// Scan the results of the supplied query into the supplied destination.
func (c mssqlDB) Scan(ctx context.Context, q xsql.Query, dest ...interface{}) error {
	db, err := sql.Open(c.driver, c.dsn)
	if err != nil {
		return err
	}
	defer db.Close() //nolint:errcheck

	return db.QueryRowContext(ctx, q.String, q.Parameters...).Scan(dest...)
}

// GetConnectionDetails returns the connection details for a user of this DB
func (c mssqlDB) GetConnectionDetails(username, password string) managed.ConnectionDetails {
	details := managed.ConnectionDetails{
		xpv2.CredentialsSecretUserKey:     []byte(username),
		xpv2.CredentialsSecretEndpointKey: []byte(c.endpoint),
		xpv2.CredentialsSecretPortKey:     []byte(c.port),
	}
	if c.authMode == xsql.AuthenticationModeAzureWorkloadIdentity {
		details["authentication"] = []byte(xsql.AuthenticationModeAzureWorkloadIdentity)
	} else {
		details[xpv2.CredentialsSecretPasswordKey] = []byte(password)
	}
	return details
}

// GetServerVersion returns the MSSQL server version as an integer.
// For example, SQL Server 2022 (16.0.1125) returns 160000 (major*10000 + minor*100).
// Build number is ignored as it exceeds the encoding range.
func (c mssqlDB) GetServerVersion(ctx context.Context) (int, error) {
	db, err := sql.Open(driverName, c.dsn)
	if err != nil {
		return 0, err
	}
	defer db.Close() //nolint:errcheck

	var version string
	if err := db.QueryRowContext(ctx, "SELECT SERVERPROPERTY('ProductVersion')").Scan(&version); err != nil {
		return 0, err
	}

	return xsql.ParseVersion(version)
}

// QuoteIdentifier for mssql queries
func QuoteIdentifier(id string) string {
	return "[" + strings.ReplaceAll(id, "]", "]]") + "]"
}

// QuoteValue for mssql queries
func QuoteValue(id string) string {
	return "'" + strings.ReplaceAll(id, "'", "''") + "'"
}

// AzureEntraSID converts an Entra object ID to the binary SID representation
// used by SQL Server's uniqueidentifier type. SQL Server stores the first
// three UUID components in little-endian byte order.
func AzureEntraSID(objectID string) (string, error) {
	id, err := uuid.Parse(objectID)
	if err != nil {
		return "", err
	}
	b := [16]byte(id)
	reverse := func(data []byte) {
		for left, right := 0, len(data)-1; left < right; left, right = left+1, right-1 {
			data[left], data[right] = data[right], data[left]
		}
	}
	reverse(b[0:4])
	reverse(b[4:6])
	reverse(b[6:8])
	return "0x" + hex.EncodeToString(b[:]), nil
}

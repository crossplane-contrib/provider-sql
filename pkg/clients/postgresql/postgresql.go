package postgresql

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"net"
	"net/url"
	"strings"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/crossplane-contrib/provider-sql/pkg/clients/xsql"
	"github.com/lib/pq"
	"github.com/lib/pq/pqerror"

	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/managed"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
)

const (
	// https://www.postgresql.org/docs/current/errcodes-appendix.html
	// These are not available as part of the pq library.
	pqInvalidCatalog = pqerror.Code("3D000")

	// redactedPassword replaces the password in the DSN that error messages show.
	redactedPassword = "xxxxx"

	defaultAzurePostgreSQLTokenScope = "https://ossrdbms-aad.database.windows.net/.default"
)

type postgresDB struct {
	dsn              string
	redacted         string
	username         string
	password         string
	endpoint         string
	port             string
	database         string
	sslmode          string
	passwordProvider xsql.PasswordProvider
	authMode         xsql.AuthenticationMode
	tokenScope       string
	tokenCredential  azcore.TokenCredential
	credentialErr    error
}

// New returns a new PostgreSQL database client. The default database name is
// an empty string. The underlying pq library will default to either using the
// value of PGDATABASE, or if unset, the hardcoded string 'postgres'.
// The sslmode defines the mode used to set up the connection for the provider.
func New(creds map[string][]byte, database, sslmode string) xsql.DB {
	return newPostgresDB(creds, database, sslmode, nil)
}

// NewWithPasswordProvider configures credentials generated for each physical connection.
func NewWithPasswordProvider(creds map[string][]byte, database, sslmode string, password xsql.PasswordProvider) xsql.DB {
	return newPostgresDB(creds, database, sslmode, password)
}

func newPostgresDB(creds map[string][]byte, database, sslmode string, passwordProvider xsql.PasswordProvider) postgresDB {
	endpoint := string(creds[xpv2.CredentialsSecretEndpointKey])
	port := string(creds[xpv2.CredentialsSecretPortKey])
	username := string(creds[xpv2.CredentialsSecretUserKey])
	password := string(creds[xpv2.CredentialsSecretPasswordKey])
	authMode, tokenScope := xsql.AuthenticationFromCredentials(creds)

	var tokenCredential azcore.TokenCredential
	var credentialErr error
	if authMode == xsql.AuthenticationModeAzureWorkloadIdentity {
		if tokenScope == "" {
			tokenScope = defaultAzurePostgreSQLTokenScope
		}
		tokenCredential, credentialErr = azidentity.NewWorkloadIdentityCredential(nil)
	}

	if passwordProvider != nil || authMode == xsql.AuthenticationModeAzureWorkloadIdentity {
		// Do not retain credentials that are supplied dynamically.
		password = ""
	}

	masked := redactedPassword
	if password == "" {
		masked = ""
	}
	return postgresDB{
		dsn:              DSN(username, password, endpoint, port, database, connectionSSLMode(sslmode)),
		redacted:         DSN(username, masked, endpoint, port, database, connectionSSLMode(sslmode)),
		username:         username,
		password:         password,
		endpoint:         endpoint,
		port:             port,
		database:         database,
		sslmode:          sslmode,
		passwordProvider: passwordProvider,
		authMode:         authMode,
		tokenScope:       tokenScope,
		tokenCredential:  tokenCredential,
		credentialErr:    credentialErr,
	}
}

func (c postgresDB) open(ctx context.Context) (*sql.DB, error) {
	dsn := c.dsn
	if c.authMode == xsql.AuthenticationModeAzureWorkloadIdentity {
		var err error
		dsn, err = c.connectionString(ctx)
		if err != nil {
			return nil, err
		}
	}
	cfg, err := pq.NewConfig(dsn)
	if err != nil {
		return nil, c.redact(err)
	}
	if strings.HasPrefix(c.sslmode, "pqgo-provider-sql-postgresql-") {
		// Apply the selected CA after parsing environment defaults. In particular,
		// PGSSLROOTCERT must not replace or supplement a ProviderConfig's roots.
		cfg.SSLMode = pq.SSLMode(c.sslmode)
		cfg.SSLRootCert = ""
	}
	if c.passwordProvider == nil {
		connector, err := pq.NewConnectorConfig(cfg)
		if err != nil {
			return nil, err
		}
		return sql.OpenDB(connector), nil
	}
	return sql.OpenDB(&xsql.PasswordConnector{
		Password:  c.passwordProvider,
		SQLDriver: &pq.Driver{},
		NewConnector: func(password string) (driver.Connector, error) {
			next := cfg.Clone()
			next.Password = password
			return pq.NewConnectorConfig(next)
		},
	}), nil
}

func connectionSSLMode(mode string) string {
	if strings.HasPrefix(mode, "pqgo-provider-sql-postgresql-") {
		// Parse with a standard verifying mode before applying the registered
		// CA config. This also accepts PGSSLROOTCERT=system without allowing that
		// process-wide setting to override the selected Secret.
		return "verify-full"
	}
	return mode
}

// redact masks the password in DSN parse errors. lib/pq reports a DSN it
// cannot parse as a *url.Error that carries the whole DSN, and the error
// ends up in status conditions and events. Text that wraps the *url.Error
// is kept.
func (c postgresDB) redact(err error) error {
	var uerr *url.Error
	if !errors.As(err, &uerr) {
		return err
	}
	masked := *uerr
	masked.URL = c.redacted
	msg := err.Error()
	if !strings.Contains(msg, uerr.Error()) {
		// The wrapper doesn't print the *url.Error as is, so its text might
		// still carry the password in another form.
		return &masked
	}
	return &redactedError{msg: strings.Replace(msg, uerr.Error(), masked.Error(), 1), err: &masked}
}

// redactedError is an error that wrapped a DSN parse error, with the
// password masked in its message. It unwraps to the masked *url.Error.
type redactedError struct {
	msg string
	err error
}

func (e *redactedError) Error() string { return e.msg }

func (e *redactedError) Unwrap() error { return e.err }

// EnsureTLS requires encryption without weakening configured verification.
// Kubernetes defaults an omitted sslMode to verify-full; empty handles callers
// that construct ProviderConfigs without API-server defaulting.
func EnsureTLS(mode string) string {
	if mode == "" || mode == "disable" || mode == "allow" || mode == "prefer" {
		return "require"
	}
	return mode
}

func (c postgresDB) connectionString(ctx context.Context) (string, error) {
	if c.credentialErr != nil {
		return "", c.credentialErr
	}
	password := c.password
	if c.authMode == xsql.AuthenticationModeAzureWorkloadIdentity {
		token, err := c.tokenCredential.GetToken(ctx, policy.TokenRequestOptions{Scopes: []string{c.tokenScope}})
		if err != nil {
			return "", err
		}
		password = token.Token
	}
	return DSN(c.username, password, c.endpoint, c.port, c.database, connectionSSLMode(c.sslmode)), nil
}

// DSN returns the DSN URL
func DSN(username, password, endpoint, port, database, sslmode string) string {
	// Keep database names and credentials separate from connection options.
	connection := url.URL{
		Scheme:   "postgres",
		User:     url.UserPassword(username, password),
		Host:     net.JoinHostPort(xsql.Host(endpoint), port),
		Path:     "/" + database,
		RawQuery: url.Values{"sslmode": {sslmode}}.Encode(),
	}
	return connection.String()
}

// ExecTx executes an array of queries, committing if all are successful and
// rolling back immediately on failure.
func (c postgresDB) ExecTx(ctx context.Context, ql []xsql.Query) error {
	d, err := c.open(ctx)
	if err != nil {
		return err
	}

	defer d.Close() //nolint:errcheck

	return execTx(ctx, d, ql)
}

// execTx runs ql in one transaction on d.
func execTx(ctx context.Context, d *sql.DB, ql []xsql.Query) error {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		d.Close() //nolint:errcheck
		return err
	}
	// No-op once Commit has run.
	defer tx.Rollback() //nolint:errcheck

	for _, q := range ql {
		if _, err = tx.ExecContext(ctx, q.String, q.Parameters...); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Exec the supplied query.
func (c postgresDB) Exec(ctx context.Context, q xsql.Query) error {
	d, err := c.open(ctx)
	if err != nil {
		return err
	}
	defer d.Close() //nolint:errcheck

	_, err = d.ExecContext(ctx, q.String, q.Parameters...)
	return err
}

// Query the supplied query.
func (c postgresDB) Query(ctx context.Context, q xsql.Query) (*sql.Rows, error) {
	d, err := c.open(ctx)
	if err != nil {
		return nil, err
	}
	defer d.Close() //nolint:errcheck

	rows, err := d.QueryContext(ctx, q.String, q.Parameters...)
	return rows, err
}

// Scan the results of the supplied query into the supplied destination.
func (c postgresDB) Scan(ctx context.Context, q xsql.Query, dest ...interface{}) error {
	db, err := c.open(ctx)
	if err != nil {
		return err
	}
	defer db.Close() //nolint:errcheck

	return db.QueryRowContext(ctx, q.String, q.Parameters...).Scan(dest...)
}

// GetConnectionDetails returns the connection details for a user of this DB
func (c postgresDB) GetConnectionDetails(username, password string) managed.ConnectionDetails {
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

// GetServerVersion returns the PostgreSQL server version as an integer.
// For example, PostgreSQL 16.2 returns 160002 (major*10000 + minor).
func (c postgresDB) GetServerVersion(ctx context.Context) (int, error) {
	db, err := c.open(ctx)
	if err != nil {
		return 0, err
	}
	defer db.Close() //nolint:errcheck

	var version int
	if err := db.QueryRowContext(ctx, "SELECT current_setting('server_version_num')::int").Scan(&version); err != nil {
		return 0, err
	}

	return version, nil
}

// IsInvalidCatalog returns true if passed a pq error indicating
// that the database does not exist.
func IsInvalidCatalog(err error) bool {
	var pqErr *pq.Error
	if errors.As(err, &pqErr) {
		return pqErr.Code == pqInvalidCatalog
	}
	return false
}

package xsql

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"database/sql"

	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/managed"
)

// A Query that may be run against a DB.
type Query struct {
	String     string
	Parameters []interface{}
}

// A DB client.
type DB interface {
	Exec(ctx context.Context, q Query) error
	ExecTx(cts context.Context, ql []Query) error
	Scan(ctx context.Context, q Query, dest ...interface{}) error
	Query(ctx context.Context, q Query) (*sql.Rows, error)
	GetConnectionDetails(username, password string) managed.ConnectionDetails
	GetServerVersion(ctx context.Context) (int, error)
}

// A DatabaseCloser closes the pooled connections a client keeps to a database.
type DatabaseCloser interface {
	CloseDatabase(database string)
}

// CloseDatabase closes the pooled connections to database on db's server, if
// db pools its connections. Call it before dropping the database, which the
// server refuses while connections to it are open.
func CloseDatabase(db DB, database string) {
	if c, ok := db.(DatabaseCloser); ok {
		c.CloseDatabase(database)
	}
}

// Fingerprint returns a digest of the certificate data a TLS configuration was
// built from. A client that selects a registered TLS configuration by name adds
// its fingerprint to the connection pool key, so that connections verified
// with replaced certificates are not reused.
func Fingerprint(material ...[]byte) string {
	h := sha256.New()
	for _, m := range material {
		// Prefix each part with its length, so that parts cannot run together.
		_ = binary.Write(h, binary.BigEndian, uint64(len(m)))
		h.Write(m)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// ParseVersion parses a database version string into an integer
// encoded as major*10000 + minor*100 + patch.
// Suffixes after '-' are stripped (e.g. "8.0.35-ubuntu" → 80035).
// Patch values above 99 are ignored (e.g. MSSQL build numbers).
func ParseVersion(version string) (int, error) {
	if idx := strings.IndexByte(version, '-'); idx >= 0 {
		version = version[:idx]
	}

	parts := strings.SplitN(version, ".", 3)
	if len(parts) < 2 {
		return 0, fmt.Errorf("unexpected version format: %s", version)
	}

	major, err := strconv.Atoi(parts[0])
	if err != nil {
		return 0, fmt.Errorf("parsing major version %q: %w", parts[0], err)
	}

	minor, err := strconv.Atoi(parts[1])
	if err != nil {
		return 0, fmt.Errorf("parsing minor version %q: %w", parts[1], err)
	}

	var patch int
	if len(parts) == 3 {
		p, err := strconv.Atoi(parts[2])
		if err == nil && p <= 99 {
			patch = p
		}
	}

	return major*10000 + minor*100 + patch, nil
}

// IsNoRows returns true if the supplied error indicates no rows were returned.
func IsNoRows(err error) bool {
	return errors.Is(err, sql.ErrNoRows)
}

// WithoutEmptyValues returns a copy of cd without the keys whose value is
// empty. The connection publisher merges the published keys into the
// connection secret, so a key that is left out keeps its published value,
// while a key with an empty value would blank it.
func WithoutEmptyValues(cd managed.ConnectionDetails) managed.ConnectionDetails {
	out := make(managed.ConnectionDetails, len(cd))
	for k, v := range cd {
		if len(v) > 0 {
			out[k] = v
		}
	}
	return out
}

// RemapCredentialKeys returns a copy of data where standard Crossplane
// connection secret keys ("endpoint", "port", "username", "password")
// are populated from the custom key names defined in mapping.
// Entries with empty values are skipped. A nil or empty mapping returns
// data unchanged.
func RemapCredentialKeys(data map[string][]byte, mapping map[string]string) map[string][]byte {
	if len(mapping) == 0 {
		return data
	}
	remapped := make(map[string][]byte, len(data))
	for k, v := range data {
		remapped[k] = v
	}
	for standardKey, customKey := range mapping {
		if customKey != "" {
			if val, ok := data[customKey]; ok {
				remapped[standardKey] = val
			}
		}
	}
	return remapped
}

// Host returns the bare host of a Secret endpoint. v0.16.2 required IPv6 in
// brackets, with a zone escaped as in a URL: "[fe80::1%25eth0]" -> "fe80::1%eth0".
// net.JoinHostPort and url.URL add both back.
// https://pkg.go.dev/net#JoinHostPort, https://www.rfc-editor.org/rfc/rfc6874#section-2
func Host(endpoint string) string {
	host := strings.TrimSuffix(strings.TrimPrefix(endpoint, "["), "]")
	return strings.ReplaceAll(host, "%25", "%")
}

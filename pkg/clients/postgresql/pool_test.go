/*
Copyright 2026 The Crossplane Authors.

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

package postgresql

import (
	"context"
	"crypto/tls"
	"database/sql"
	"testing"

	"github.com/lib/pq"

	"github.com/crossplane-contrib/provider-sql/pkg/clients/pool"
	"github.com/crossplane-contrib/provider-sql/pkg/clients/xsql"

	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
)

var poolTestCreds = map[string][]byte{
	xpv2.CredentialsSecretEndpointKey: []byte("pool-test.example.com"),
	xpv2.CredentialsSecretPortKey:     []byte("5432"),
	xpv2.CredentialsSecretUserKey:     []byte("user"),
}

func poolOf(t *testing.T, c xsql.DB) *sql.DB {
	t.Helper()
	d, err := c.(postgresDB).db()
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestPoolKey(t *testing.T) {
	opts := pool.Options{Config: pool.Default}
	iam := pool.Options{Config: pool.Default, Identity: "aws-iam\x00eu-west-1"}
	token := func(context.Context) (string, error) { return "token", nil }
	for _, name := range []string{"provider-sql-postgresql-pool-test-a", "provider-sql-postgresql-pool-test-b"} {
		if err := pq.RegisterTLSConfig(name, &tls.Config{MinVersion: tls.VersionTLS12}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = pq.RegisterTLSConfig(name, nil) })
	}

	static := poolOf(t, New(poolTestCreds, "app", "verify-full", opts))
	if poolOf(t, New(poolTestCreds, "app", "verify-full", opts)) != static {
		t.Error("clients with the same settings should share a pool")
	}
	// Without a stored password the DSN is the same as an IAM client's.
	if poolOf(t, NewWithPasswordProvider(poolTestCreds, "app", "verify-full", token, iam)) == static {
		t.Error("a client that signs in with IAM should not share a pool with one that uses the stored password")
	}
	if poolOf(t, New(poolTestCreds, "other", "verify-full", opts)) == static {
		t.Error("clients connected to different databases should not share a pool")
	}
	a := poolOf(t, New(poolTestCreds, "app", "pqgo-provider-sql-postgresql-pool-test-a", opts))
	b := poolOf(t, New(poolTestCreds, "app", "pqgo-provider-sql-postgresql-pool-test-b", opts))
	if a == b {
		t.Error("clients that verify the server with different TLS configurations should not share a pool")
	}
	// A CA rotation registers the configuration again under the same name.
	if err := RegisterTLSConfig("provider-sql-postgresql-pool-test-a", &tls.Config{MinVersion: tls.VersionTLS12}, []byte("new CA")); err != nil {
		t.Fatal(err)
	}
	if poolOf(t, New(poolTestCreds, "app", "pqgo-provider-sql-postgresql-pool-test-a", opts)) == a {
		t.Error("a client should not reuse connections verified with a replaced CA")
	}
}

func TestCloseDatabase(t *testing.T) {
	opts := pool.Options{Config: pool.Default}
	app := New(poolTestCreds, "close-test-app", "verify-full", opts)
	admin := New(poolTestCreds, "close-test-admin", "verify-full", opts)
	appPool, adminPool := poolOf(t, app), poolOf(t, admin)

	xsql.CloseDatabase(admin, "close-test-app")

	if poolOf(t, app) == appPool {
		t.Error("the pool connected to the dropped database should have been closed")
	}
	if poolOf(t, admin) != adminPool {
		t.Error("the pool connected to another database should have been kept")
	}
}

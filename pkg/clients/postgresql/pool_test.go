package postgresql

import (
	"context"
	"testing"

	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"

	"github.com/crossplane-contrib/provider-sql/pkg/clients/pool"
	"github.com/crossplane-contrib/provider-sql/pkg/clients/xsql"
)

// The DSN hides the registered CA, the authentication mode and the IAM region,
// so two clients with an equal DSN must still not share a pool.
func TestPoolSeparation(t *testing.T) {
	creds := map[string][]byte{
		xpv2.CredentialsSecretEndpointKey: []byte("pool.example"),
		xpv2.CredentialsSecretPortKey:     []byte("5432"),
		xpv2.CredentialsSecretUserKey:     []byte("user"),
	}
	token := func(context.Context) (string, error) { return "token", nil }
	const caA, caB = "pqgo-provider-sql-postgresql-a", "pqgo-provider-sql-postgresql-b"
	eu, us := pool.Default, pool.Default
	eu.Region, us.Region = "eu-central-1", "us-east-1"

	base := newPostgresDB(creds, "postgres", caA, token, eu)
	want, err := base.open()
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		sslmode  string
		password xsql.PasswordProvider
		cfg      pool.Config
		shared   bool
	}{
		"Same":           {caA, token, eu, true},
		"CA":             {caB, token, eu, false},
		"Authentication": {caA, nil, eu, false},
		"Region":         {caA, token, us, false},
	} {
		t.Run(name, func(t *testing.T) {
			c := newPostgresDB(creds, "postgres", tc.sslmode, tc.password, tc.cfg)
			if c.dsn != base.dsn {
				t.Fatal("the DSNs must be equal for this test")
			}
			got, err := c.open()
			if err != nil {
				t.Fatal(err)
			}
			if (got == want) != tc.shared {
				t.Errorf("shared = %t, want %t", got == want, tc.shared)
			}
		})
	}
}

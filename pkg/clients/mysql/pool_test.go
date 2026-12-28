package mysql

import (
	"context"
	"crypto/tls"
	"net"
	"sync/atomic"
	"testing"

	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	driverMySQL "github.com/go-sql-driver/mysql"

	"github.com/crossplane-contrib/provider-sql/pkg/clients/pool"
	"github.com/crossplane-contrib/provider-sql/pkg/clients/xsql"
)

// The driver copies the registered TLS config into a pool, so a rotation must
// replace the pool.
func TestPooledConnectionUsesRotatedTLSConfig(t *testing.T) {
	const name = "pool-rotation-test"
	t.Cleanup(func() { driverMySQL.DeregisterTLSConfig(name) })

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close() //nolint:errcheck
				// Protocol 10, TLS-capable greeting, then a TLS handshake.
				greeting := append([]byte{10}, []byte("8.0.35\x00")...)
				greeting = append(greeting, 1, 0, 0, 0)
				greeting = append(greeting, []byte("12345678\x00")...)
				greeting = append(greeting, 0x00, 0x8a, 33, 2, 0, 8, 0, 21)
				greeting = append(greeting, make([]byte, 10)...)
				greeting = append(greeting, []byte("123456789012\x00mysql_clear_password\x00")...)
				if writeMySQLTestPacket(conn, 0, greeting) != nil {
					return
				}
				if _, err := readMySQLTestPacket(conn); err != nil {
					return
				}
				_ = tls.Server(conn, &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
					return nil, net.ErrClosed
				}}).Handshake()
			}()
		}
	}()
	host, port, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}

	mode := name
	creds := map[string][]byte{
		xpv2.CredentialsSecretEndpointKey: []byte(host),
		xpv2.CredentialsSecretPortKey:     []byte(port),
		xpv2.CredentialsSecretUserKey:     []byte("user"),
	}
	register := func(ca string, used *atomic.Int32) {
		t.Helper()
		if err := driverMySQL.RegisterTLSConfig(name, &tls.Config{
			MinVersion:         tls.VersionTLS12,
			ClientSessionCache: countingCache{used},
			ServerName:         "db.example",
		}); err != nil {
			t.Fatal(err)
		}
		pool.TLSRegistered(name, []byte(ca))
	}
	scan := func() {
		db := New(creds, &mode, nil, false, pool.Default)
		if err := db.Scan(context.Background(), xsql.Query{String: "SELECT 1"}, new(int)); err == nil {
			t.Fatal("the fake server never completes a handshake")
		}
	}

	var before, after atomic.Int32
	register("old", &before)
	scan()
	if before.Load() == 0 {
		t.Fatal("the first registered TLS config was not used")
	}
	used := before.Load()
	register("new", &after)
	scan()
	if after.Load() == 0 || before.Load() != used {
		t.Error("the pool kept the TLS config from before the rotation")
	}
}

// countingCache records that a TLS client handshake used its tls.Config.
type countingCache struct{ used *atomic.Int32 }

func (c countingCache) Get(string) (*tls.ClientSessionState, bool) { c.used.Add(1); return nil, false }
func (c countingCache) Put(string, *tls.ClientSessionState)        {}

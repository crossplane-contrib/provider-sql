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

package mysql

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"math/big"
	"net"
	"strings"
	"testing"
	"time"

	driverMySQL "github.com/go-sql-driver/mysql"

	"github.com/crossplane-contrib/provider-sql/pkg/clients/pool"
	"github.com/crossplane-contrib/provider-sql/pkg/clients/xsql"

	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
)

func TestPoolKey(t *testing.T) {
	creds := map[string][]byte{
		xpv2.CredentialsSecretEndpointKey: []byte("db.example.com"),
		xpv2.CredentialsSecretPortKey:     []byte("3306"),
		xpv2.CredentialsSecretUserKey:     []byte("user"),
	}
	opts := pool.Options{Config: pool.Default}
	iam := pool.Options{Config: pool.Default, Identity: "aws-iam\x00eu-west-1"}
	token := func(context.Context) (string, error) { return "token", nil }
	tlsMode := tlsVerify
	db := func(c xsql.DB) any {
		d, err := c.(mySQLDB).db()
		if err != nil {
			t.Fatal(err)
		}
		return d
	}

	static := db(New(creds, &tlsMode, nil, false, opts))
	if db(New(creds, &tlsMode, nil, false, opts)) != static {
		t.Error("clients with the same settings should share a pool")
	}
	if db(NewWithPasswordProvider(creds, &tlsMode, nil, false, token, iam)) == static {
		t.Error("a client that signs in with IAM should not share a pool with one that uses the stored password")
	}
	other := pool.Options{Config: pool.Default, Identity: "aws-iam\x00eu-central-1"}
	if db(NewWithPasswordProvider(creds, &tlsMode, nil, false, token, iam)) == db(NewWithPasswordProvider(creds, &tlsMode, nil, false, token, other)) {
		t.Error("clients that sign IAM tokens for different regions should not share a pool")
	}
}

// A CA rotation registers the TLS configuration again under the same name, so
// the DSN stays the same. The client must still switch to a pool that verifies
// the server with the new CA.
func TestPoolFollowsReregisteredTLSConfig(t *testing.T) {
	newCA := func() (*x509.Certificate, *ecdsa.PrivateKey) {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
		if err != nil {
			t.Fatal(err)
		}
		cert, err := x509.ParseCertificate(der)
		if err != nil {
			t.Fatal(err)
		}
		return cert, key
	}
	oldCA, _ := newCA()
	serverCA, serverCAKey := newCA()
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leaf := &x509.Certificate{SerialNumber: big.NewInt(2), NotBefore: serverCA.NotBefore, NotAfter: serverCA.NotAfter, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, KeyUsage: x509.KeyUsageDigitalSignature}
	leafDER, err := x509.CreateCertificate(rand.Reader, leaf, serverCA, &leafKey.PublicKey, serverCAKey)
	if err != nil {
		t.Fatal(err)
	}

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close() //nolint:errcheck
	go serveTLSHandshakes(listener, tls.Certificate{Certificate: [][]byte{leafDER}, PrivateKey: leafKey})

	roots := func(ca *x509.Certificate) *tls.Config {
		p := x509.NewCertPool()
		p.AddCert(ca)
		return &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: p}
	}
	name := "pool-rotation-test"
	if err := RegisterTLSConfig(name, roots(oldCA), oldCA.Raw); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { driverMySQL.DeregisterTLSConfig(name) })

	host, port, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	c := New(map[string][]byte{
		xpv2.CredentialsSecretEndpointKey: []byte(host),
		xpv2.CredentialsSecretPortKey:     []byte(port),
		xpv2.CredentialsSecretUserKey:     []byte("user"),
		xpv2.CredentialsSecretPasswordKey: []byte("password"),
	}, &name, nil, false, pool.Options{Config: pool.Default}).(mySQLDB)
	before, err := c.db()
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.Scan(ctx, xsql.Query{String: "SELECT 1"}, new(int)); err == nil || !strings.Contains(err.Error(), "unknown authority") {
		t.Fatalf("want the old CA to reject the server, got %v", err)
	}

	if err := RegisterTLSConfig(name, roots(serverCA), serverCA.Raw); err != nil {
		t.Fatal(err)
	}
	if err := c.Scan(ctx, xsql.Query{String: "SELECT 1"}, new(int)); err == nil || !strings.Contains(err.Error(), "TLS accepted") {
		t.Fatalf("want the new CA to accept the server, got %v", err)
	}
	if after, _ := c.db(); after == before {
		t.Error("the client should have switched to a new pool")
	}
}

// serveTLSHandshakes answers each connection with a MySQL greeting, upgrades
// it to TLS and, if the handshake succeeds, rejects the authentication packet
// with a recognizable error.
func serveTLSHandshakes(listener net.Listener, cert tls.Certificate) {
	for {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		go func() {
			defer conn.Close() //nolint:errcheck
			_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
			const capabilities uint32 = 1 | 512 | 2048 | 8192 | 32768 | 524288
			greeting := append([]byte{10}, []byte("8.4-test\x00")...)
			greeting = append(greeting, 1, 0, 0, 0)
			greeting = append(greeting, []byte("12345678\x00")...)
			greeting = append(greeting, byte(capabilities&255), byte((capabilities>>8)&255), 45, 2, 0, byte((capabilities>>16)&255), byte((capabilities>>24)&255), 21)
			greeting = append(greeting, make([]byte, 10)...)
			greeting = append(greeting, []byte("123456789012\x00mysql_native_password\x00")...)
			if writeMySQLTestPacket(conn, 0, greeting) != nil {
				return
			}
			if _, err := readMySQLTestPacket(conn); err != nil {
				return
			}
			secure := tls.Server(conn, &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert}})
			if secure.Handshake() != nil {
				return
			}
			if _, err := readMySQLTestPacket(secure); err != nil {
				return
			}
			_ = writeMySQLTestPacket(secure, 3, append([]byte{255, 0x15, 0x04, '#', '2', '8', '0', '0', '0'}, []byte("TLS accepted")...))
		}()
	}
}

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

package mssql

import (
	"context"
	"net"
	"sync/atomic"
	"testing"
	"time"

	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"

	"github.com/crossplane-contrib/provider-sql/pkg/clients/pool"
	"github.com/crossplane-contrib/provider-sql/pkg/clients/xsql"
)

func TestServerLimitSpansDatabases(t *testing.T) {
	// A server that accepts connections and never answers, so that the first
	// connection stays in use.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close() //nolint:errcheck
	var accepted atomic.Int32
	first := make(chan struct{}, 10)
	go func() {
		for {
			if _, err := l.Accept(); err != nil {
				return
			}
			accepted.Add(1)
			first <- struct{}{}
		}
	}()

	host, port, _ := net.SplitHostPort(l.Addr().String())
	creds := map[string][]byte{xpv2.CredentialsSecretEndpointKey: []byte(host), xpv2.CredentialsSecretPortKey: []byte(port)}
	cfg := pool.Default
	cfg.MaxOpenConnsPerServer = 1

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = New(creds, "a", pool.Options{Config: cfg}).Exec(ctx, xsql.Query{String: "SELECT 1"}) }()
	<-first

	short, stop := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer stop()
	if err := New(creds, "b", pool.Options{Config: cfg}).Exec(short, xsql.Query{String: "SELECT 1"}); err == nil {
		t.Error("Exec on a second database at the server limit: want an error")
	}
	if got := accepted.Load(); got != 1 {
		t.Errorf("server accepted %d connections, want 1", got)
	}
}

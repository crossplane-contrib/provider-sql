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

package pool

import (
	"context"
	"database/sql/driver"
	"fmt"
	"net"
	"sync"
	"time"
)

// limitRetryInterval is how often a connection attempt that waits for its
// server's limit checks again. A connection that turns idle in another pool
// sends no signal, so waiting has to poll.
const limitRetryInterval = 25 * time.Millisecond

// limitTimeout is how long a connection attempt waits for its server's limit
// before it fails. It is short, because the reconcile that waits occupies a
// worker that resources on other servers could use. It is a package variable
// so tests can shorten it.
var limitTimeout = 10 * time.Second

// server counts the open connections to one database server, across pools.
type server struct {
	mu   sync.Mutex
	open int
}

func (s *server) tryAcquire(limit int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if limit > 0 && s.open >= limit {
		return false
	}
	s.open++
	return true
}

func (s *server) release() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.open--
}

var (
	serversMu sync.Mutex
	servers   = map[string]*server{}
)

func serverFor(name string) *server {
	serversMu.Lock()
	defer serversMu.Unlock()
	s, ok := servers[name]
	if !ok {
		s = &server{}
		servers[name] = s
	}
	return s
}

// slot is one connection's place in its server's count. A driver may dial more
// than once for a connection, so the slot is given back when the last network
// connection dialed for it closes.
type slot struct {
	server *server

	mu       sync.Mutex
	refs     int
	released bool
}

func (s *slot) hold() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refs++
}

func (s *slot) drop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refs--
	if s.refs <= 0 && !s.released {
		s.released = true
		s.server.release()
	}
}

type slotKey struct{}

// LimitConnector returns a connector that counts the connections c opens
// towards the server's total, and that opens one only while the total is below
// limit. A limit of 0 counts the connections without limiting them. The driver
// behind c must dial with a Dialer.
//
// Each connector compares the total against its own limit, so that a low limit
// in one ProviderConfig does not hold back others that use the same server.
func LimitConnector(name string, limit int, c driver.Connector) driver.Connector {
	return &limitConnector{Connector: c, name: name, limit: limit}
}

type limitConnector struct {
	driver.Connector
	name  string
	limit int
}

func (c *limitConnector) Connect(ctx context.Context) (driver.Conn, error) {
	srv := serverFor(c.name)
	if err := c.acquire(ctx, srv); err != nil {
		return nil, err
	}
	// Hold the slot while connecting, so that a failed or retried dial does not
	// give it back early. From then on the dialed connection keeps it.
	s := &slot{server: srv, refs: 1}
	defer s.drop()
	return c.Connector.Connect(context.WithValue(ctx, slotKey{}, s))
}

func (c *limitConnector) acquire(ctx context.Context, srv *server) error {
	if srv.tryAcquire(c.limit) {
		return nil
	}
	timeout := time.NewTimer(limitTimeout)
	defer timeout.Stop()
	retry := time.NewTicker(limitRetryInterval)
	defer retry.Stop()
	for {
		// Idle connections to other databases count too. Make room by closing
		// those that have gone unused the longest.
		closeIdle(c.name)
		if srv.tryAcquire(c.limit) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timeout.C:
			return fmt.Errorf("no connection to the server became available within %s: maxOpenConnectionsPerServer is %d", limitTimeout, c.limit)
		case <-retry.C:
		}
	}
}

// closeIdle closes the idle connections of the least recently used pool on the
// given server that has any.
func closeIdle(name string) {
	mu.Lock()
	var oldest *entry
	for _, e := range cache {
		if e.target.Server == name && e.db.Stats().Idle > 0 && (oldest == nil || e.lastUsed.Before(oldest.lastUsed)) {
			oldest = e
		}
	}
	mu.Unlock()
	if oldest != nil {
		// database/sql closes the idle connections above a lowered maximum.
		oldest.db.SetMaxIdleConns(0)
		oldest.db.SetMaxIdleConns(oldest.maxIdle)
	}
}

// Dialer dials for a driver whose connector is wrapped by LimitConnector. It
// ties each network connection to the slot its connector acquired. Connections
// dialed outside of Connect, such as those lib/pq opens to cancel a query, have
// no slot: they are short-lived, and must not wait for the query they cancel.
type Dialer struct{ net.Dialer }

// Dial implements the dialer interface of lib/pq.
func (d Dialer) Dial(network, address string) (net.Conn, error) {
	return d.DialContext(context.Background(), network, address)
}

// DialTimeout implements the dialer interface of lib/pq.
func (d Dialer) DialTimeout(network, address string, timeout time.Duration) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return d.DialContext(ctx, network, address)
}

// DialContext implements the dialer interfaces of lib/pq and go-mssqldb.
func (d Dialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	conn, err := d.Dialer.DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	s, ok := ctx.Value(slotKey{}).(*slot)
	if !ok {
		return conn, nil
	}
	s.hold()
	return &slotConn{Conn: conn, slot: s}, nil
}

type slotConn struct {
	net.Conn
	slot *slot
	once sync.Once
}

func (c *slotConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(c.slot.drop)
	return err
}

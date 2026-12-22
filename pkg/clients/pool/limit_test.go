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
	"database/sql"
	"database/sql/driver"
	"errors"
	"net"
	"strings"
	"testing"
	"time"
)

// dialConnector opens a network connection the way the real drivers do, through
// Dialer and with the context given to Connect.
type dialConnector struct {
	addr string
	// err fails Connect after the network connection was opened and closed.
	err error
}

func (c dialConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := Dialer{}.DialContext(ctx, "tcp", c.addr)
	if err != nil {
		return nil, err
	}
	if c.err != nil {
		_ = conn.Close()
		return nil, c.err
	}
	return netConn{conn}, nil
}

func (dialConnector) Driver() driver.Driver { return fakeDriver{} }

type netConn struct{ net.Conn }

func (netConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("fake") }
func (netConn) Begin() (driver.Tx, error)           { return nil, errors.New("fake") }

func listen(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			if _, err := l.Accept(); err != nil {
				return
			}
		}
	}()
	return l.Addr().String()
}

// limited returns the shared pool for a database on the server at addr.
func limited(t *testing.T, addr, database string, limit int) *sql.DB {
	t.Helper()
	cfg := Default
	cfg.MaxOpenConnsPerServer = limit
	db, err := Get(database, Target{Server: addr, Database: database}, cfg, func() (*sql.DB, error) {
		return sql.OpenDB(LimitConnector(addr, limit, dialConnector{addr: addr})), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return db
}

func use(t *testing.T, db *sql.DB) *sql.Conn {
	t.Helper()
	c, err := db.Conn(context.Background())
	if err != nil {
		t.Fatalf("Conn: %v", err)
	}
	return c
}

func openTo(addr string) int {
	s := serverFor(addr)
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.open
}

func shortLimitTimeout(t *testing.T) {
	t.Helper()
	old := limitTimeout
	limitTimeout = 100 * time.Millisecond
	t.Cleanup(func() { limitTimeout = old })
}

func TestLimitClosesIdleConnectionsToOtherDatabases(t *testing.T) {
	resetCache(t)
	addr := listen(t)

	base := time.Unix(0, 0)
	for i, database := range []string{"oldest", "newer"} {
		now = func() time.Time { return base.Add(time.Duration(i) * time.Second) }
		_ = use(t, limited(t, addr, database, 2)).Close()
	}
	now = func() time.Time { return base.Add(time.Minute) }
	c := use(t, limited(t, addr, "third", 2))
	defer c.Close() //nolint:errcheck

	if got := openTo(addr); got != 2 {
		t.Errorf("open connections = %d, want 2", got)
	}
	now = func() time.Time { return base }
	if got := limited(t, addr, "oldest", 2).Stats().Idle; got != 0 {
		t.Errorf("least recently used pool keeps %d idle connections, want 0", got)
	}
	if got := limited(t, addr, "newer", 2).Stats().Idle; got != 1 {
		t.Errorf("more recently used pool keeps %d idle connections, want 1", got)
	}

	// The pool that made room can still retain idle connections afterwards.
	_ = c.Close()
	db := limited(t, addr, "oldest", 2)
	_ = use(t, db).Close()
	if got := db.Stats().Idle; got != 1 {
		t.Errorf("reused pool retains %d idle connections, want 1", got)
	}
}

func TestLimitWaitsForBusyConnection(t *testing.T) {
	resetCache(t)
	shortLimitTimeout(t)
	addr := listen(t)

	busy := use(t, limited(t, addr, "a", 1))
	_, err := limited(t, addr, "b", 1).Conn(context.Background())
	if err == nil || !strings.Contains(err.Error(), "maxOpenConnectionsPerServer is 1") {
		t.Errorf("Conn at the limit: got error %v, want one that names the setting", err)
	}

	limitTimeout = 10 * time.Second
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := limited(t, addr, "b", 1).Conn(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Conn with an expiring context: got error %v, want %v", err, context.DeadlineExceeded)
	}

	time.AfterFunc(50*time.Millisecond, func() { _ = busy.Close() })
	_ = use(t, limited(t, addr, "b", 1)).Close()
	if got := openTo(addr); got != 1 {
		t.Errorf("open connections = %d, want 1", got)
	}
}

func TestLimitAppliesToItsOwnPools(t *testing.T) {
	resetCache(t)
	shortLimitTimeout(t)
	addr := listen(t)

	defer use(t, limited(t, addr, "strict", 1)).Close() //nolint:errcheck
	// Another ProviderConfig for the same server is not held to the limit of 1,
	// but its connections count towards it.
	defer use(t, limited(t, addr, "unlimited", 0)).Close() //nolint:errcheck
	defer use(t, limited(t, addr, "higher", 3)).Close()    //nolint:errcheck
	if got := openTo(addr); got != 3 {
		t.Errorf("open connections = %d, want 3", got)
	}
	if _, err := limited(t, addr, "higher-2", 3).Conn(context.Background()); err == nil {
		t.Error("Conn: want an error when connections of all pools reach the limit")
	}
	if c, err := limited(t, listen(t), "other-server", 1).Conn(context.Background()); err != nil {
		t.Errorf("Conn to another server: %v", err)
	} else {
		_ = c.Close()
	}
}

func TestLimitReleasesFailedConnections(t *testing.T) {
	addr := listen(t)
	boom := errors.New("boom")
	for range 3 {
		if _, err := LimitConnector(addr, 1, dialConnector{addr: addr, err: boom}).Connect(context.Background()); !errors.Is(err, boom) {
			t.Fatalf("Connect: got error %v, want %v", err, boom)
		}
		if _, err := LimitConnector(addr, 1, dialConnector{addr: "127.0.0.1:0"}).Connect(context.Background()); err == nil {
			t.Fatal("Connect to an unreachable server: want an error")
		}
	}
	if got := openTo(addr); got != 0 {
		t.Errorf("open connections = %d, want 0", got)
	}

	c, err := LimitConnector(addr, 1, dialConnector{addr: addr}).Connect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// Drivers may close a network connection more than once.
	_ = c.Close()
	_ = c.Close()
	if got := openTo(addr); got != 0 {
		t.Errorf("open connections after Close = %d, want 0", got)
	}
}

func TestDialerOutsideConnectNeedsNoSlot(t *testing.T) {
	addr := listen(t)
	c, err := LimitConnector(addr, 1, dialConnector{addr: addr}).Connect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close() //nolint:errcheck
	// lib/pq cancels a query by dialing again, while the server is at its limit.
	cancel, err := Dialer{}.DialTimeout("tcp", addr, time.Second)
	if err != nil {
		t.Fatalf("DialTimeout: %v", err)
	}
	_ = cancel.Close()
	if got := openTo(addr); got != 1 {
		t.Errorf("open connections = %d, want 1", got)
	}
}

func TestLimitConcurrent(t *testing.T) {
	resetCache(t)
	addr := listen(t)
	const limit = 3
	done := make(chan error)
	for i := range 60 {
		db := limited(t, addr, string(rune('a'+i%12)), limit)
		go func() {
			c, err := db.Conn(context.Background())
			if err == nil {
				if n := openTo(addr); n > limit {
					err = errors.New("over the limit")
				}
				time.Sleep(time.Millisecond)
				_ = c.Close()
			}
			done <- err
		}()
	}
	for range 60 {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
}

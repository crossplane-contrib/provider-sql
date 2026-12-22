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
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// fakeConnector yields a non-nil *sql.DB via sql.OpenDB without needing a
// registered driver. The tests never actually query, so Connect only needs to
// exist; the resulting *sql.DB can be cached, compared by pointer, and closed.
type fakeConnector struct{}

func (fakeConnector) Connect(context.Context) (driver.Conn, error) { return nil, errors.New("fake") }
func (fakeConnector) Driver() driver.Driver                        { return fakeDriver{} }

type fakeDriver struct{}

func (fakeDriver) Open(string) (driver.Conn, error) { return nil, errors.New("fake") }

func openFake() (*sql.DB, error) { return sql.OpenDB(fakeConnector{}), nil }

var target = Target{Server: "postgres\x00db.example.org:5432", Database: "app"}

// resetCache clears package state between tests and restores the real clock
// afterwards.
func resetCache(t *testing.T) {
	t.Helper()
	mu.Lock()
	cache = map[string]*entry{}
	mu.Unlock()
	now = time.Now
	t.Cleanup(func() {
		mu.Lock()
		for k, e := range cache {
			_ = e.db.Close()
			delete(cache, k)
		}
		mu.Unlock()
		now = time.Now
	})
}

// isClosed reports whether db was closed. database/sql does not export the
// error it returns for a closed DB, so this matches its text.
func isClosed(db *sql.DB) bool {
	err := db.Ping()
	return err != nil && err.Error() == "sql: database is closed"
}

func TestGetReusesSamePool(t *testing.T) {
	resetCache(t)

	a, err := Get("key-1", target, Default, openFake)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	b, err := Get("key-1", target, Default, openFake)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if a != b {
		t.Errorf("expected the same *sql.DB for the same key, got two different pools")
	}
}

func TestGetDistinctPoolsPerKey(t *testing.T) {
	resetCache(t)

	a, _ := Get("key-1", target, Default, openFake)
	b, _ := Get("key-2", target, Default, openFake)
	if a == b {
		t.Errorf("expected distinct pools for distinct keys")
	}
	if len(cache) != 2 {
		t.Errorf("expected 2 cached pools, got %d", len(cache))
	}
}

func TestGetDistinctPoolsPerConfig(t *testing.T) {
	resetCache(t)

	other := Default
	other.MaxOpenConns = 3
	a, _ := Get("key-1", target, Default, openFake)
	b, _ := Get("key-1", target, other, openFake)
	if a == b {
		t.Errorf("expected distinct pools when the pool config differs for the same key")
	}
	if got := b.Stats().MaxOpenConnections; got != 3 {
		t.Errorf("MaxOpenConnections = %d, want 3", got)
	}
}

func TestIdleSweepEvictsStalePools(t *testing.T) {
	resetCache(t)

	base := time.Unix(0, 0)
	now = func() time.Time { return base }

	first, _ := Get("key-1", target, Default, openFake)

	// Advance the clock beyond idleTTL, then touch a different key. The stale
	// pool for key-1 must be swept and closed.
	now = func() time.Time { return base.Add(idleTTL + time.Minute) }
	if _, err := Get("key-2", target, Default, openFake); err != nil {
		t.Fatalf("Get: %v", err)
	}
	if len(cache) != 1 {
		t.Errorf("expected only key-2 to stay cached, got %d pools", len(cache))
	}
	if !isClosed(first) {
		t.Errorf("stale pool for key-1 was not closed")
	}

	// A fresh Get for key-1 must now yield a new pool, not the evicted one.
	again, _ := Get("key-1", target, Default, openFake)
	if again == first {
		t.Errorf("expected a new pool after eviction, got the evicted one")
	}
}

func TestActivePoolNotSwept(t *testing.T) {
	resetCache(t)

	base := time.Unix(0, 0)
	now = func() time.Time { return base }
	a, _ := Get("key-1", target, Default, openFake)

	// Keep using it as the clock advances past idleTTL between calls; each Get
	// refreshes lastUsed so it must survive.
	for i := 1; i <= 5; i++ {
		now = func() time.Time { return base.Add(time.Duration(i) * (idleTTL - time.Minute)) }
		b, _ := Get("key-1", target, Default, openFake)
		if a != b {
			t.Fatalf("active pool was evicted at iteration %d", i)
		}
	}
}

func TestGetPropagatesOpenError(t *testing.T) {
	resetCache(t)

	wantErr := errors.New("boom")
	db, err := Get("key-1", target, Default, func() (*sql.DB, error) { return nil, wantErr })
	if !errors.Is(err, wantErr) {
		t.Errorf("Get: got err %v, want %v", err, wantErr)
	}
	if db != nil {
		t.Errorf("Get: expected a nil *sql.DB on error, got %v", db)
	}
	if len(cache) != 0 {
		t.Errorf("a failed open must not be cached")
	}
}

func TestCloseDatabase(t *testing.T) {
	resetCache(t)

	other := Target{Server: target.Server, Database: "other"}
	a, _ := Get("key-1", target, Default, openFake)
	b, _ := Get("key-2", target, Default, openFake)
	c, _ := Get("key-3", other, Default, openFake)

	CloseDatabase(target)

	if !isClosed(a) || !isClosed(b) {
		t.Errorf("pools connected to the dropped database were not closed")
	}
	if isClosed(c) {
		t.Errorf("a pool connected to another database was closed")
	}
	if len(cache) != 1 {
		t.Errorf("expected 1 cached pool, got %d", len(cache))
	}
	again, _ := Get("key-1", target, Default, openFake)
	if again == a {
		t.Errorf("expected a new pool after CloseDatabase, got the closed one")
	}
}

func TestConfigApply(t *testing.T) {
	db, _ := openFake()
	defer db.Close() //nolint:errcheck // test cleanup only; the fake driver never errors on Close.

	cfg := Config{
		MaxOpenConns:    7,
		MaxIdleConns:    3,
		ConnMaxLifetime: 42 * time.Minute,
		ConnMaxIdleTime: 5 * time.Minute,
	}
	cfg.apply(db)

	// sql.DBStats only surfaces MaxOpenConnections directly, so that field is
	// value-verified. The other three setters have no public getter.
	if got := db.Stats().MaxOpenConnections; got != cfg.MaxOpenConns {
		t.Errorf("apply: MaxOpenConnections = %d, want %d", got, cfg.MaxOpenConns)
	}
}

func TestWithDefaults(t *testing.T) {
	maxOpen, maxIdle := 0, 7
	cases := map[string]struct {
		reason   string
		maxOpen  *int
		maxIdle  *int
		lifetime *metav1.Duration
		idleTime *metav1.Duration
		want     Config
	}{
		"NoneSet": {
			reason: "Unset settings should keep the defaults.",
			want:   Default,
		},
		"AllSet": {
			reason:   "Set settings should replace the defaults, including an explicit 0.",
			maxOpen:  &maxOpen,
			maxIdle:  &maxIdle,
			lifetime: &metav1.Duration{Duration: 42 * time.Minute},
			idleTime: &metav1.Duration{Duration: 0},
			want:     Config{MaxOpenConns: 0, MaxIdleConns: 7, ConnMaxLifetime: 42 * time.Minute, ConnMaxIdleTime: 0},
		},
		"SomeSet": {
			reason:  "Only the set settings should replace the defaults.",
			maxIdle: &maxIdle,
			want:    Config{MaxOpenConns: Default.MaxOpenConns, MaxIdleConns: 7, ConnMaxLifetime: Default.ConnMaxLifetime, ConnMaxIdleTime: Default.ConnMaxIdleTime},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := WithDefaults(tc.maxOpen, tc.maxIdle, tc.lifetime, tc.idleTime)
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("%s\nWithDefaults(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

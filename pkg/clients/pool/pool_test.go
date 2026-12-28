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
)

type fakeConn struct{}

func (fakeConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("fake") }
func (fakeConn) Close() error                        { return nil }
func (fakeConn) Begin() (driver.Tx, error)           { return nil, errors.New("fake") }

type fakeConnector struct{}

func (fakeConnector) Connect(context.Context) (driver.Conn, error) { return fakeConn{}, nil }
func (fakeConnector) Driver() driver.Driver                        { return nil }

func openFake() (*sql.DB, error) { return sql.OpenDB(fakeConnector{}), nil }

func resetCache(t *testing.T) {
	t.Helper()
	reset := func() {
		mu.Lock()
		defer mu.Unlock()
		for k, e := range cache {
			_ = e.db.Close()
			delete(cache, k)
		}
		now = time.Now
	}
	reset()
	t.Cleanup(reset)
}

func mustGet(t *testing.T, key Key, cfg Config) *sql.DB {
	t.Helper()
	db, err := Get(key, cfg, openFake)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	return db
}

func TestGetSharesPoolPerKey(t *testing.T) {
	resetCache(t)

	base := Key{Driver: "postgres", DSN: "dsn", TLS: "ca-1", IAM: true, Region: "eu-central-1"}
	first := mustGet(t, base, Default)
	if mustGet(t, base, Default) != first {
		t.Error("expected the same pool for the same key")
	}

	for name, key := range map[string]Key{
		"Driver": {Driver: "mysql", DSN: "dsn", TLS: "ca-1", IAM: true, Region: "eu-central-1"},
		"DSN":    {Driver: "postgres", DSN: "other", TLS: "ca-1", IAM: true, Region: "eu-central-1"},
		"TLS":    {Driver: "postgres", DSN: "dsn", TLS: "ca-2", IAM: true, Region: "eu-central-1"},
		"IAM":    {Driver: "postgres", DSN: "dsn", TLS: "ca-1", Region: "eu-central-1"},
		"Region": {Driver: "postgres", DSN: "dsn", TLS: "ca-1", IAM: true, Region: "us-east-1"},
	} {
		if mustGet(t, key, Default) == first {
			t.Errorf("keys that differ in %s must not share a pool", name)
		}
	}
}

func TestGetAppliesChangedConfig(t *testing.T) {
	resetCache(t)

	key := Key{Driver: "mysql", DSN: "dsn"}
	db := mustGet(t, key, Default)
	changed := Default
	changed.MaxOpenConns = 3
	if mustGet(t, key, changed) != db {
		t.Fatal("a changed config must keep the pool")
	}
	if got := db.Stats().MaxOpenConnections; got != 3 {
		t.Errorf("MaxOpenConnections = %d, want 3", got)
	}
}

func TestForDatabaseRetainsNoIdleConnections(t *testing.T) {
	resetCache(t)

	for _, tc := range []struct {
		database string
		wantIdle int
	}{{"postgres", 1}, {"tenant", 0}} {
		db := mustGet(t, Key{DSN: tc.database}, Default.ForDatabase(tc.database, "postgres"))
		if err := db.PingContext(context.Background()); err != nil {
			t.Fatal(err)
		}
		if got := db.Stats().Idle; got != tc.wantIdle {
			t.Errorf("%s: %d idle connections, want %d", tc.database, got, tc.wantIdle)
		}
	}
}

func TestIdleSweepEvictsOnlyStalePools(t *testing.T) {
	resetCache(t)

	clock := time.Unix(0, 0)
	now = func() time.Time { return clock }
	stale, active := Key{DSN: "stale"}, Key{DSN: "active"}
	old := mustGet(t, stale, Default)
	kept := mustGet(t, active, Default)

	for range 3 {
		clock = clock.Add(idleTTL - time.Minute)
		if mustGet(t, active, Default) != kept {
			t.Fatal("a pool in use was evicted")
		}
	}
	if err := old.PingContext(context.Background()); err == nil {
		t.Error("an evicted pool must be closed")
	}
	if mustGet(t, stale, Default) == old {
		t.Error("expected a new pool after eviction")
	}
}

func TestGetDoesNotCacheOpenError(t *testing.T) {
	resetCache(t)

	want := errors.New("boom")
	key := Key{DSN: "dsn"}
	if _, err := Get(key, Default, func() (*sql.DB, error) { return nil, want }); !errors.Is(err, want) {
		t.Errorf("Get: got err %v, want %v", err, want)
	}
	mustGet(t, key, Default)
}

func TestTLSRegisteredClosesPoolsOnChange(t *testing.T) {
	resetCache(t)

	affected, other := Key{DSN: "dsn", TLS: t.Name()}, Key{DSN: "dsn", TLS: "other"}
	TLSRegistered(t.Name(), []byte("ca-1"))
	old, kept := mustGet(t, affected, Default), mustGet(t, other, Default)

	TLSRegistered(t.Name(), []byte("ca-1"))
	if mustGet(t, affected, Default) != old {
		t.Error("an unchanged CA must keep the pool")
	}

	TLSRegistered(t.Name(), []byte("ca-2"))
	if err := old.PingContext(context.Background()); err == nil {
		t.Error("a changed CA must close the pool")
	}
	if mustGet(t, affected, Default) == old {
		t.Error("expected a new pool after the CA changed")
	}
	if mustGet(t, other, Default) != kept {
		t.Error("a changed CA must not affect other pools")
	}
}

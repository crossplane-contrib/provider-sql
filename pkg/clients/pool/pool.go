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

// Package pool provides a process-wide cache of *sql.DB connection pools, so
// that reconciles that connect in the same way share one bounded pool instead
// of opening a fresh connection for every query. See docs/connection-pool.md.
package pool

import (
	"crypto/sha256"
	"database/sql"
	"sync"
	"time"
)

// Config holds the tunable settings applied to a *sql.DB pool. It mirrors the
// database/sql pool knobs. A zero MaxOpenConns means unlimited (the
// database/sql default); a zero duration disables that particular limit.
type Config struct {
	MaxOpenConns    int
	MaxIdleConns    int
	ConnMaxLifetime time.Duration
	ConnMaxIdleTime time.Duration

	// Region is the AWS region that signs IAM tokens. It separates pools rather
	// than tuning them, because no DSN contains it.
	Region string
}

// Default is the pool configuration used when a ProviderConfig does not specify
// one, or for any individual field it leaves unset.
var Default = Config{
	MaxOpenConns:    10,
	MaxIdleConns:    5,
	ConnMaxLifetime: time.Hour,
	ConnMaxIdleTime: 10 * time.Minute,
}

// ForDatabase retains no idle connections to a database other than the default
// one: an idle session makes PostgreSQL and MSSQL refuse DROP DATABASE.
func (c Config) ForDatabase(database, defaultDatabase string) Config {
	if database != defaultDatabase {
		c.MaxIdleConns = 0
	}
	return c
}

func (c Config) apply(db *sql.DB) {
	db.SetMaxOpenConns(c.MaxOpenConns)
	db.SetMaxIdleConns(c.MaxIdleConns)
	db.SetConnMaxLifetime(c.ConnMaxLifetime)
	db.SetConnMaxIdleTime(c.ConnMaxIdleTime)
}

// Key identifies a pool. It must hold every input that changes how a connection
// is opened: a pool in constant use is never evicted.
type Key struct {
	Driver string
	DSN    string
	// TLS is the TLS mode or the name of the registered TLS configuration.
	TLS string
	// IAM is true when a token replaces the password in the DSN.
	IAM    bool
	Region string
}

// idleTTL is how long a pool may go unused before the cache closes and evicts
// it, e.g. after a password rotation changed the DSN.
const idleTTL = 30 * time.Minute

type entry struct {
	db       *sql.DB
	cfg      Config
	lastUsed time.Time
}

var (
	mu    sync.Mutex
	cache = map[Key]*entry{}
	// tlsHashes holds the hash of the material behind each TLS name.
	tlsHashes = map[string][sha256.Size]byte{}
	// now is a package variable so tests can control the clock.
	now = time.Now
)

// Get returns the shared *sql.DB for key, calling open on first use. Callers
// MUST NOT Close it: the cache owns it. A changed cfg is applied to the existing
// pool, so ProviderConfig edits take effect without a restart.
func Get(key Key, cfg Config, open func() (*sql.DB, error)) (*sql.DB, error) {
	mu.Lock()
	defer mu.Unlock()

	sweepLocked()

	e, ok := cache[key]
	if !ok {
		db, err := open()
		if err != nil {
			return nil, err
		}
		e = &entry{db: db}
		cache[key] = e
	}
	if !ok || e.cfg != cfg {
		cfg.apply(e.db)
		e.cfg = cfg
	}
	e.lastUsed = now()
	return e.db, nil
}

// TLSRegistered closes the pools that use the TLS configuration name if its
// material changed, so that no connection trusted by an old CA is reused. Call
// it after each registration with the driver.
func TLSRegistered(name string, material ...[]byte) {
	h := sha256.New()
	for _, m := range material {
		sum := sha256.Sum256(m)
		h.Write(sum[:])
	}
	hash := [sha256.Size]byte(h.Sum(nil))

	mu.Lock()
	defer mu.Unlock()
	if tlsHashes[name] == hash {
		return
	}
	tlsHashes[name] = hash
	for key, e := range cache {
		if key.TLS == name {
			_ = e.db.Close()
			delete(cache, key)
		}
	}
}

// sweepLocked closes and evicts pools that have gone unused for longer than
// idleTTL. Callers must hold mu.
func sweepLocked() {
	t := now()
	for key, e := range cache {
		if t.Sub(e.lastUsed) > idleTTL {
			_ = e.db.Close()
			delete(cache, key)
		}
	}
}

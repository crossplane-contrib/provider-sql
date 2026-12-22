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
// that the many managed-resource reconciles that target the same database
// share a single, bounded pool instead of opening (and immediately closing) a
// fresh connection on every query.
package pool

import (
	"database/sql"
	"fmt"
	"sync"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Config holds the tunable settings applied to a *sql.DB pool. It mirrors the
// database/sql pool knobs. A zero MaxOpenConns means unlimited (the
// database/sql default); a zero duration disables that particular limit.
type Config struct {
	MaxOpenConns    int
	MaxIdleConns    int
	ConnMaxLifetime time.Duration
	ConnMaxIdleTime time.Duration
	// MaxOpenConnsPerServer limits the open connections to a server across all
	// pools. Zero means unlimited. It takes effect in LimitConnector.
	MaxOpenConnsPerServer int
}

// Default is the pool configuration used when a ProviderConfig does not specify
// one, or for any individual field it leaves unset.
var Default = Config{
	MaxOpenConns:    10,
	MaxIdleConns:    2,
	ConnMaxLifetime: time.Hour,
	ConnMaxIdleTime: time.Minute,
}

// WithDefaults returns Default with each setting that is given replaced. It
// converts the connectionPool settings of a ProviderConfig.
func WithDefaults(maxOpen, maxIdle *int, lifetime, idleTime *metav1.Duration) Config {
	c := Default
	if maxOpen != nil {
		c.MaxOpenConns = *maxOpen
	}
	if maxIdle != nil {
		c.MaxIdleConns = *maxIdle
	}
	if lifetime != nil {
		c.ConnMaxLifetime = lifetime.Duration
	}
	if idleTime != nil {
		c.ConnMaxIdleTime = idleTime.Duration
	}
	return c
}

func (c Config) apply(db *sql.DB) {
	db.SetMaxOpenConns(c.MaxOpenConns)
	db.SetMaxIdleConns(c.MaxIdleConns)
	db.SetConnMaxLifetime(c.ConnMaxLifetime)
	db.SetConnMaxIdleTime(c.ConnMaxIdleTime)
}

// Options select and tune the shared pool a client uses.
type Options struct {
	Config Config
	// Identity is part of the pool key. It names whatever shapes new
	// connections that the DSN does not show, such as the region that AWS IAM
	// authentication tokens are signed for.
	Identity string
}

// Target names the database server and the database a pool connects to.
type Target struct {
	// Server identifies the server, such as the driver name and host:port.
	Server string
	// Database is the database the pool's connections are opened in. Empty
	// means the server's default.
	Database string
}

// idleTTL is how long a pool may go unused before the cache closes and evicts
// it. This bounds the number of *sql.DB objects (and their cleaner goroutines)
// retained after the key they served stops being used, e.g. after a password
// rotation changes the DSN. It is deliberately larger than the default
// ConnMaxIdleTime so that idle connections are reaped before the pool itself
// is closed.
const idleTTL = 30 * time.Minute

type entry struct {
	db       *sql.DB
	target   Target
	maxIdle  int
	lastUsed time.Time
}

var (
	mu    sync.Mutex
	cache = map[string]*entry{}
	// now is a package variable so tests can control the clock.
	now = time.Now
)

// Get returns the shared *sql.DB for key, opening it with open and applying
// cfg on first use. Callers MUST NOT Close the returned pool: it is shared
// across reconciles and owned by the cache.
//
// key must identify everything that determines how open connects, such as the
// driver, the DSN and the credentials source. cfg is part of the key too, so
// ProviderConfigs with different pool settings get separate pools.
func Get(key string, target Target, cfg Config, open func() (*sql.DB, error)) (*sql.DB, error) {
	key = fmt.Sprintf("%s\x00%+v", key, cfg)

	mu.Lock()
	stale := sweepLocked()
	defer closeAll(stale)
	defer mu.Unlock()

	if e, ok := cache[key]; ok {
		e.lastUsed = now()
		return e.db, nil
	}

	db, err := open()
	if err != nil {
		return nil, err
	}
	cfg.apply(db)
	cache[key] = &entry{db: db, target: target, maxIdle: cfg.MaxIdleConns, lastUsed: now()}
	return db, nil
}

// CloseDatabase closes and evicts every pool connected to the given database.
// Call it before dropping a database: PostgreSQL and SQL Server refuse to drop
// a database while connections to it are open, including idle pooled ones.
func CloseDatabase(target Target) {
	mu.Lock()
	var pools []*sql.DB
	for key, e := range cache {
		if e.target == target {
			pools = append(pools, e.db)
			delete(cache, key)
		}
	}
	mu.Unlock()
	closeAll(pools)
}

// sweepLocked evicts pools that have gone unused for longer than idleTTL and
// returns them, so they can be closed without holding mu. Callers must hold
// mu.
func sweepLocked() []*sql.DB {
	var stale []*sql.DB
	t := now()
	for key, e := range cache {
		if t.Sub(e.lastUsed) > idleTTL {
			stale = append(stale, e.db)
			delete(cache, key)
		}
	}
	return stale
}

func closeAll(pools []*sql.DB) {
	for _, db := range pools {
		_ = db.Close()
	}
}

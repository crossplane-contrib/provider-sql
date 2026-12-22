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
	"crypto/tls"
	"sync"

	driverMySQL "github.com/go-sql-driver/mysql"

	"github.com/crossplane-contrib/provider-sql/pkg/clients/xsql"
)

// tlsFingerprints maps the name of each TLS configuration registered with
// RegisterTLSConfig to the fingerprint of the certificate data it was built
// from.
var tlsFingerprints sync.Map

// RegisterTLSConfig registers cfg with the MySQL driver under name, for use
// with tls=<name>. material is the data cfg was built from, such as the CA
// and client certificates. Clients that select the configuration use a
// separate connection pool for each version of material, so that replaced
// certificates take effect on their next query. The driver resolves a TLS
// configuration when a pool is opened, so a pool cannot pick up a new one.
func RegisterTLSConfig(name string, cfg *tls.Config, material ...[]byte) error {
	if err := driverMySQL.RegisterTLSConfig(name, cfg); err != nil {
		return err
	}
	tlsFingerprints.Store(name, xsql.Fingerprint(material...))
	return nil
}

// tlsFingerprint returns the fingerprint of the TLS configuration registered
// with RegisterTLSConfig under name, or "" if there is none.
func tlsFingerprint(name string) string {
	fp, _ := tlsFingerprints.Load(name)
	s, _ := fp.(string)
	return s
}

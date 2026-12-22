/*
Copyright 2020 The Crossplane Authors.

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

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"

	"github.com/crossplane-contrib/provider-sql/pkg/clients/pool"
)

// A ProviderConfigSpec defines the desired state of a ProviderConfig.
// +kubebuilder:validation:XValidation:rule="!has(self.tlsConfig) || (has(self.sslMode) && self.sslMode in ['verify-ca', 'verify-full'])",message="tlsConfig requires sslMode verify-ca or verify-full"
type ProviderConfigSpec struct {
	// Credentials required to authenticate to this provider.
	Credentials ProviderCredentials `json:"credentials"`
	// Defines the database name used to set up a connection to the provided
	// PostgreSQL instance. Same as PGDATABASE environment variable.
	// +kubebuilder:default="postgres"
	DefaultDatabase string `json:"defaultDatabase,omitempty"`
	// Defines the SSL mode used to set up a connection to the provided
	// PostgreSQL instance
	// +kubebuilder:validation:Enum=disable;require;verify-ca;verify-full
	// +kubebuilder:default=verify-full
	// +kubebuilder:validation:Optional
	SSLMode *string `json:"sslMode,omitempty"`

	// TLSConfig selects the CA bundle used to verify the PostgreSQL server.
	// When set, sslMode must be verify-ca or verify-full.
	// +optional
	TLSConfig *TLSConfig `json:"tlsConfig,omitempty"`

	// ConnectionPool tunes the connection pools used for connections
	// established with this ProviderConfig.
	// +optional
	ConnectionPool *ConnectionPool `json:"connectionPool,omitempty"`
}

// ConnectionPool tunes the connection pools the provider keeps for connections
// established with this configuration. Managed resources that connect to the
// same database with the same settings share a pool, and these limits apply
// to each pool.
type ConnectionPool struct {
	// MaxOpenConnectionsPerDatabase is the maximum number of open connections
	// to each database. 0 means unlimited. Defaults to 10.
	// +optional
	// +kubebuilder:validation:Minimum=0
	MaxOpenConnectionsPerDatabase *int `json:"maxOpenConnectionsPerDatabase,omitempty"`

	// MaxIdleConnectionsPerDatabase is the maximum number of idle connections
	// retained for each database. Defaults to 2.
	// +optional
	// +kubebuilder:validation:Minimum=0
	MaxIdleConnectionsPerDatabase *int `json:"maxIdleConnectionsPerDatabase,omitempty"`

	// MaxOpenConnectionsPerServer is the maximum number of connections the
	// provider may have open to the server, idle ones included, before it opens
	// another for this configuration. It counts connections to all databases,
	// from every ProviderConfig with the same endpoint and port. 0 means
	// unlimited. Defaults to 0.
	// +optional
	// +kubebuilder:validation:Minimum=0
	MaxOpenConnectionsPerServer *int `json:"maxOpenConnectionsPerServer,omitempty"`

	// MaxConnLifetime is the maximum amount of time a connection may be
	// reused, as a Go duration string (e.g. "1h", "30m"). Defaults to 1h.
	// +optional
	MaxConnLifetime *metav1.Duration `json:"maxConnLifetime,omitempty"`

	// MaxConnIdleTime is the maximum amount of time a connection may remain
	// idle before being closed, as a Go duration string (e.g. "10m").
	// Defaults to 1m.
	// +optional
	MaxConnIdleTime *metav1.Duration `json:"maxConnIdleTime,omitempty"`
}

// ToPoolConfig converts the API ConnectionPool to a pool.Config, applying
// defaults for any unset field and for a nil receiver.
func (p *ConnectionPool) ToPoolConfig() pool.Config {
	if p == nil {
		return pool.Default
	}
	c := pool.WithDefaults(p.MaxOpenConnectionsPerDatabase, p.MaxIdleConnectionsPerDatabase, p.MaxConnLifetime, p.MaxConnIdleTime)
	if p.MaxOpenConnectionsPerServer != nil {
		c.MaxOpenConnsPerServer = *p.MaxOpenConnectionsPerServer
	}
	return c
}

// TLSConfig selects the CA bundle for PostgreSQL server verification.
type TLSConfig struct {
	// CACert contains the PEM-encoded certificates trusted for this connection.
	CACert TLSSecret `json:"caCert"`
}

// TLSSecret selects a Secret key containing a PEM certificate bundle.
type TLSSecret struct {
	// SecretRef selects the CA bundle. The Secret must be in the ProviderConfig namespace.
	SecretRef xpv2.LocalSecretKeySelector `json:"secretRef"`
}

type PostgreSQLConnectionSource string

const (
	// CredentialsSourcePostgreSQLConnectionSecret indicates that a provider
	// should acquire credentials from a connection secret written by a managed
	// resource that represents a PostgreSQL server.
	CredentialsSourcePostgreSQLConnectionSecret PostgreSQLConnectionSource = "PostgreSQLConnectionSecret"

	// CredentialsSourceAWSIAMAuth indicates that the provider should
	// authenticate to an AWS RDS/Aurora instance using an IAM authentication
	// token generated at connection time, instead of a static password.
	CredentialsSourceAWSIAMAuth PostgreSQLConnectionSource = "AWSIAMAuth"
)

// ProviderCredentials required to authenticate.
type ProviderCredentials struct {
	// Source of the provider credentials.
	// +kubebuilder:validation:Enum=PostgreSQLConnectionSecret;AWSIAMAuth
	Source PostgreSQLConnectionSource `json:"source"`

	// A CredentialsSecretRef is a reference to a PostgreSQL connection secret
	// that contains the credentials that must be used to connect to the
	// provider. +optional
	ConnectionSecretRef xpv2.LocalSecretReference `json:"connectionSecretRef,omitempty"`

	// SecretKeyMapping allows overriding the default secret key names used
	// to read credentials from the connection secret. When not specified,
	// standard Crossplane keys are used: "endpoint", "port", "username", "password".
	// +optional
	SecretKeyMapping *SecretKeyMapping `json:"secretKeyMapping,omitempty"`

	// Region is the AWS region used to generate the IAM authentication token
	// when source is AWSIAMAuth. When unset it falls back to a "region" key in
	// the connection secret, then to the controller's AWS environment.
	// +optional
	Region *string `json:"region,omitempty"`
}

// SecretKeyMapping allows overriding the default secret key names used to
// read credentials from the connection secret.
type SecretKeyMapping struct {
	// Endpoint overrides the key used to read the host/endpoint. Default: "endpoint".
	// +optional
	Endpoint string `json:"endpoint,omitempty"`
	// Port overrides the key used to read the port. Default: "port".
	// +optional
	Port string `json:"port,omitempty"`
	// Username overrides the key used to read the username. Default: "username".
	// +optional
	Username string `json:"username,omitempty"`
	// Password overrides the key used to read the password. Default: "password".
	// +optional
	Password string `json:"password,omitempty"`
}

// ToMap converts the mapping to a map[string]string suitable for
// xsql.RemapCredentialKeys. Returns nil when the receiver is nil.
func (m *SecretKeyMapping) ToMap() map[string]string {
	if m == nil {
		return nil
	}
	mapping := make(map[string]string, 4)
	if m.Endpoint != "" {
		mapping["endpoint"] = m.Endpoint
	}
	if m.Port != "" {
		mapping["port"] = m.Port
	}
	if m.Username != "" {
		mapping["username"] = m.Username
	}
	if m.Password != "" {
		mapping["password"] = m.Password
	}
	return mapping
}

// A ProviderConfigStatus reflects the observed state of a ProviderConfig.
type ProviderConfigStatus struct {
	xpv2.ProviderConfigStatus `json:",inline"`
}

// +kubebuilder:object:root=true

// A ProviderConfig configures a Template provider.
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="AGE",type="date",JSONPath=".metadata.creationTimestamp"
// +kubebuilder:printcolumn:name="SECRET-NAME",type="string",JSONPath=".spec.credentials.connectionSecretRef.name",priority=1
// +kubebuilder:resource:scope=Namespaced,categories={crossplane,provider,sql}
type ProviderConfig struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ProviderConfigSpec   `json:"spec"`
	Status ProviderConfigStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// ProviderConfigList contains a list of ProviderConfig.
type ProviderConfigList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ProviderConfig `json:"items"`
}

// +kubebuilder:object:root=true

// A ProviderConfigUsage indicates that a resource is using a ProviderConfig.
// +kubebuilder:printcolumn:name="AGE",type="date",JSONPath=".metadata.creationTimestamp"
// +kubebuilder:printcolumn:name="CONFIG-NAME",type="string",JSONPath=".providerConfigRef.name"
// +kubebuilder:printcolumn:name="RESOURCE-KIND",type="string",JSONPath=".resourceRef.kind"
// +kubebuilder:printcolumn:name="RESOURCE-NAME",type="string",JSONPath=".resourceRef.name"
// +kubebuilder:resource:scope=Namespaced,categories={crossplane,provider,sql}
type ProviderConfigUsage struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	xpv2.TypedProviderConfigUsage `json:",inline"`
}

// +kubebuilder:object:root=true

// ProviderConfigUsageList contains a list of ProviderConfigUsage
type ProviderConfigUsageList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ProviderConfigUsage `json:"items"`
}

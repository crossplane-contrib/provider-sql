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
type ProviderConfigSpec struct {
	// Credentials required to authenticate to this provider.
	Credentials ProviderCredentials `json:"credentials"`
	// tls=true enables TLS / SSL encrypted connection to the server.
	// Use skip-verify if you want to use a self-signed or invalid certificate (server side)
	// or use preferred to use TLS only when advertised by the server. This is similar
	// to skip-verify, but additionally allows a fallback to a connection which is
	// not encrypted. Neither skip-verify nor preferred add any reliable security.
	// Alternatively, set tls=custom and provide a custom TLS configuration via the tlsConfig field.
	// +kubebuilder:validation:Enum="true";skip-verify;preferred;custom
	// +optional
	TLS *string `json:"tls"`

	// Optional TLS configuration for sql driver. Setting this field also requires the tls field to be set to custom.
	// +optional
	TLSConfig *TLSConfig `json:"tlsConfig"`

	// ConnectionPool tunes the shared database connection pool used for
	// connections established with this ProviderConfig.
	// +optional
	ConnectionPool *ConnectionPool `json:"connectionPool,omitempty"`
}

// ConnectionPool configures the shared database connection pool the provider
// uses for connections established with this ProviderConfig. Managed resources
// that target the same database server share a single pool, so these limits
// bound the connections the provider holds against that server.
type ConnectionPool struct {
	// MaxOpenConnections is the maximum number of open connections to the
	// database. 0 means unlimited. Defaults to 10.
	// +optional
	// +kubebuilder:validation:Minimum=0
	MaxOpenConnections *int `json:"maxOpenConnections,omitempty"`

	// MaxIdleConnections is the maximum number of idle connections retained in
	// the pool. Defaults to 5.
	// +optional
	// +kubebuilder:validation:Minimum=0
	MaxIdleConnections *int `json:"maxIdleConnections,omitempty"`

	// MaxConnLifetime is the maximum amount of time a connection may be reused,
	// as a Go duration string (e.g. "1h", "30m"). Defaults to 1h.
	// +optional
	MaxConnLifetime *metav1.Duration `json:"maxConnLifetime,omitempty"`

	// MaxConnIdleTime is the maximum amount of time a connection may remain
	// idle before being closed, as a Go duration string (e.g. "10m").
	// Defaults to 10m.
	// +optional
	MaxConnIdleTime *metav1.Duration `json:"maxConnIdleTime,omitempty"`
}

// ToPoolConfig converts the API ConnectionPool to a pool.Config, applying
// defaults for any unset field and for a nil receiver.
func (p *ConnectionPool) ToPoolConfig() pool.Config {
	c := pool.Default
	if p == nil {
		return c
	}
	if p.MaxOpenConnections != nil {
		c.MaxOpenConns = *p.MaxOpenConnections
	}
	if p.MaxIdleConnections != nil {
		c.MaxIdleConns = *p.MaxIdleConnections
	}
	if p.MaxConnLifetime != nil {
		c.ConnMaxLifetime = p.MaxConnLifetime.Duration
	}
	if p.MaxConnIdleTime != nil {
		c.ConnMaxIdleTime = p.MaxConnIdleTime.Duration
	}
	return c
}

// TLSConfig defines the TLS configuration for the provider when tls=custom.
// CACert verifies the server. ClientCert and ClientKey are optional and must
// be supplied together when the server requires mutual TLS.
type TLSConfig struct {
	CACert             TLSSecret `json:"caCert,omitempty"`
	ClientCert         TLSSecret `json:"clientCert,omitempty"`
	ClientKey          TLSSecret `json:"clientKey,omitempty"`
	InsecureSkipVerify bool      `json:"insecureSkipVerify,omitempty"`
}

// TLSSecret defines a reference to a K8s secret and its specific internal key that contains the TLS cert/keys in PEM format.
type TLSSecret struct {
	SecretRef xpv2.SecretKeySelector `json:"secretRef,omitempty"`
}

type MySQLConnectionSecretSource string

const (
	// CredentialsSourceMySQLConnectionSecret indicates that a provider
	// should acquire credentials from a connection secret written by a managed
	// resource that represents a MySQL server.
	CredentialsSourceMySQLConnectionSecret MySQLConnectionSecretSource = "MySQLConnectionSecret"

	// CredentialsSourceAWSIAMAuth indicates that the provider should
	// authenticate to an AWS RDS/Aurora instance using an IAM authentication
	// token generated at connection time, instead of a static password.
	CredentialsSourceAWSIAMAuth MySQLConnectionSecretSource = "AWSIAMAuth"
)

// ProviderCredentials required to authenticate.
type ProviderCredentials struct {
	// Source of the provider credentials.
	// +kubebuilder:validation:Enum=MySQLConnectionSecret;AWSIAMAuth
	Source MySQLConnectionSecretSource `json:"source"`

	// A CredentialsSecretRef is a reference to a MySQL connection secret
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

// A ProviderConfigList contains a list of ProviderConfig.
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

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
)

// A RoleSpec defines the desired state of a Role.
type RoleSpec struct {
	xpv2.ManagedResourceSpec `json:",inline"`
	ForProvider              RoleParameters `json:"forProvider"`
}

// A RoleStatus represents the observed state of a Role.
type RoleStatus struct {
	xpv2.ManagedResourceStatus `json:",inline"`
	AtProvider                 RoleObservation `json:"atProvider,omitempty"`
}

// RolePrivilege is the PostgreSQL identifier to add or remove a permission
// on a role.
// See https://www.postgresql.org/docs/current/sql-createrole.html for available privileges.
type RolePrivilege struct {
	// SuperUser grants SUPERUSER privilege when true.
	// +optional
	SuperUser *bool `json:"superUser,omitempty"`

	// CreateDb grants CREATEDB when true, allowing the role to create databases.
	// +optional
	CreateDb *bool `json:"createDb,omitempty"`

	// CreateRole grants CREATEROLE when true, allowing this role to create other roles.
	// +optional
	CreateRole *bool `json:"createRole,omitempty"`

	// Login grants LOGIN when true, allowing the role to login to the server.
	// +optional
	Login *bool `json:"login,omitempty"`

	// Inherit grants INHERIT when true, allowing the role to inherit permissions
	// from other roles it is a member of.
	// +optional
	Inherit *bool `json:"inherit,omitempty"`

	// Replication grants REPLICATION when true, allowing the role to connect in replication mode.
	// +optional
	Replication *bool `json:"replication,omitempty"`

	// BypassRls grants BYPASSRLS when true, allowing the role to bypass row-level security policies.
	// +optional
	BypassRls *bool `json:"bypassRls,omitempty"`
}

// RoleParameters define the desired state of a PostgreSQL role instance.
// +kubebuilder:validation:XValidation:rule="!(has(self.azureEntra) && (has(self.passwordSecretRef) || has(self.passwordRotationTrigger)))",message="Azure Entra roles cannot specify passwordSecretRef or passwordRotationTrigger"
// +kubebuilder:validation:XValidation:rule="has(self.azureEntra) == has(oldSelf.azureEntra)",message="Azure Entra authentication mode is immutable"
type RoleParameters struct {
	// ConnectionLimit to be applied to the role.
	// +kubebuilder:validation:Min=-1
	// +optional
	ConnectionLimit *int32 `json:"connectionLimit,omitempty"`

	// Privileges to be granted.
	// +optional
	Privileges RolePrivilege `json:"privileges,omitempty"`

	// PasswordSecretRef references the secret key holding the password for this
	// role. The provider applies that value and re-applies it whenever the
	// secret changes. If omitted, the provider auto-generates a password on
	// create, writes it to the connection secret, and can rotate it on demand
	// via passwordRotationTrigger.
	//
	// See https://github.com/crossplane-contrib/provider-sql/blob/master/docs/postgresql-role-passwords.md
	// +optional
	PasswordSecretRef *xpv2.LocalSecretKeySelector `json:"passwordSecretRef,omitempty"`

	// ConfigurationParameters to be applied to the role. If specified, any other configuration parameters set on the
	// role in the database will be reset.
	//
	// See https://www.postgresql.org/docs/current/runtime-config-client.html for some available configuration parameters.
	// +optional
	ConfigurationParameters *[]RoleConfigurationParameter `json:"configurationParameters,omitempty"`

	// PasswordRotationTrigger forces rotation of the auto-generated password.
	// Set it to a timestamp later than status.atProvider.lastPasswordChange:
	// once that time has passed, the next reconcile generates a new password,
	// applies it in the database, and writes it to the connection secret. A
	// timestamp in the future schedules the rotation; it happens on the first
	// reconcile after that time, so up to one poll interval late. Each trigger
	// value rotates once; move it to a newer time to rotate again. Has no
	// effect when passwordSecretRef is set, and no effect until
	// lastPasswordChange is set, which the provider does not do on create.
	//
	// See https://github.com/crossplane-contrib/provider-sql/blob/master/docs/postgresql-role-passwords.md
	// +optional
	PasswordRotationTrigger *metav1.Time `json:"passwordRotationTrigger,omitempty"`

	// AzureEntra creates an Azure Database for PostgreSQL role mapped to a
	// specific Microsoft Entra object by using pgaadauth_create_principal_with_oid.
	// +optional
	AzureEntra *AzureEntraPrincipal `json:"azureEntra,omitempty"`
}

// AzureEntraPrincipal identifies the Microsoft Entra object represented by an
// Azure Database for PostgreSQL role.
// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="Azure Entra principal mapping is immutable"
type AzureEntraPrincipal struct {
	// ObjectID is the object ID of the Entra user, group, service principal, or
	// managed identity. For an application, use the enterprise application's
	// service-principal object ID, not the application/client ID.
	// +kubebuilder:validation:Pattern=`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`
	ObjectID string `json:"objectId"`

	// PrincipalType identifies the Entra object type. Managed identities and
	// applications are ServicePrincipal.
	// +kubebuilder:validation:Enum=User;ServicePrincipal;Group
	PrincipalType AzureEntraPrincipalType `json:"principalType"`
}

// AzureEntraPrincipalType identifies an external PostgreSQL principal.
type AzureEntraPrincipalType string

const (
	AzureEntraPrincipalTypeUser             AzureEntraPrincipalType = "User"
	AzureEntraPrincipalTypeServicePrincipal AzureEntraPrincipalType = "ServicePrincipal"
	AzureEntraPrincipalTypeGroup            AzureEntraPrincipalType = "Group"
)

// RoleConfigurationParameter is a role configuration parameter.
type RoleConfigurationParameter struct {
	Name  string `json:"name,omitempty"`
	Value string `json:"value,omitempty"`
}

// A RoleObservation represents the observed state of a PostgreSQL role.
type RoleObservation struct {
	// PrivilegesAsClauses represents the applied privileges state, taking into account
	// any defaults applied by Postgres, and expressed as a list of ROLE PRIVILEGE clauses.
	PrivilegesAsClauses []string `json:"privilegesAsClauses,omitempty"`
	// ConfigurationParameters represents the applied configuration parameters for the PostgreSQL role.
	ConfigurationParameters *[]RoleConfigurationParameter `json:"configurationParameters,omitempty"`
	// LastPasswordChange records when the provider last set the role's password.
	LastPasswordChange *metav1.Time `json:"lastPasswordChange,omitempty"`
}

// +kubebuilder:object:root=true

// A Role represents the declarative state of a PostgreSQL role.
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="READY",type="string",JSONPath=".status.conditions[?(@.type=='Ready')].status"
// +kubebuilder:printcolumn:name="SYNCED",type="string",JSONPath=".status.conditions[?(@.type=='Synced')].status"
// +kubebuilder:printcolumn:name="CONN LIMIT",type="integer",JSONPath=".spec.forProvider.connectionLimit"
// +kubebuilder:printcolumn:name="PRIVILEGES",type="string",JSONPath=".status.atProvider.privilegesAsClauses"
// +kubebuilder:resource:scope=Namespaced,categories={crossplane,managed,sql}
type Role struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   RoleSpec   `json:"spec"`
	Status RoleStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// RoleList contains a list of Role
type RoleList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Role `json:"items"`
}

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

// ExtensionParameters are the configurable fields of a Extension.
type ExtensionParameters struct {
	// Extension name to be installed.
	Extension string `json:"extension"`

	// Version of the extension to be installed.
	// +immutable
	// +optional
	Version *string `json:"version,omitempty"`

	// Schema for extension install.
	// +optional
	Schema *string `json:"schema,omitempty"`

	// Database for extension install.
	// +optional
	// +crossplane:generate:reference:type=Database
	Database *string `json:"database,omitempty"`

	// DatabaseRef references the database object this extension is for.
	// +immutable
	// +optional
	DatabaseRef *xpv2.NamespacedReference `json:"databaseRef,omitempty"`

	// DatabaseSelector selects a reference to a Database this extension is for.
	// +immutable
	// +optional
	DatabaseSelector *xpv2.NamespacedSelector `json:"databaseSelector,omitempty"`
}

// ExtensionSpec defines the desired state of an Extension.
type ExtensionSpec struct {
	xpv2.ManagedResourceSpec `json:",inline"`
	ForProvider              ExtensionParameters `json:"forProvider"`
}

// ExtensionObservation are the observed fields of an Extension.
type ExtensionObservation struct {
	// InstalledVersion is the version installed in the database
	// (pg_extension.extversion).
	// +optional
	InstalledVersion string `json:"installedVersion,omitempty"`

	// DefaultVersion is the version the engine installs by default
	// (pg_available_extensions.default_version). An update is
	// available when it differs from InstalledVersion.
	// +optional
	DefaultVersion string `json:"defaultVersion,omitempty"`
}

// A ExtensionStatus represents the observed state of a Extension.
type ExtensionStatus struct {
	xpv2.ManagedResourceStatus `json:",inline"`
	AtProvider                 ExtensionObservation `json:"atProvider,omitempty"`
}

// +kubebuilder:object:root=true

// An Extension represents the declarative state of a PostgreSQL Extension.
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="READY",type="string",JSONPath=".status.conditions[?(@.type=='Ready')].status"
// +kubebuilder:printcolumn:name="SYNCED",type="string",JSONPath=".status.conditions[?(@.type=='Synced')].status"
// +kubebuilder:printcolumn:name="DATABASE",type="string",JSONPath=".spec.forProvider.database"
// +kubebuilder:printcolumn:name="EXTENSION",type="string",JSONPath=".spec.forProvider.extension"
// +kubebuilder:printcolumn:name="VERSION",type="string",JSONPath=".spec.forProvider.version"
// +kubebuilder:printcolumn:name="INSTALLED",type="string",JSONPath=".status.atProvider.installedVersion"
// +kubebuilder:printcolumn:name="DEFAULT",type="string",JSONPath=".status.atProvider.defaultVersion"
// +kubebuilder:printcolumn:name="AGE",type="date",JSONPath=".metadata.creationTimestamp"
// +kubebuilder:resource:scope=Namespaced,categories={crossplane,managed,sql}
type Extension struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ExtensionSpec   `json:"spec"`
	Status ExtensionStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// ExtensionList contains a list of Extension
type ExtensionList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Extension `json:"items"`
}

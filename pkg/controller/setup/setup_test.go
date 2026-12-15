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

package setup

import (
	"net/http"
	"testing"

	xpcontroller "github.com/crossplane/crossplane-runtime/v2/pkg/controller"
	"github.com/crossplane/crossplane-runtime/v2/pkg/logging"
	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/managed"
	"github.com/crossplane/crossplane-runtime/v2/pkg/statemetrics"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/crossplane-contrib/provider-sql/apis/namespaced/postgresql/v1alpha1"
)

// undiscovered simulates discovery lag to verify setup needs no REST mapping.
type undiscovered struct{ meta.RESTMapper }

func (undiscovered) RESTMapping(gk schema.GroupKind, v ...string) (*meta.RESTMapping, error) {
	return nil, &meta.NoKindMatchError{GroupKind: gk, SearchedVersions: v}
}

func TestSetupUndiscovered(t *testing.T) {
	s := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := v1alpha1.SchemeBuilder.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	mgr, err := ctrl.NewManager(&rest.Config{Host: "http://127.0.0.1:1"}, ctrl.Options{
		Scheme:  s,
		Metrics: metricsserver.Options{BindAddress: "0"},
		MapperProvider: func(*rest.Config, *http.Client) (meta.RESTMapper, error) {
			return undiscovered{}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	o := xpcontroller.DefaultOptions()
	o.Logger = logging.NewNopLogger()
	o.MetricOptions = &xpcontroller.MetricOptions{MRStateMetrics: statemetrics.NewMRStateMetrics()}
	err = Setup(mgr, o, ControllerConfig{
		GVK:       v1alpha1.RoleGroupVersionKind,
		Resource:  &v1alpha1.Role{},
		List:      &v1alpha1.RoleList{},
		Connector: managed.WithTypedExternalConnector[*v1alpha1.Role](nil),
		SecretRef: func(client.Object) (types.NamespacedName, bool) { return types.NamespacedName{}, false },
	})
	if err != nil {
		t.Errorf("Setup before discovery serves the kind: %v", err)
	}
}

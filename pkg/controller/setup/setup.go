/*
Copyright 2025 The Crossplane Authors.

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
	"fmt"
	"time"

	xpcontroller "github.com/crossplane/crossplane-runtime/v2/pkg/controller"
	"github.com/crossplane/crossplane-runtime/v2/pkg/event"
	"github.com/crossplane/crossplane-runtime/v2/pkg/feature"
	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/managed"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	"github.com/crossplane/crossplane-runtime/v2/pkg/statemetrics"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/util/workqueue"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/crossplane-contrib/provider-sql/pkg/controller/secretwatch"
)

// ControllerConfig holds the resource-specific parameters needed to set up a managed resource controller.
type ControllerConfig struct {
	GVK       schema.GroupVersionKind
	Resource  client.Object
	List      resource.ManagedList
	Connector managed.ReconcilerOption
	ExtraOpts []managed.ReconcilerOption

	// SecretRef, when set, requeues resources whose passwordSecretRef Secret changes.
	SecretRef secretwatch.SecretRefFn
}

// SetupGated registers setupFn to run once the CRDs for gvks are available (safe start).
// The gate runs setupFn in its own goroutine, so errors can only be logged.
// They go to o.Logger because the controller-runtime logger is discarded unless --debug is set.
func SetupGated(mgr ctrl.Manager, o xpcontroller.Options,
	setupFn func(ctrl.Manager, xpcontroller.Options) error, gvks ...schema.GroupVersionKind) error {
	o.Gate.Register(func() {
		if err := setupFn(mgr, o); err != nil {
			o.Logger.Info("unable to setup reconciler", "gvks", fmt.Sprint(gvks), "error", err)
		}
	}, gvks...)
	return nil
}

// Setup creates the managed resource controller for cfg and adds it to mgr.
func Setup(mgr ctrl.Manager, o xpcontroller.Options, cfg ControllerConfig) error {
	name := managed.ControllerName(cfg.GVK.GroupKind().String())

	opts := []managed.ReconcilerOption{
		cfg.Connector,
		managed.WithLogger(o.Logger.WithValues("controller", name)),
		managed.WithPollInterval(o.PollInterval),
		managed.WithRecorder(event.NewAPIRecorder(mgr.GetEventRecorderFor(name))),
	}
	opts = append(opts, cfg.ExtraOpts...)
	if o.Features.Enabled(feature.EnableBetaManagementPolicies) {
		opts = append(opts, managed.WithManagementPolicies())
	}

	r := managed.NewReconciler(mgr, resource.ManagedKind(cfg.GVK), opts...)

	if err := mgr.Add(statemetrics.NewMRStateRecorder(
		mgr.GetClient(), o.Logger, o.MetricOptions.MRStateMetrics,
		cfg.List, o.MetricOptions.PollStateMetricInterval,
	)); err != nil {
		return fmt.Errorf("cannot setup %s controller: %w", cfg.GVK.Kind, err)
	}

	co := o.ForControllerRuntime()
	// Each retry of a failing MR can be a failed DB login. The crossplane-runtime default retries every 60s,
	// so 200 MRs with a bad password make 200 login attempts a minute; a 5m cap brings that down to 40 (see #529).
	// The tradeoff is that an MR can take up to 5m to retry after its cause is fixed.
	co.RateLimiter = workqueue.NewTypedItemExponentialFailureRateLimiter[reconcile.Request](time.Second, 5*time.Minute)
	b := ctrl.NewControllerManagedBy(mgr).
		Named(name).
		For(cfg.Resource).
		WithOptions(co)
	if cfg.SecretRef != nil {
		// Registered in the gate callback since the CRD may only appear after start;
		// client-go indexes the items an informer already holds when an indexer is added late.
		h, err := secretwatch.PasswordSecretRef(mgr, o.Logger, cfg.Resource, cfg.List, cfg.SecretRef)
		if err != nil {
			return fmt.Errorf("cannot setup %s controller: %w", cfg.GVK.Kind, err)
		}
		// Metadata only: the handler needs just the Secret key, and with --enable-secret-cache=false
		// no full Secret informer is started, so Secret data never lands in memory.
		b = b.WatchesMetadata(&corev1.Secret{}, h)
	}
	// When the global bucket is empty, the wrapper returns RequeueAfter,
	// and controller-runtime then Forgets the item, so a failing MR's backoff resets to 1s.
	// A dozen MRs with bad credentials keep the bucket empty and retry several times a second.
	// Here each retry is a failed DB login, which can trip lockout policies (see #510).
	if err := b.Complete(r); err != nil {
		return fmt.Errorf("cannot setup %s controller: %w", cfg.GVK.Kind, err)
	}
	return nil
}

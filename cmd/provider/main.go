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

package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "github.com/go-sql-driver/mysql"
	_ "github.com/lib/pq"
	_ "github.com/microsoft/go-mssqldb"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/alecthomas/kingpin/v2"
	"github.com/go-logr/logr"
	authv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/metrics"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	xpcontroller "github.com/crossplane/crossplane-runtime/v2/pkg/controller"
	"github.com/crossplane/crossplane-runtime/v2/pkg/feature"
	"github.com/crossplane/crossplane-runtime/v2/pkg/gate"
	"github.com/crossplane/crossplane-runtime/v2/pkg/logging"
	"github.com/crossplane/crossplane-runtime/v2/pkg/ratelimiter"
	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/customresourcesgate"
	"github.com/crossplane/crossplane-runtime/v2/pkg/statemetrics"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/crossplane-contrib/provider-sql/apis"
	"github.com/crossplane-contrib/provider-sql/pkg/controller"
)

func main() {
	var (
		app                      = kingpin.New(filepath.Base(os.Args[0]), "SQL support for Crossplane.").DefaultEnvars()
		debug                    = app.Flag("debug", "Run with debug logging.").Short('d').Bool()
		pollInterval             = app.Flag("poll", "Poll interval controls how often an individual resource should be checked for drift.").Default("10m").Duration()
		syncPeriod               = app.Flag("sync", "How often all resources will be double-checked for drift from the desired state.").Short('s').Default("1h").Duration()
		leaderElection           = app.Flag("leader-election", "Use leader election for the controller manager.").Short('l').Default("false").Envar("LEADER_ELECTION").Bool()
		maxReconcileRate         = app.Flag("max-reconcile-rate", "The global maximum number of reconciles per second across all controllers, with bursts of up to 10 times this rate.").Default("10").Int()
		maxConcurrentReconciles  = app.Flag("max-concurrent-reconciles", "The maximum number of resources each controller reconciles at the same time.").Default("10").Int()
		enableManagementPolicies = app.Flag("enable-management-policies", "Enable/disable support for Management Policies.").Default("true").Envar("ENABLE_MANAGEMENT_POLICIES").Bool()
		pollStateMetricInterval  = app.Flag("poll-state-metric", "State metric recording interval.").Default("5s").Duration()
		metricsBindAddress       = app.Flag("metrics-bind-address", "The address the metrics endpoint binds to.").Default(":8080").String()
		enableSecretCache        = app.Flag("enable-secret-cache", "Cache Secrets in memory. Disable to read Secrets directly from the API server, trading API requests for a smaller memory footprint.").Default("true").Envar("ENABLE_SECRET_CACHE").Bool()
	)
	app.Validate(func(*kingpin.Application) error {
		switch {
		case *maxReconcileRate <= 0:
			return fmt.Errorf("--max-reconcile-rate must be positive, got %d", *maxReconcileRate)
		case *maxConcurrentReconciles <= 0:
			return fmt.Errorf("--max-concurrent-reconciles must be positive, got %d", *maxConcurrentReconciles)
		}
		return nil
	})
	kingpin.MustParse(app.Parse(os.Args[1:]))

	zl := zap.New(zap.UseDevMode(*debug))
	log := logging.NewLogrLogger(zl.WithName("provider-sql"))

	// controller-runtime leaves its root logger unset by default and emits a
	// "log.SetLogger(...) was never called" warning (with a stack trace) on
	// every reconcile when it is never set. It is also very verbose even at
	// info level, so in non-debug mode we point it at a discard logger to keep
	// the previous quiet behaviour while still satisfying controller-runtime.
	if *debug {
		ctrl.SetLogger(zl)
	} else {
		ctrl.SetLogger(logr.Discard())
	}

	log.Debug("Starting", "sync-period", syncPeriod.String())

	cfg, err := ctrl.GetConfig()
	kingpin.FatalIfError(err, "Cannot get API server rest config")

	scheme := runtime.NewScheme()
	kingpin.FatalIfError(clientgoscheme.AddToScheme(scheme), "Cannot add clientgo scheme")
	kingpin.FatalIfError(apis.AddToScheme(scheme), "Cannot add SQL APIs to scheme")
	kingpin.FatalIfError(apiextensionsv1.AddToScheme(scheme), "Cannot register k8s apiextensions APIs to scheme")

	var clientOpts ctrlclient.Options
	if !*enableSecretCache {
		clientOpts.Cache = &ctrlclient.CacheOptions{DisableFor: []ctrlclient.Object{&corev1.Secret{}}}
	}

	mgr, err := ctrl.NewManager(cfg, ctrl.Options{
		Scheme:           scheme,
		Client:           clientOpts,
		LeaderElection:   *leaderElection,
		LeaderElectionID: "crossplane-leader-election-provider-sql",
		Cache: cache.Options{
			SyncPeriod:       syncPeriod,
			DefaultTransform: cache.TransformStripManagedFields(),
			ByObject: map[ctrlclient.Object]cache.ByObject{
				&apiextensionsv1.CustomResourceDefinition{}: {
					Transform: customresourcesgate.TransformStripCRDSchema,
				},
			},
		},
		Metrics: metricsserver.Options{
			BindAddress: *metricsBindAddress,
		},
	})
	kingpin.FatalIfError(err, "Cannot create controller manager")

	mrStateMetrics := statemetrics.NewMRStateMetrics()
	metrics.Registry.MustRegister(mrStateMetrics)

	mo := xpcontroller.MetricOptions{
		PollStateMetricInterval: *pollStateMetricInterval,
		MRStateMetrics:          mrStateMetrics,
	}

	o := xpcontroller.Options{
		Logger:                  log,
		MaxConcurrentReconciles: *maxConcurrentReconciles,
		PollInterval:            *pollInterval,
		GlobalRateLimiter:       ratelimiter.NewGlobal(*maxReconcileRate),
		Features:                &feature.Flags{},
		MetricOptions:           &mo,
	}
	if *enableManagementPolicies {
		o.Features.Enable(feature.EnableBetaManagementPolicies)
		log.Info("Beta feature enabled", "flag", feature.EnableBetaManagementPolicies)
	}

	// The CRD gate needs get/list/watch on CRDs, which installs with hand-managed RBAC may not grant.
	// Those start ungated, as they did before safe start, so cache sync cannot time out and crash-loop.
	precheckCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	canSafeStart, err := canWatchCRD(precheckCtx, mgr)
	kingpin.FatalIfError(err, "SafeStart precheck failed")
	if canSafeStart {
		crdGate := new(gate.Gate[schema.GroupVersionKind])
		o.Gate = crdGate
		gateOpts := xpcontroller.Options{
			Gate:                    crdGate,
			Logger:                  log,
			MaxConcurrentReconciles: 1,
			Groups: []string{
				"mssql.sql.crossplane.io",
				"mssql.sql.m.crossplane.io",
				"mysql.sql.crossplane.io",
				"mysql.sql.m.crossplane.io",
				"postgresql.sql.crossplane.io",
				"postgresql.sql.m.crossplane.io",
			},
		}
		kingpin.FatalIfError(customresourcesgate.Setup(mgr, gateOpts), "Cannot setup CRD gate controller")
		kingpin.FatalIfError(controller.SetupGated(mgr, o), "Cannot setup SQL controllers")
	} else {
		log.Info("Provider has missing RBAC permissions for watching CRDs, controller SafeStart capability will be disabled")
		kingpin.FatalIfError(controller.Setup(mgr, o), "Cannot setup SQL controllers")
	}
	kingpin.FatalIfError(mgr.Start(ctrl.SetupSignalHandler()), "Cannot start controller manager")
}

// canWatchCRD reports whether the provider may get, list and watch CRDs, which the CRD gate needs.
// provider-kubernetes and the upjet provider template run the same check.
func canWatchCRD(ctx context.Context, mgr ctrl.Manager) (bool, error) {
	for _, verb := range []string{"get", "list", "watch"} {
		sar := &authv1.SelfSubjectAccessReview{
			Spec: authv1.SelfSubjectAccessReviewSpec{
				ResourceAttributes: &authv1.ResourceAttributes{
					Group:    "apiextensions.k8s.io",
					Resource: "customresourcedefinitions",
					Verb:     verb,
				},
			},
		}
		if err := mgr.GetClient().Create(ctx, sar); err != nil {
			return false, fmt.Errorf("unable to perform RBAC check for verb %s on CustomResourceDefinitions: %w", verb, err)
		}
		if !sar.Status.Allowed {
			return false, nil
		}
	}
	return true, nil
}

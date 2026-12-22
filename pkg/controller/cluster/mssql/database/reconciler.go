/*
Copyright 2021 The Crossplane Authors.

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

package database

import (
	"context"

	"github.com/pkg/errors"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	xpcontroller "github.com/crossplane/crossplane-runtime/v2/pkg/controller"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/managed"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"

	clusterv1alpha1 "github.com/crossplane-contrib/provider-sql/apis/cluster/mssql/v1alpha1"
	"github.com/crossplane-contrib/provider-sql/pkg/clients/mssql"
	"github.com/crossplane-contrib/provider-sql/pkg/clients/pool"
	"github.com/crossplane-contrib/provider-sql/pkg/clients/xsql"
	"github.com/crossplane-contrib/provider-sql/pkg/controller/setup"
)

const (
	errNoProviderConfig  = "no providerConfigRef provided"
	errGetProviderConfig = "cannot get referenced ProviderConfig"
	errTrackUsage        = "cannot track ProviderConfig usage"
	errTrackPCUsage      = "cannot track ProviderConfig usage"
	errGetPC             = "cannot get ProviderConfig"
	errNoSecretRef       = "ProviderConfig does not reference a credentials Secret"
	errGetSecret         = "cannot get credentials Secret"

	errSelectDB = "cannot select database"
	errCreateDB = "cannot create database"
	errDropDB   = "cannot drop database"
)

// SetupGated adds a controller that reconciles Database managed resources,
// once its CRD is available.
func SetupGated(mgr ctrl.Manager, o xpcontroller.Options) error {
	return setup.SetupGated(mgr, o, Setup, clusterv1alpha1.DatabaseGroupVersionKind)
}

// Setup adds a controller that reconciles Database managed resources.
func Setup(mgr ctrl.Manager, o xpcontroller.Options) error {
	t := resource.NewLegacyProviderConfigUsageTracker(mgr.GetClient(), &clusterv1alpha1.ProviderConfigUsage{})
	return setup.Setup(mgr, o, setup.ControllerConfig{
		GVK:      clusterv1alpha1.DatabaseGroupVersionKind,
		Resource: &clusterv1alpha1.Database{},
		List:     &clusterv1alpha1.DatabaseList{},
		Connector: managed.WithTypedExternalConnector(&connector{
			kube:      mgr.GetClient(),
			track:     t.Track,
			newClient: mssql.New,
		}),
		ExtraOpts: []managed.ReconcilerOption{
			managed.WithProviderConfigUsageCleaner(t),
		},
	})
}

type connector struct {
	kube      client.Client
	track     func(ctx context.Context, mg resource.LegacyManaged) error
	newClient func(creds map[string][]byte, database string, poolOpts pool.Options) xsql.DB
}

var _ managed.TypedExternalConnector[*clusterv1alpha1.Database] = &connector{}

func (c *connector) Connect(ctx context.Context, mg *clusterv1alpha1.Database) (managed.TypedExternalClient[*clusterv1alpha1.Database], error) {
	if err := c.track(ctx, mg); err != nil {
		return nil, errors.Wrap(err, errTrackPCUsage)
	}

	// ProviderConfigReference could theoretically be nil, but in practice the
	// DefaultProviderConfig initializer will set it before we get here.
	pc := &clusterv1alpha1.ProviderConfig{}
	if err := c.kube.Get(ctx, types.NamespacedName{Name: mg.GetProviderConfigReference().Name}, pc); err != nil {
		return nil, errors.Wrap(err, errGetPC)
	}

	// We don't need to check the credentials source because we currently only
	// support one source (MySQLConnectionSecret), which is required and
	// enforced by the ProviderConfig schema.
	ref := pc.Spec.Credentials.ConnectionSecretRef
	if ref == nil {
		return nil, errors.New(errNoSecretRef)
	}

	s := &corev1.Secret{}
	if err := c.kube.Get(ctx, types.NamespacedName{Namespace: ref.Namespace, Name: ref.Name}, s); err != nil {
		return nil, errors.Wrap(err, errGetSecret)
	}

	secretData := xsql.RemapCredentialKeys(s.Data, pc.Spec.Credentials.SecretKeyMapping.ToMap())
	return &external{db: c.newClient(secretData, "", pool.Options{Config: pc.Spec.ConnectionPool.ToPoolConfig()})}, nil
}

type external struct{ db xsql.DB }

var _ managed.TypedExternalClient[*clusterv1alpha1.Database] = &external{}

func (c *external) Disconnect(ctx context.Context) error {
	// Do we need to implement this? Clean up any db connections?
	// The xsql.DB interface does not have a Disconnect method.
	return nil
}

func (c *external) Observe(ctx context.Context, mg *clusterv1alpha1.Database) (managed.ExternalObservation, error) {
	var name string
	query := "SELECT name FROM master.sys.databases WHERE name = @p1"
	err := c.db.Scan(ctx, xsql.Query{String: query, Parameters: []interface{}{meta.GetExternalName(mg)}}, &name)
	if xsql.IsNoRows(err) {
		return managed.ExternalObservation{ResourceExists: false}, nil
	}
	if err != nil {
		return managed.ExternalObservation{}, errors.Wrap(err, errSelectDB)
	}

	mg.SetConditions(xpv2.Available())

	return managed.ExternalObservation{
		ResourceExists: true,

		// TODO(turkenh): Support these when we have anything to update.
		ResourceLateInitialized: false,
		ResourceUpToDate:        true,
	}, nil
}

func (c *external) Create(ctx context.Context, mg *clusterv1alpha1.Database) (managed.ExternalCreation, error) {
	err := c.db.Exec(ctx, xsql.Query{String: "CREATE DATABASE " + mssql.QuoteIdentifier(meta.GetExternalName(mg))})
	return managed.ExternalCreation{}, errors.Wrap(err, errCreateDB)
}

func (c *external) Update(_ context.Context, _ *clusterv1alpha1.Database) (managed.ExternalUpdate, error) {
	// TODO(turkenh): Support updates once we have anything to update.
	return managed.ExternalUpdate{}, nil
}

func (c *external) Delete(ctx context.Context, mg *clusterv1alpha1.Database) (managed.ExternalDelete, error) {
	// The server refuses to drop a database while connections to it are
	// open, including the provider's own idle pooled ones.
	xsql.CloseDatabase(c.db, meta.GetExternalName(mg))
	err := c.db.Exec(ctx, xsql.Query{String: "DROP DATABASE IF EXISTS " + mssql.QuoteIdentifier(meta.GetExternalName(mg))})
	return managed.ExternalDelete{}, errors.Wrap(err, errDropDB)
}

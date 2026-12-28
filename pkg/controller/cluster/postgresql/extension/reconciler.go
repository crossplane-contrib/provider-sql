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

package extension

import (
	"context"
	"strings"

	"github.com/lib/pq"
	"github.com/pkg/errors"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	xpcontroller "github.com/crossplane/crossplane-runtime/v2/pkg/controller"
	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/managed"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"

	"github.com/crossplane-contrib/provider-sql/apis/cluster/postgresql/v1alpha1"
	"github.com/crossplane-contrib/provider-sql/pkg/clients/pool"
	"github.com/crossplane-contrib/provider-sql/pkg/clients/postgresql"
	"github.com/crossplane-contrib/provider-sql/pkg/clients/xsql"
	"github.com/crossplane-contrib/provider-sql/pkg/controller/cluster/postgresql/connect"
	"github.com/crossplane-contrib/provider-sql/pkg/controller/setup"
)

const (
	errTrackPCUsage = "cannot track ProviderConfig usage"
	errGetPC        = "cannot get ProviderConfig"
	errNoSecretRef  = "ProviderConfig does not reference a credentials Secret"
	errGetSecret    = "cannot get credentials Secret"

	errSelectExtension = "cannot select extension"
	errCreateExtension = "cannot create extension"
	errDropExtension   = "cannot drop extension"
)

// SetupGated adds a controller that reconciles Extension managed resources,
// once its CRD is available.
func SetupGated(mgr ctrl.Manager, o xpcontroller.Options) error {
	return setup.SetupGated(mgr, o, Setup, v1alpha1.ExtensionGroupVersionKind)
}

// Setup adds a controller that reconciles Extension managed resources.
func Setup(mgr ctrl.Manager, o xpcontroller.Options) error {
	t := resource.NewLegacyProviderConfigUsageTracker(mgr.GetClient(), &v1alpha1.ProviderConfigUsage{})
	return setup.Setup(mgr, o, setup.ControllerConfig{
		GVK:      v1alpha1.ExtensionGroupVersionKind,
		Resource: &v1alpha1.Extension{},
		List:     &v1alpha1.ExtensionList{},
		Connector: managed.WithTypedExternalConnector(&connector{
			kube:  mgr.GetClient(),
			track: t.Track,
			newDB: postgresql.NewWithPasswordProvider,
		}),
		ExtraOpts: []managed.ReconcilerOption{
			managed.WithProviderConfigUsageCleaner(t),
		},
	})
}

type connector struct {
	kube  client.Client
	track func(ctx context.Context, mg resource.LegacyManaged) error
	newDB func(creds map[string][]byte, database string, sslmode string, password xsql.PasswordProvider, poolCfg pool.Config) xsql.DB
}

var _ managed.TypedExternalConnector[*v1alpha1.Extension] = &connector{}

func (c *connector) Connect(ctx context.Context, mg *v1alpha1.Extension) (managed.TypedExternalClient[*v1alpha1.Extension], error) {
	if err := c.track(ctx, mg); err != nil {
		return nil, errors.Wrap(err, errTrackPCUsage)
	}

	// ProviderConfigReference could theoretically be nil, but in practice the
	// DefaultProviderConfig initializer will set it before we get here.
	pc := &v1alpha1.ProviderConfig{}
	if err := c.kube.Get(ctx, types.NamespacedName{Name: mg.GetProviderConfigReference().Name}, pc); err != nil {
		return nil, errors.Wrap(err, errGetPC)
	}

	// Load connection details for either password or IAM authentication.
	ref := pc.Spec.Credentials.ConnectionSecretRef
	if ref == nil {
		return nil, errors.New(errNoSecretRef)
	}

	s := &corev1.Secret{}
	if err := c.kube.Get(ctx, types.NamespacedName{Namespace: ref.Namespace, Name: ref.Name}, s); err != nil {
		return nil, errors.Wrap(err, errGetSecret)
	}

	secretData := xsql.RemapCredentialKeys(s.Data, pc.Spec.Credentials.SecretKeyMapping.ToMap())

	sslMode, password, err := connect.Configure(ctx, c.kube, pc, secretData)
	if err != nil {
		return nil, err
	}

	// We do not want to create an extension on the default DB
	// if the user was expecting a database name to be resolved.
	if mg.Spec.ForProvider.Database != nil {
		return &external{db: c.newDB(secretData, *mg.Spec.ForProvider.Database, sslMode, password, connect.PoolConfig(pc, secretData).ForDatabase(*mg.Spec.ForProvider.Database, pc.Spec.DefaultDatabase))}, nil
	}

	return &external{db: c.newDB(secretData, pc.Spec.DefaultDatabase, sslMode, password, connect.PoolConfig(pc, secretData))}, nil
}

type external struct{ db xsql.DB }

var _ managed.TypedExternalClient[*v1alpha1.Extension] = &external{}

func (c *external) Observe(ctx context.Context, mg *v1alpha1.Extension) (managed.ExternalObservation, error) {
	// If the Extension exists, it will have all of these properties.
	observed := v1alpha1.ExtensionParameters{
		Version: new(string),
	}

	// Read the default version alongside the installed version.
	// It is NULL when the control file is missing.
	var defaultVersion string

	query := "SELECT e.extversion, COALESCE(a.default_version, '') " +
		"FROM pg_extension e " +
		"LEFT JOIN pg_available_extensions a ON a.name = e.extname " +
		"WHERE e.extname = $1"

	err := c.db.Scan(ctx, xsql.Query{
		String:     query,
		Parameters: []interface{}{mg.Spec.ForProvider.Extension},
	},
		observed.Version,
		&defaultVersion,
	)

	// If the database we try to connect on does not exist then
	// there cannot be an extension on that database either.
	if xsql.IsNoRows(err) || postgresql.IsInvalidCatalog(err) {
		// Nothing installed: stop reporting the last version seen.
		mg.Status.AtProvider = v1alpha1.ExtensionObservation{}
		return managed.ExternalObservation{ResourceExists: false}, nil
	}
	if err != nil {
		return managed.ExternalObservation{}, errors.Wrap(err, errSelectExtension)
	}

	mg.Status.AtProvider = v1alpha1.ExtensionObservation{
		InstalledVersion: *observed.Version,
		DefaultVersion:   defaultVersion,
	}
	mg.SetConditions(xpv2.Available())

	return managed.ExternalObservation{
		ResourceExists:          true,
		ResourceLateInitialized: lateInit(observed, &mg.Spec.ForProvider),
		ResourceUpToDate:        upToDate(observed, mg.Spec.ForProvider),
	}, nil
}

func (c *external) Create(ctx context.Context, mg *v1alpha1.Extension) (managed.ExternalCreation, error) { //nolint:gocyclo
	var b strings.Builder
	b.WriteString("CREATE EXTENSION IF NOT EXISTS ")
	b.WriteString(pq.QuoteIdentifier(mg.Spec.ForProvider.Extension))

	if mg.Spec.ForProvider.Version != nil {
		b.WriteString(" WITH VERSION ")
		b.WriteString(pq.QuoteIdentifier(*mg.Spec.ForProvider.Version))
	}

	return managed.ExternalCreation{}, errors.Wrap(c.db.Exec(ctx, xsql.Query{String: b.String()}), errCreateExtension)
}

func (c *external) Update(_ context.Context, mg *v1alpha1.Extension) (managed.ExternalUpdate, error) { //nolint:gocyclo
	return managed.ExternalUpdate{}, nil
}

func (c *external) Disconnect(ctx context.Context) error {
	return nil
}

func (c *external) Delete(ctx context.Context, mg *v1alpha1.Extension) (managed.ExternalDelete, error) {
	err := c.db.Exec(ctx, xsql.Query{String: "DROP EXTENSION IF EXISTS " + pq.QuoteIdentifier(mg.Spec.ForProvider.Extension)})
	return managed.ExternalDelete{}, errors.Wrap(err, errDropExtension)
}

func upToDate(observed, desired v1alpha1.ExtensionParameters) bool {
	if desired.Version == nil || (observed.Version != nil && *desired.Version == *observed.Version) {
		return true
	}
	return false
}

func lateInit(observed v1alpha1.ExtensionParameters, desired *v1alpha1.ExtensionParameters) bool {
	li := false

	if desired.Version == nil && observed.Version != nil {
		desired.Version = observed.Version
		li = true
	}

	return li
}

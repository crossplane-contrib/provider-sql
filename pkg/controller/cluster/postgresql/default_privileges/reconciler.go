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

package default_privileges

import (
	"context"
	"fmt"
	"sort"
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

	errSelectDefaultPrivileges = "cannot select default privileges"
	errCreateDefaultPrivileges = "cannot create default privileges"
	errRevokeDefaultPrivileges = "cannot revoke default privileges"
	errNoRole                  = "role not passed or could not be resolved"
	errNoTargetRole            = "target role not passed or could not be resolved"
	errNoObjectType            = "object type not passed"
	errNoSchema                = "schema is required when objectType is not schema"
	errSchemaWithSchemaType    = "schema must not be set when objectType is schema"
)

// SetupGated adds a controller that reconciles DefaultPrivileges managed resources,
// once its CRD is available.
func SetupGated(mgr ctrl.Manager, o xpcontroller.Options) error {
	return setup.SetupGated(mgr, o, Setup, v1alpha1.DefaultPrivilegesGroupVersionKind)
}

// Setup adds a controller that reconciles DefaultPrivileges managed resources.
func Setup(mgr ctrl.Manager, o xpcontroller.Options) error {
	t := resource.NewLegacyProviderConfigUsageTracker(mgr.GetClient(), &v1alpha1.ProviderConfigUsage{})
	return setup.Setup(mgr, o, setup.ControllerConfig{
		GVK:      v1alpha1.DefaultPrivilegesGroupVersionKind,
		Resource: &v1alpha1.DefaultPrivileges{},
		List:     &v1alpha1.DefaultPrivilegesList{},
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

func (c *connector) Connect(ctx context.Context, mg *v1alpha1.DefaultPrivileges) (managed.TypedExternalClient[*v1alpha1.DefaultPrivileges], error) {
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

	// Connect to the specific database if provided, otherwise use the default.
	// ALTER DEFAULT PRIVILEGES is per-database, so we must connect to the target database.
	database := pc.Spec.DefaultDatabase
	if mg.Spec.ForProvider.Database != nil {
		database = *mg.Spec.ForProvider.Database
	}

	secretData := xsql.RemapCredentialKeys(s.Data, pc.Spec.Credentials.SecretKeyMapping.ToMap())

	sslMode, password, err := connect.Configure(ctx, c.kube, pc, secretData)
	if err != nil {
		return nil, err
	}

	return &external{db: c.newDB(secretData, database, sslMode, password, connect.PoolConfig(pc, secretData).ForDatabase(database, pc.Spec.DefaultDatabase))}, nil
}

type external struct {
	db xsql.DB
}

var (
	objectTypes = map[string]string{
		"table":    "r",
		"sequence": "S",
		"function": "f",
		"type":     "T",
		"schema":   "n",
	}
)

func selectDefaultPrivilegesQuery(gp v1alpha1.DefaultPrivilegesParameters, q *xsql.Query) {
	// Filter by object type, grantee (TO role), target role (FOR ROLE), and
	// schema (IN SCHEMA). Without the target-role and schema filters, default
	// privileges for a different target role or schema that happen to grant the
	// same privileges to the same grantee are mistaken for this resource's
	// grants, so Observe reports the resource as up-to-date and Create is never
	// called.
	sqlString := `
	select distinct(default_acl.privilege_type)
	from pg_roles grantee
	join (SELECT defaclrole, defaclnamespace, (aclexplode(defaclacl)).* FROM pg_default_acl
	WHERE defaclobjtype = $1) default_acl
	on grantee.oid = default_acl.grantee
	join pg_roles target_role
	on target_role.oid = default_acl.defaclrole
	where grantee.rolname = $2
	and target_role.rolname = $3
	`
	params := []interface{}{
		objectTypes[*gp.ObjectType],
		*gp.Role,
		*gp.TargetRole,
	}
	if gp.Schema != nil {
		sqlString += ` and default_acl.defaclnamespace = (select oid from pg_namespace where nspname = $4)`
		params = append(params, *gp.Schema)
	} else {
		sqlString += ` and default_acl.defaclnamespace = 0`
	}
	sqlString += `;`
	q.String = sqlString
	q.Parameters = params
}

func withOption(option *v1alpha1.GrantOption) string {
	if option != nil {
		return fmt.Sprintf("WITH %s OPTION", string(*option))
	}
	return ""
}

func inSchema(params *v1alpha1.DefaultPrivilegesParameters) string {
	// PostgreSQL does not allow IN SCHEMA with ON SCHEMAS.
	if params.Schema != nil && (params.ObjectType == nil || *params.ObjectType != "schema") {
		return fmt.Sprintf("IN SCHEMA %s", pq.QuoteIdentifier(*params.Schema))
	}
	return ""
}

func createDefaultPrivilegesQuery(gp v1alpha1.DefaultPrivilegesParameters, q *xsql.Query) {
	roleName := pq.QuoteIdentifier(*gp.Role)
	targetRoleName := pq.QuoteIdentifier(*gp.TargetRole)

	query := strings.TrimSpace(fmt.Sprintf(
		"ALTER DEFAULT PRIVILEGES FOR ROLE %s %s GRANT %s ON %sS TO %s %s",
		targetRoleName,
		inSchema(&gp),
		strings.Join(gp.Privileges.ToStringSlice(), ","),
		strings.ToUpper(*gp.ObjectType),
		roleName,
		withOption(gp.WithOption),
	))

	q.String = query
}

func deleteDefaultPrivilegesQuery(gp v1alpha1.DefaultPrivilegesParameters, q *xsql.Query) {
	roleName := pq.QuoteIdentifier(*gp.Role)
	targetRoleName := pq.QuoteIdentifier(*gp.TargetRole)

	query := strings.TrimSpace(fmt.Sprintf(
		"ALTER DEFAULT PRIVILEGES FOR ROLE %s %s REVOKE ALL ON %sS FROM %s",
		targetRoleName,
		inSchema(&gp),
		strings.ToUpper(*gp.ObjectType),
		roleName,
	))

	q.String = query

}

func matchingGrants(currentGrants []string, specGrants []string) bool {
	if len(currentGrants) != len(specGrants) {
		return false
	}

	sort.Strings(currentGrants)
	sort.Strings(specGrants)

	for i, g := range currentGrants {
		if g != specGrants[i] {
			return false
		}
	}

	return true
}

func (c *external) Disconnect(ctx context.Context) error {
	return nil
}

func (c *external) Observe(ctx context.Context, mg *v1alpha1.DefaultPrivileges) (managed.ExternalObservation, error) { //nolint:gocyclo
	if mg.Spec.ForProvider.Role == nil {
		return managed.ExternalObservation{}, errors.New(errNoRole)
	}

	if mg.Spec.ForProvider.TargetRole == nil {
		return managed.ExternalObservation{}, errors.New(errNoTargetRole)
	}

	if mg.Spec.ForProvider.ObjectType == nil {
		return managed.ExternalObservation{}, errors.New(errNoObjectType)
	}

	if *mg.Spec.ForProvider.ObjectType != "schema" && mg.Spec.ForProvider.Schema == nil {
		return managed.ExternalObservation{}, errors.New(errNoSchema)
	}

	if *mg.Spec.ForProvider.ObjectType == "schema" && mg.Spec.ForProvider.Schema != nil {
		return managed.ExternalObservation{}, errors.New(errSchemaWithSchemaType)
	}

	gp := mg.Spec.ForProvider
	var query xsql.Query
	selectDefaultPrivilegesQuery(gp, &query)

	var defaultPrivileges []string

	rows, err := c.db.Query(ctx, query)
	// Dropping a database also drops its pg_default_acl, so 3D000 means gone.
	// This holds only for a named database. The ProviderConfig default may
	// have changed since the privileges were created.
	// https://www.postgresql.org/docs/current/sql-alterdefaultprivileges.html
	gone := postgresql.IsInvalidCatalog(err) && gp.Database != nil
	if xsql.IsNoRows(err) || gone {
		return managed.ExternalObservation{ResourceExists: false}, nil
	}

	if err != nil {
		return managed.ExternalObservation{}, errors.Wrap(err, errSelectDefaultPrivileges)
	}
	defer rows.Close() //nolint:errcheck
	for rows.Next() {
		var privilege string
		if err := rows.Scan(&privilege); err != nil {
			return managed.ExternalObservation{}, errors.Wrap(err, errSelectDefaultPrivileges)
		}
		defaultPrivileges = append(defaultPrivileges, privilege)
	}

	// Check for any errors encountered during iteration
	if err := rows.Err(); err != nil {
		return managed.ExternalObservation{}, errors.Wrap(err, errSelectDefaultPrivileges)
	}

	// If no default privileges are found, the resource does not exist.
	// Maybe this is covered by the xsql.IsNoRows(err) check above?
	if len(defaultPrivileges) == 0 {
		return managed.ExternalObservation{ResourceExists: false}, nil
	}

	mg.SetConditions(xpv2.Available())

	resourceMatches := matchingGrants(defaultPrivileges, gp.Privileges.ToStringSlice())
	return managed.ExternalObservation{
		ResourceLateInitialized: false,
		// check that the list of grants matches the expected grants
		// if not, the resource is not up to date.
		// Because create first revokes all grants and then grants them again,
		// we can assume that if the grants are present, they are up to date.
		ResourceExists:   resourceMatches,
		ResourceUpToDate: resourceMatches,
	}, nil
}

func (c *external) Create(ctx context.Context, mg *v1alpha1.DefaultPrivileges) (managed.ExternalCreation, error) {

	mg.SetConditions(xpv2.Creating())

	var createQuery xsql.Query
	createDefaultPrivilegesQuery(mg.Spec.ForProvider, &createQuery)

	var deleteQuery xsql.Query
	deleteDefaultPrivilegesQuery(mg.Spec.ForProvider, &deleteQuery)

	err := c.db.ExecTx(ctx, []xsql.Query{
		deleteQuery, createQuery,
	})

	return managed.ExternalCreation{}, errors.Wrap(err, errCreateDefaultPrivileges)
}

func (c *external) Update(
	ctx context.Context, mg *v1alpha1.DefaultPrivileges) (managed.ExternalUpdate, error) {
	// Update is a no-op, as permissions are fully revoked and then granted in the Create function,
	// inside a transaction. Same approach as the grant resource.
	return managed.ExternalUpdate{}, nil
}

func (c *external) Delete(ctx context.Context, mg *v1alpha1.DefaultPrivileges) (managed.ExternalDelete, error) {
	var query xsql.Query

	mg.SetConditions(xpv2.Deleting())

	deleteDefaultPrivilegesQuery(mg.Spec.ForProvider, &query)

	return managed.ExternalDelete{}, errors.Wrap(c.db.Exec(ctx, query), errRevokeDefaultPrivileges)
}

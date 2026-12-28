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

package role

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/lib/pq"
	"github.com/pkg/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	xpcontroller "github.com/crossplane/crossplane-runtime/v2/pkg/controller"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/password"
	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/managed"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"

	namespacedv1alpha1 "github.com/crossplane-contrib/provider-sql/apis/namespaced/postgresql/v1alpha1"
	"github.com/crossplane-contrib/provider-sql/pkg/clients"
	"github.com/crossplane-contrib/provider-sql/pkg/clients/postgresql"
	"github.com/crossplane-contrib/provider-sql/pkg/clients/xsql"
	"github.com/crossplane-contrib/provider-sql/pkg/controller/namespaced/postgresql/provider"
	"github.com/crossplane-contrib/provider-sql/pkg/controller/setup"
)

const (
	errTrackPCUsage = "cannot track ProviderConfig usage"

	errSelectRole                = "cannot select role"
	errGetRoleFailed             = "cannot get role"
	errEntraPrincipalMismatch    = "PostgreSQL role %s exists but is not mapped to Entra object %s with type %s"
	errEntraPrincipalAdmin       = "PostgreSQL role %s is unexpectedly an Entra administrator"
	errCreateRole                = "cannot create role"
	errDropRole                  = "cannot drop role"
	errUpdateRole                = "cannot update role"
	errGetPasswordSecretFailed   = "cannot get password secret"
	errGetConnectionSecretFailed = "cannot get connection secret"
	errSetRoleConfigs            = "cannot set role configuration parameters"
)

// SetupGated adds a controller that reconciles Role managed resources,
// once its CRD is available.
func SetupGated(mgr ctrl.Manager, o xpcontroller.Options) error {
	return setup.SetupGated(mgr, o, Setup, namespacedv1alpha1.RoleGroupVersionKind)
}

// Setup adds a controller that reconciles Role managed resources.
func Setup(mgr ctrl.Manager, o xpcontroller.Options) error {
	t := resource.NewProviderConfigUsageTracker(mgr.GetClient(), &namespacedv1alpha1.ProviderConfigUsage{})
	return setup.Setup(mgr, o, setup.ControllerConfig{
		GVK:       namespacedv1alpha1.RoleGroupVersionKind,
		Resource:  &namespacedv1alpha1.Role{},
		List:      &namespacedv1alpha1.RoleList{},
		SecretRef: passwordSecretRef,
		Connector: managed.WithTypedExternalConnector(&connector{
			kube:      mgr.GetClient(),
			apiReader: mgr.GetAPIReader(),
			track:     t.Track,
			newDB:     postgresql.NewWithPasswordProvider,
		}),
		ExtraOpts: []managed.ReconcilerOption{
			managed.WithProviderConfigUsageCleaner(t),
		},
	})
}

type connector struct {
	kube      client.Client
	apiReader client.Reader
	track     func(ctx context.Context, mg resource.ModernManaged) error
	newDB     func(creds map[string][]byte, database string, sslmode string, password xsql.PasswordProvider) xsql.DB
}

var _ managed.TypedExternalConnector[*namespacedv1alpha1.Role] = &connector{}

func (c *connector) Connect(ctx context.Context, mg *namespacedv1alpha1.Role) (managed.TypedExternalClient[*namespacedv1alpha1.Role], error) {
	if err := c.track(ctx, mg); err != nil {
		return nil, errors.Wrap(err, errTrackPCUsage)
	}

	// ProviderConfigReference could theoretically be nil, but in practice the
	// DefaultProviderConfig initializer will set it before we get here.
	providerInfo, err := provider.GetProviderConfig(ctx, c.kube, mg)
	if err != nil {
		return nil, err
	}

	return &external{
		db:        c.newDB(providerInfo.SecretData, providerInfo.DefaultDatabase, clients.ToString(providerInfo.SSLMode), providerInfo.PasswordProvider),
		kube:      c.kube,
		apiReader: c.apiReader,
	}, nil
}

type external struct {
	db        xsql.DB
	kube      client.Client
	apiReader client.Reader
}

var _ managed.TypedExternalClient[*namespacedv1alpha1.Role] = &external{}

func negateClause(clause string, negate *bool, out *[]string) {
	// If clause boolean is not set (nil pointer), do not push a setting.
	// This means the postgres default is applied.
	if negate == nil {
		return
	}

	if !(*negate) {
		clause = "NO" + clause
	}
	*out = append(*out, clause)
}

func privilegesToClauses(p namespacedv1alpha1.RolePrivilege) []string {
	// Never copy user inputted data to this string. These values are
	// passed directly into the query.
	pc := []string{}

	negateClause("SUPERUSER", p.SuperUser, &pc)
	negateClause("INHERIT", p.Inherit, &pc)
	negateClause("CREATEDB", p.CreateDb, &pc)
	negateClause("CREATEROLE", p.CreateRole, &pc)
	negateClause("LOGIN", p.Login, &pc)
	negateClause("REPLICATION", p.Replication, &pc)
	negateClause("BYPASSRLS", p.BypassRls, &pc)

	return pc
}

func changedPrivs(existing []string, desired []string) []string {
	// If existing is shorter than desired, we don't have a full prior
	// observation to compare against (e.g. the role's status hasn't been
	// persisted yet). Apply the full desired set rather than treating
	// this as an unrecoverable comparison failure.
	if len(existing) < len(desired) {
		return desired
	}

	// The input slices here are outputted by privilegesToClauses above.
	// Because these are created by repeated calls to negateClause in the
	// same order, we can rely on each clause being in the same array
	// position in the 'desired' and 'existing' inputs.

	out := []string{}
	for i, v := range desired {
		if v != existing[i] {
			out = append(out, v)
		}
	}
	return out
}

func (c *external) Observe(ctx context.Context, mg *namespacedv1alpha1.Role) (managed.ExternalObservation, error) {
	observed := &namespacedv1alpha1.RoleParameters{
		Privileges: namespacedv1alpha1.RolePrivilege{
			SuperUser:   new(bool),
			Inherit:     new(bool),
			CreateDb:    new(bool),
			CreateRole:  new(bool),
			Login:       new(bool),
			Replication: new(bool),
			BypassRls:   new(bool),
		},
	}

	query := "SELECT " +
		"rolsuper, " +
		"rolinherit, " +
		"rolcreatedb, " +
		"rolcreaterole, " +
		"rolcanlogin, " +
		"rolreplication, " +
		"rolbypassrls, " +
		"rolconnlimit, " +
		"rolconfig " +
		"FROM pg_roles WHERE rolname = $1"

	var rolconfigs []string
	err := c.db.Scan(ctx,
		xsql.Query{
			String: query,
			Parameters: []interface{}{
				meta.GetExternalName(mg),
			},
		},
		&observed.Privileges.SuperUser,
		&observed.Privileges.Inherit,
		&observed.Privileges.CreateDb,
		&observed.Privileges.CreateRole,
		&observed.Privileges.Login,
		&observed.Privileges.Replication,
		&observed.Privileges.BypassRls,
		&observed.ConnectionLimit,
		pq.Array(&rolconfigs),
	)

	if xsql.IsNoRows(err) {
		return managed.ExternalObservation{ResourceExists: false}, nil
	}
	if err != nil {
		return managed.ExternalObservation{}, errors.Wrap(err, errSelectRole)
	}
	if mg.Spec.ForProvider.AzureEntra != nil {
		if err := c.validateAzureEntraRole(ctx, mg); err != nil {
			return managed.ExternalObservation{}, err
		}
	}
	if len(rolconfigs) > 0 {
		var rc []namespacedv1alpha1.RoleConfigurationParameter
		for _, c := range rolconfigs {
			kv := strings.Split(c, "=")
			rc = append(rc, namespacedv1alpha1.RoleConfigurationParameter{
				Name:  kv[0],
				Value: kv[1],
			})
		}
		observed.ConfigurationParameters = &rc
	}
	mg.Status.AtProvider.ConfigurationParameters = observed.ConfigurationParameters

	pwdChanged := false
	if mg.Spec.ForProvider.AzureEntra == nil {
		_, varPwdChanged, err := c.getPassword(ctx, mg)
		if err != nil {
			return managed.ExternalObservation{}, err
		}
		pwdChanged = varPwdChanged
	}

	mg.SetConditions(xpv2.Available())

	// PrivilegesAsClauses is used as role status output
	mg.Status.AtProvider.PrivilegesAsClauses = privilegesToClauses(observed.Privileges)

	// Publish the username, the endpoint and the port on every observation,
	// so the connection secret follows the server when the ProviderConfig's
	// credentials change.
	return managed.ExternalObservation{
		ResourceExists:          true,
		ResourceLateInitialized: lateInit(observed, &mg.Spec.ForProvider),
		ResourceUpToDate:        !pwdChanged && upToDate(observed, &mg.Spec.ForProvider),
		// Observe doesn't know the password, so it passes an empty one and
		// WithoutEmptyValues leaves it out. The details are merged into the
		// connection secret, so an omitted key keeps its value if the secret
		// has one, such as the password published by Create or a password
		// change.
		ConnectionDetails: xsql.WithoutEmptyValues(c.db.GetConnectionDetails(meta.GetExternalName(mg), "")),
	}, nil
}

func (c *external) validateAzureEntraRole(ctx context.Context, mg *namespacedv1alpha1.Role) error {
	var principalType string
	var objectID string
	var isAdmin bool
	err := c.db.Scan(ctx, xsql.Query{
		String:     "SELECT principaltype, objectid, isadmin FROM pg_catalog.pgaadauth_list_principals(false) WHERE rolname = $1",
		Parameters: []interface{}{meta.GetExternalName(mg)},
	}, &principalType, &objectID, &isAdmin)
	expectedType := azureEntraPostgreSQLPrincipalType(mg.Spec.ForProvider.AzureEntra.PrincipalType)
	if xsql.IsNoRows(err) {
		return errors.Errorf(errEntraPrincipalMismatch, meta.GetExternalName(mg), mg.Spec.ForProvider.AzureEntra.ObjectID, expectedType)
	}
	if err != nil {
		return errors.Wrap(err, errSelectRole)
	}
	if principalType != expectedType || !strings.EqualFold(objectID, mg.Spec.ForProvider.AzureEntra.ObjectID) {
		return errors.Errorf(errEntraPrincipalMismatch, meta.GetExternalName(mg), mg.Spec.ForProvider.AzureEntra.ObjectID, expectedType)
	}
	if isAdmin {
		return errors.Errorf(errEntraPrincipalAdmin, meta.GetExternalName(mg))
	}
	return nil
}

func (c *external) Create(ctx context.Context, mg *namespacedv1alpha1.Role) (managed.ExternalCreation, error) {
	mg.SetConditions(xpv2.Creating())

	crn := pq.QuoteIdentifier(meta.GetExternalName(mg))
	privs := privilegesToClauses(mg.Spec.ForProvider.Privileges)

	pw, err := c.createRole(ctx, mg, crn, privs)
	if err != nil {
		return managed.ExternalCreation{}, err
	}

	// PrivilegesAsClauses is used as role status output
	// Update here so that state is reflected to the user prior to the next
	// reconciler loop.
	mg.Status.AtProvider.PrivilegesAsClauses = privs
	if mg.Spec.ForProvider.ConfigurationParameters != nil {
		for _, v := range *mg.Spec.ForProvider.ConfigurationParameters {
			if err := c.db.Exec(ctx, xsql.Query{
				String: fmt.Sprintf("ALTER ROLE %s set %s=%s", crn, pq.QuoteIdentifier(v.Name), pq.QuoteIdentifier(v.Value)),
			}); err != nil {
				return managed.ExternalCreation{}, errors.Wrap(err, errSetRoleConfigs)
			}
		}
		mg.Status.AtProvider.ConfigurationParameters = mg.Spec.ForProvider.ConfigurationParameters
	}

	return managed.ExternalCreation{
		ConnectionDetails: c.db.GetConnectionDetails(meta.GetExternalName(mg), pw),
	}, nil
}

func (c *external) createRole(ctx context.Context, mg *namespacedv1alpha1.Role, crn string, privs []string) (string, error) {
	if mg.Spec.ForProvider.AzureEntra != nil {
		if err := c.createAzureEntraRole(ctx, mg); err != nil {
			return "", err
		}
		if err := c.applyRolePrivileges(ctx, crn, privs); err != nil {
			return "", err
		}
		return "", nil
	}

	pw, _, err := c.getPassword(ctx, mg)
	if err != nil {
		return "", err
	}
	if pw == "" {
		pw, err = password.Generate()
		if err != nil {
			return "", err
		}
	}

	// NOTE we're not using pq's "Parameters" setting here
	// because it does not allow us to pass identifiers.
	if err := c.db.Exec(ctx, xsql.Query{
		String: fmt.Sprintf(
			"CREATE ROLE %s PASSWORD %s %s",
			crn,
			pq.QuoteLiteral(pw),
			strings.Join(privs, " "),
		),
	}); err != nil {
		return "", errors.Wrap(err, errCreateRole)
	}
	return pw, nil
}

func (c *external) createAzureEntraRole(ctx context.Context, mg *namespacedv1alpha1.Role) error {
	if err := c.db.Exec(ctx, xsql.Query{
		String: "SELECT pg_catalog.pgaadauth_create_principal_with_oid($1, $2, $3, false, false)",
		Parameters: []interface{}{
			meta.GetExternalName(mg),
			mg.Spec.ForProvider.AzureEntra.ObjectID,
			azureEntraPostgreSQLPrincipalType(mg.Spec.ForProvider.AzureEntra.PrincipalType),
		},
	}); err != nil {
		return errors.Wrap(err, errCreateRole)
	}
	return nil
}

func (c *external) applyRolePrivileges(ctx context.Context, crn string, privs []string) error {
	if len(privs) == 0 {
		return nil
	}
	if err := c.db.Exec(ctx, xsql.Query{
		String: fmt.Sprintf("ALTER ROLE %s %s", crn, strings.Join(privs, " ")),
	}); err != nil {
		return errors.Wrap(err, errCreateRole)
	}
	return nil
}

func (c *external) Update(ctx context.Context, mg *namespacedv1alpha1.Role) (managed.ExternalUpdate, error) { //nolint:gocyclo
	// NOTE(benagricola): This is just a touch over the cyclomatic complexity
	// limit, but is unlikely to become more complex unless new role features
	// are added. Think about splitting this method up if new functionality
	// is desired.

	pw := ""
	pwchanged := false
	var err error
	if mg.Spec.ForProvider.AzureEntra == nil {
		pw, pwchanged, err = c.getPassword(ctx, mg)
		if err != nil {
			return managed.ExternalUpdate{}, err
		}
	}

	crn := pq.QuoteIdentifier(meta.GetExternalName(mg))

	if pwchanged {
		if pw == "" {
			pw, err = password.Generate()
			if err != nil {
				return managed.ExternalUpdate{}, err
			}
		}
		if err := c.db.Exec(ctx, xsql.Query{
			String: fmt.Sprintf("ALTER ROLE %s PASSWORD %s", crn, pq.QuoteLiteral(pw)),
		}); err != nil {
			return managed.ExternalUpdate{}, errors.Wrap(err, errUpdateRole)
		}
	}

	privs := privilegesToClauses(mg.Spec.ForProvider.Privileges)
	cp := changedPrivs(mg.Status.AtProvider.PrivilegesAsClauses, privs)

	if len(cp) > 0 {
		if err := c.db.Exec(ctx, xsql.Query{
			String: fmt.Sprintf("ALTER ROLE %s %s", crn, strings.Join(cp, " ")),
		}); err != nil {
			return managed.ExternalUpdate{}, errors.Wrap(err, errUpdateRole)
		}
	}

	// PrivilegesAsClauses is used as role status output
	// Update here so that state is reflected to the user prior to the next
	// reconciler loop.
	mg.Status.AtProvider.PrivilegesAsClauses = privs

	// Checks if current role configuration parameters differs from desired state.
	// If difference, reset all parameters and apply desired parameters in a transaction
	if mg.Spec.ForProvider.ConfigurationParameters != nil && !cmp.Equal(mg.Status.AtProvider.ConfigurationParameters, mg.Spec.ForProvider.ConfigurationParameters,
		cmpopts.SortSlices(func(o, d namespacedv1alpha1.RoleConfigurationParameter) bool { return o.Name < d.Name })) {
		q := make([]xsql.Query, 0)
		q = append(q, xsql.Query{
			String: fmt.Sprintf("ALTER ROLE %s RESET ALL", crn),
		})
		// search_path="$user", public is valid so need to handle that
		for _, v := range *mg.Spec.ForProvider.ConfigurationParameters {
			sb := strings.Builder{}
			values := strings.Split(v.Value, ",")
			for i, v := range values {
				sb.WriteString(pq.QuoteLiteral(strings.TrimSpace(strings.Trim(v, "'\""))))
				if i < len(values)-1 {
					sb.WriteString(",")
				}
			}
			q = append(q, xsql.Query{
				String: fmt.Sprintf("ALTER ROLE %s set %s=%s", crn, pq.QuoteIdentifier(v.Name), sb.String()),
			})
		}
		if err := c.db.ExecTx(ctx, q); err != nil {
			return managed.ExternalUpdate{}, errors.Wrap(err, errUpdateRole)
		}
		// Update state to reflect the current configuration parameters
		mg.Status.AtProvider.ConfigurationParameters = mg.Spec.ForProvider.ConfigurationParameters
	}
	cl := mg.Spec.ForProvider.ConnectionLimit
	if cl != nil {
		if err := c.db.Exec(ctx, xsql.Query{
			String: fmt.Sprintf("ALTER ROLE %s CONNECTION LIMIT %d", crn, int64(*cl)),
		}); err != nil {
			return managed.ExternalUpdate{}, errors.Wrap(err, errUpdateRole)
		}
	}

	// Only update connection details if password is changed. Record
	// LastPasswordChange here, once every step above has succeeded, so a
	// later failure in this function can't strand a password that was
	// changed in Postgres but never recorded or published.
	if pwchanged {
		now := metav1.Now()
		mg.Status.AtProvider.LastPasswordChange = &now
		return managed.ExternalUpdate{
			ConnectionDetails: c.db.GetConnectionDetails(meta.GetExternalName(mg), pw),
		}, nil
	}
	return managed.ExternalUpdate{}, nil
}

func (c *external) Delete(ctx context.Context, mg *namespacedv1alpha1.Role) (managed.ExternalDelete, error) {
	mg.SetConditions(xpv2.Deleting())
	err := c.db.Exec(ctx, xsql.Query{
		String: "DROP ROLE IF EXISTS " + pq.QuoteIdentifier(meta.GetExternalName(mg)),
	})
	return managed.ExternalDelete{}, errors.Wrap(err, errDropRole)
}

func upToDate(observed *namespacedv1alpha1.RoleParameters, desired *namespacedv1alpha1.RoleParameters) bool {
	if !cmp.Equal(observed.ConnectionLimit, desired.ConnectionLimit) {
		return false
	}
	if !cmp.Equal(observed.Privileges.SuperUser, desired.Privileges.SuperUser) {
		return false
	}
	if !cmp.Equal(observed.Privileges.Inherit, desired.Privileges.Inherit) {
		return false
	}
	if !cmp.Equal(observed.Privileges.CreateDb, desired.Privileges.CreateDb) {
		return false
	}
	if !cmp.Equal(observed.Privileges.CreateRole, desired.Privileges.CreateRole) {
		return false
	}
	if !cmp.Equal(observed.Privileges.Login, desired.Privileges.Login) {
		return false
	}
	if !cmp.Equal(observed.Privileges.Replication, desired.Privileges.Replication) {
		return false
	}
	if !cmp.Equal(observed.Privileges.BypassRls, desired.Privileges.BypassRls) {
		return false
	}
	if !cmp.Equal(observed.ConfigurationParameters, desired.ConfigurationParameters,
		cmpopts.SortSlices(func(o, d namespacedv1alpha1.RoleConfigurationParameter) bool { return o.Name < d.Name })) {
		return false
	}
	return true
}

func lateInit(observed *namespacedv1alpha1.RoleParameters, desired *namespacedv1alpha1.RoleParameters) bool {
	li := false

	if desired.Privileges.SuperUser == nil {
		desired.Privileges.SuperUser = observed.Privileges.SuperUser
		li = true
	}
	if desired.Privileges.Inherit == nil {
		desired.Privileges.Inherit = observed.Privileges.Inherit
		li = true
	}
	if desired.Privileges.CreateDb == nil {
		desired.Privileges.CreateDb = observed.Privileges.CreateDb
		li = true
	}
	if desired.Privileges.CreateRole == nil {
		desired.Privileges.CreateRole = observed.Privileges.CreateRole
		li = true
	}
	if desired.Privileges.Login == nil {
		desired.Privileges.Login = observed.Privileges.Login
		li = true
	}
	if desired.Privileges.Replication == nil {
		desired.Privileges.Replication = observed.Privileges.Replication
		li = true
	}
	if desired.Privileges.BypassRls == nil {
		desired.Privileges.BypassRls = observed.Privileges.BypassRls
		li = true
	}
	if desired.ConnectionLimit == nil {
		desired.ConnectionLimit = observed.ConnectionLimit
		li = true
	}

	return li
}

func (c *external) Disconnect(ctx context.Context) error {
	return nil
}

// passwordSecretRef returns the Secret referenced by the passwordSecretRef of
// a Role, and false if it references none.
func passwordSecretRef(o client.Object) (types.NamespacedName, bool) {
	cr, ok := o.(*namespacedv1alpha1.Role)
	if !ok || cr.Spec.ForProvider.PasswordSecretRef == nil {
		return types.NamespacedName{}, false
	}
	ref := cr.Spec.ForProvider.PasswordSecretRef
	return types.NamespacedName{Namespace: o.GetNamespace(), Name: ref.Name}, true
}

func azureEntraPostgreSQLPrincipalType(principalType namespacedv1alpha1.AzureEntraPrincipalType) string {
	switch principalType {
	case namespacedv1alpha1.AzureEntraPrincipalTypeUser:
		return "user"
	case namespacedv1alpha1.AzureEntraPrincipalTypeGroup:
		return "group"
	default:
		return "service"
	}
}

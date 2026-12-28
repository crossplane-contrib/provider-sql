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

package user

import (
	"context"
	"fmt"
	"strings"

	"github.com/pkg/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	xpcontroller "github.com/crossplane/crossplane-runtime/v2/pkg/controller"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/password"
	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/managed"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"

	namespacedv1alpha1 "github.com/crossplane-contrib/provider-sql/apis/namespaced/mssql/v1alpha1"
	"github.com/crossplane-contrib/provider-sql/pkg/clients/mssql"
	"github.com/crossplane-contrib/provider-sql/pkg/clients/xsql"
	"github.com/crossplane-contrib/provider-sql/pkg/controller/namespaced/mssql/provider"
	"github.com/crossplane-contrib/provider-sql/pkg/controller/setup"
)

const (
	errTrackPCUsage = "cannot track ProviderConfig usage"

	errSelectUser             = "cannot select user"
	errEntraPrincipalMismatch = "database user %s exists but is not mapped to Entra identifier %s with type %s"
	errSelectLogin            = "cannot select login %s"
	errCreateUser             = "cannot create user %s"
	errCreateLogin            = "cannot create login %s"
	errDropUser               = "error dropping user %s"
	errDropLogin              = "error dropping login %s"
	errCannotGetLogins        = "cannot get current logins"
	errCannotKillLoginSession = "error killing session %d for login %s"

	errUpdateUser              = "cannot update user"
	errGetPasswordSecretFailed = "cannot get password secret"
)

// SetupGated adds a controller that reconciles User managed resources,
// once its CRD is available.
func SetupGated(mgr ctrl.Manager, o xpcontroller.Options) error {
	return setup.SetupGated(mgr, o, Setup, namespacedv1alpha1.UserGroupVersionKind)
}

// Setup adds a controller that reconciles User managed resources.
func Setup(mgr ctrl.Manager, o xpcontroller.Options) error {
	t := resource.NewProviderConfigUsageTracker(mgr.GetClient(), &namespacedv1alpha1.ProviderConfigUsage{})
	return setup.Setup(mgr, o, setup.ControllerConfig{
		GVK:       namespacedv1alpha1.UserGroupVersionKind,
		Resource:  &namespacedv1alpha1.User{},
		List:      &namespacedv1alpha1.UserList{},
		SecretRef: passwordSecretRef,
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
	track     func(ctx context.Context, mg resource.ModernManaged) error
	newClient func(creds map[string][]byte, database string) xsql.DB
}

var _ managed.TypedExternalConnector[*namespacedv1alpha1.User] = &connector{}

func (c *connector) Connect(ctx context.Context, mg *namespacedv1alpha1.User) (managed.TypedExternalClient[*namespacedv1alpha1.User], error) {
	if err := c.track(ctx, mg); err != nil {
		return nil, errors.Wrap(err, errTrackPCUsage)
	}

	// ProviderConfigReference could theoretically be nil, but in practice the
	// DefaultProviderConfig initializer will set it before we get here.
	providerInfo, err := provider.GetProviderConfig(ctx, c.kube, mg)
	if err != nil {
		return nil, err
	}

	userDB := c.newClient(providerInfo.SecretData, ptr.Deref(mg.Spec.ForProvider.Database, ""))
	loginDB := userDB
	if mg.Spec.ForProvider.LoginDatabase != nil {
		loginDB = c.newClient(providerInfo.SecretData, ptr.Deref(mg.Spec.ForProvider.LoginDatabase, ""))
	}

	return &external{
		userDB:  userDB,
		loginDB: loginDB,
		kube:    c.kube,
	}, nil
}

type external struct {
	userDB  xsql.DB
	loginDB xsql.DB
	kube    client.Client
}

var _ managed.TypedExternalClient[*namespacedv1alpha1.User] = &external{}

func (c *external) Observe(ctx context.Context, mg *namespacedv1alpha1.User) (managed.ExternalObservation, error) {
	var name string
	if mg.Spec.ForProvider.AzureEntra != nil {
		identifier := azureEntraSQLIdentifier(mg.Spec.ForProvider.AzureEntra)
		var principalType string
		var objectID string
		err := c.userDB.Scan(ctx, xsql.Query{
			String:     "SELECT name, type, LOWER(CONVERT(varchar(36), CONVERT(uniqueidentifier, sid))) FROM sys.database_principals WHERE name = @p1",
			Parameters: []interface{}{meta.GetExternalName(mg)},
		}, &name, &principalType, &objectID)
		if xsql.IsNoRows(err) {
			return managed.ExternalObservation{ResourceExists: false}, nil
		}
		if err != nil {
			return managed.ExternalObservation{}, errors.Wrap(err, errSelectUser)
		}

		expectedType := azureEntraSQLPrincipalType(mg.Spec.ForProvider.AzureEntra.PrincipalType)
		if principalType != expectedType || !strings.EqualFold(objectID, identifier) {
			return managed.ExternalObservation{}, errors.Errorf(errEntraPrincipalMismatch, meta.GetExternalName(mg), identifier, expectedType)
		}

		mg.SetConditions(xpv2.Available())
		return managed.ExternalObservation{ResourceExists: true, ResourceUpToDate: true}, nil
	}

	query := "SELECT name FROM sys.database_principals WHERE type = 'S' AND name = @p1"
	err := c.userDB.Scan(ctx, xsql.Query{
		String: query, Parameters: []interface{}{
			meta.GetExternalName(mg),
		},
	}, &name)
	if xsql.IsNoRows(err) {
		return managed.ExternalObservation{ResourceExists: false}, nil
	}
	if err != nil {
		return managed.ExternalObservation{}, errors.Wrap(err, errSelectUser)
	}

	mg.SetConditions(xpv2.Available())

	_, pwdChanged, err := c.getPassword(ctx, mg)
	if err != nil {
		return managed.ExternalObservation{}, err
	}

	// Publish the username, the endpoint and the port on every observation,
	// so the connection secret follows the server when the ProviderConfig's
	// credentials change.
	return managed.ExternalObservation{
		ResourceExists:   true,
		ResourceUpToDate: !pwdChanged,
		// Observe doesn't know the password, so it passes an empty one and
		// WithoutEmptyValues leaves it out. The details are merged into the
		// connection secret, so an omitted key keeps its value if the secret
		// has one, such as the password published by Create or a password
		// change.
		ConnectionDetails: xsql.WithoutEmptyValues(c.userDB.GetConnectionDetails(meta.GetExternalName(mg), "")),
	}, nil
}

func (c *external) Create(ctx context.Context, mg *namespacedv1alpha1.User) (managed.ExternalCreation, error) {
	if mg.Spec.ForProvider.AzureEntra != nil {
		return c.createAzureEntraUser(ctx, mg)
	}
	return c.createSQLUser(ctx, mg)
}

func (c *external) createAzureEntraUser(ctx context.Context, mg *namespacedv1alpha1.User) (managed.ExternalCreation, error) {
	sid, err := mssql.AzureEntraSID(azureEntraSQLIdentifier(mg.Spec.ForProvider.AzureEntra))
	if err != nil {
		return managed.ExternalCreation{}, errors.Wrap(err, "invalid Entra object ID")
	}
	query := fmt.Sprintf(
		"CREATE USER %s WITH SID = %s, TYPE = %s",
		mssql.QuoteIdentifier(meta.GetExternalName(mg)),
		sid,
		azureEntraSQLPrincipalType(mg.Spec.ForProvider.AzureEntra.PrincipalType),
	)
	if err := c.userDB.Exec(ctx, xsql.Query{String: query}); err != nil {
		return managed.ExternalCreation{}, errors.Wrapf(err, errCreateUser, meta.GetExternalName(mg))
	}
	return managed.ExternalCreation{
		ConnectionDetails: c.userDB.GetConnectionDetails(meta.GetExternalName(mg), ""),
	}, nil
}

func (c *external) createSQLUser(ctx context.Context, mg *namespacedv1alpha1.User) (managed.ExternalCreation, error) {
	pw, _, err := c.getPassword(ctx, mg)
	if err != nil {
		return managed.ExternalCreation{}, err
	}
	if pw == "" {
		pw, err = password.Generate()
		if err != nil {
			return managed.ExternalCreation{}, err
		}
	}

	// Check if this should be a contained database user
	if mg.Spec.ForProvider.Contained != nil && *mg.Spec.ForProvider.Contained {
		// Create contained database user directly without LOGIN
		dbName := ptr.Deref(mg.Spec.ForProvider.Database, "")
		userQuery := fmt.Sprintf("USE %s; CREATE USER %s WITH PASSWORD = %s", mssql.QuoteIdentifier(dbName), mssql.QuoteIdentifier(meta.GetExternalName(mg)), mssql.QuoteValue(pw))
		if err := c.userDB.Exec(ctx, xsql.Query{
			String: userQuery,
		}); err != nil {
			return managed.ExternalCreation{}, errors.Wrapf(err, errCreateUser, meta.GetExternalName(mg))
		}
	} else {
		if err := c.createLoginAndUser(ctx, mg, pw); err != nil {
			return managed.ExternalCreation{}, err
		}
	}

	return managed.ExternalCreation{
		ConnectionDetails: c.userDB.GetConnectionDetails(meta.GetExternalName(mg), pw),
	}, nil
}

func (c *external) Update(ctx context.Context, mg *namespacedv1alpha1.User) (managed.ExternalUpdate, error) {
	if mg.Spec.ForProvider.AzureEntra != nil {
		return managed.ExternalUpdate{}, nil
	}

	pw, changed, err := c.getPassword(ctx, mg)
	if err != nil {
		return managed.ExternalUpdate{}, err
	}

	if changed {
		if mg.Spec.ForProvider.Contained != nil && *mg.Spec.ForProvider.Contained {
			// For contained users, use ALTER USER syntax with explicit USE statement
			dbName := ptr.Deref(mg.Spec.ForProvider.Database, "")
			query := fmt.Sprintf("USE %s; ALTER USER %s WITH PASSWORD = %s", mssql.QuoteIdentifier(dbName), mssql.QuoteIdentifier(meta.GetExternalName(mg)), mssql.QuoteValue(pw))
			if err := c.userDB.Exec(ctx, xsql.Query{
				String: query,
			}); err != nil {
				return managed.ExternalUpdate{}, errors.Wrap(err, errUpdateUser)
			}
		} else {
			// For traditional users, use ALTER LOGIN syntax
			query := fmt.Sprintf("ALTER LOGIN %s WITH PASSWORD=%s", mssql.QuoteIdentifier(meta.GetExternalName(mg)), mssql.QuoteValue(pw))
			if err := c.loginDB.Exec(ctx, xsql.Query{
				String: query,
			}); err != nil {
				return managed.ExternalUpdate{}, errors.Wrap(err, errUpdateUser)
			}
		}

		return managed.ExternalUpdate{
			ConnectionDetails: c.userDB.GetConnectionDetails(meta.GetExternalName(mg), pw),
		}, nil
	}
	return managed.ExternalUpdate{}, nil
}

func (c *external) Disconnect(ctx context.Context) error {
	return nil
}

// createLoginAndUser creates the traditional server-level LOGIN plus the
// database USER mapped to it. The LOGIN is a server-level object shared by all
// databases, so a single login can back USERs in multiple databases. It is
// only created when it does not already exist, so a second User for the same
// login (in a different database) does not fail with "server principal already
// exists" and retries after a partial failure are idempotent.
func (c *external) createLoginAndUser(ctx context.Context, mg *namespacedv1alpha1.User, pw string) error {
	exists, err := c.loginExists(ctx, meta.GetExternalName(mg))
	if err != nil {
		return errors.Wrapf(err, errSelectLogin, meta.GetExternalName(mg))
	}
	if !exists {
		loginQuery := fmt.Sprintf("CREATE LOGIN %s WITH PASSWORD=%s", mssql.QuoteIdentifier(meta.GetExternalName(mg)), mssql.QuoteValue(pw))
		if err := c.loginDB.Exec(ctx, xsql.Query{
			String: loginQuery,
		}); err != nil {
			return errors.Wrapf(err, errCreateLogin, meta.GetExternalName(mg))
		}
	}

	userQuery := fmt.Sprintf("CREATE USER %s FOR LOGIN %s", mssql.QuoteIdentifier(meta.GetExternalName(mg)), mssql.QuoteIdentifier(meta.GetExternalName(mg)))
	if err := c.userDB.Exec(ctx, xsql.Query{
		String: userQuery,
	}); err != nil {
		return errors.Wrapf(err, errCreateUser, meta.GetExternalName(mg))
	}
	return nil
}

// loginExists reports whether a server-level SQL login with the given name
// already exists, queried against loginDB (the login database, normally
// master). It lets Create and Delete treat the shared login idempotently.
func (c *external) loginExists(ctx context.Context, name string) (bool, error) {
	var got string
	err := c.loginDB.Scan(ctx, xsql.Query{
		String:     "SELECT name FROM sys.sql_logins WHERE name = @p1",
		Parameters: []interface{}{name},
	}, &got)
	if xsql.IsNoRows(err) {
		return false, nil
	}
	return err == nil, err
}

func (c *external) killLoginSessions(ctx context.Context, loginName string) error {
	query := fmt.Sprintf("SELECT session_id FROM sys.dm_exec_sessions WHERE login_name = %s", mssql.QuoteValue(loginName))
	rows, err := c.userDB.Query(ctx, xsql.Query{String: query})
	if err != nil {
		return errors.Wrap(err, errCannotGetLogins)
	}
	defer rows.Close() //nolint:errcheck

	for rows.Next() {
		var sessionID int
		if err := rows.Scan(&sessionID); err != nil {
			return errors.Wrap(err, errCannotGetLogins)
		}
		if err := c.userDB.Exec(ctx, xsql.Query{String: fmt.Sprintf("KILL %d", sessionID)}); err != nil {
			return errors.Wrapf(err, errCannotKillLoginSession, sessionID, loginName)
		}
	}
	return rows.Err()
}

func (c *external) Delete(ctx context.Context, mg *namespacedv1alpha1.User) (managed.ExternalDelete, error) {
	isContained := mg.Spec.ForProvider.AzureEntra != nil || mg.Spec.ForProvider.Contained != nil && *mg.Spec.ForProvider.Contained

	// Only kill sessions for traditional users with logins, not contained users
	if !isContained {
		if err := c.killLoginSessions(ctx, meta.GetExternalName(mg)); err != nil {
			return managed.ExternalDelete{}, err
		}
	}

	if err := c.userDB.Exec(ctx, xsql.Query{
		String: fmt.Sprintf("DROP USER IF EXISTS %s", mssql.QuoteIdentifier(meta.GetExternalName(mg))),
	}); err != nil {
		return managed.ExternalDelete{}, errors.Wrapf(err, errDropUser, meta.GetExternalName(mg))
	}

	// Only drop LOGIN if this is not a contained user, and only when it still
	// exists. A shared login may already have been dropped by a sibling User
	// (or orphaned on purpose), so guard the DROP to keep Delete idempotent.
	if !isContained {
		exists, err := c.loginExists(ctx, meta.GetExternalName(mg))
		if err != nil {
			return managed.ExternalDelete{}, errors.Wrapf(err, errSelectLogin, meta.GetExternalName(mg))
		}
		if exists {
			if err := c.loginDB.Exec(ctx, xsql.Query{
				String: fmt.Sprintf("DROP LOGIN %s", mssql.QuoteIdentifier(meta.GetExternalName(mg))),
			}); err != nil {
				return managed.ExternalDelete{}, errors.Wrapf(err, errDropLogin, meta.GetExternalName(mg))
			}
		}
	}

	return managed.ExternalDelete{}, nil
}

// passwordSecretRef returns the Secret referenced by the passwordSecretRef of
// a User, and false if it references none.
func passwordSecretRef(o client.Object) (types.NamespacedName, bool) {
	cr, ok := o.(*namespacedv1alpha1.User)
	if !ok || cr.Spec.ForProvider.PasswordSecretRef == nil {
		return types.NamespacedName{}, false
	}
	ref := cr.Spec.ForProvider.PasswordSecretRef
	return types.NamespacedName{Namespace: o.GetNamespace(), Name: ref.Name}, true
}

func azureEntraSQLPrincipalType(principalType namespacedv1alpha1.AzureEntraPrincipalType) string {
	if principalType == namespacedv1alpha1.AzureEntraPrincipalTypeGroup {
		return "X"
	}
	return "E"
}

func azureEntraSQLIdentifier(principal *namespacedv1alpha1.AzureEntraPrincipal) string {
	if principal.PrincipalType == namespacedv1alpha1.AzureEntraPrincipalTypeServicePrincipal && principal.ClientID != nil {
		return *principal.ClientID
	}
	if principal.ObjectID != nil {
		return *principal.ObjectID
	}
	return ""
}

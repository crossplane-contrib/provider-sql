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

	"github.com/pkg/errors"
	corev1 "k8s.io/api/core/v1"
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

	"github.com/crossplane-contrib/provider-sql/apis/cluster/mssql/v1alpha1"
	"github.com/crossplane-contrib/provider-sql/pkg/clients/mssql"
	"github.com/crossplane-contrib/provider-sql/pkg/clients/pool"
	"github.com/crossplane-contrib/provider-sql/pkg/clients/xsql"
	"github.com/crossplane-contrib/provider-sql/pkg/controller/setup"
)

const (
	errTrackPCUsage = "cannot track ProviderConfig usage"
	errGetPC        = "cannot get ProviderConfig"
	errNoSecretRef  = "ProviderConfig does not reference a credentials Secret"
	errGetSecret    = "cannot get credentials Secret"

	errSelectUser             = "cannot select user"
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
	return setup.SetupGated(mgr, o, Setup, v1alpha1.UserGroupVersionKind)
}

// Setup adds a controller that reconciles User managed resources.
func Setup(mgr ctrl.Manager, o xpcontroller.Options) error {
	t := resource.NewLegacyProviderConfigUsageTracker(mgr.GetClient(), &v1alpha1.ProviderConfigUsage{})
	return setup.Setup(mgr, o, setup.ControllerConfig{
		GVK:       v1alpha1.UserGroupVersionKind,
		Resource:  &v1alpha1.User{},
		List:      &v1alpha1.UserList{},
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
	track     func(ctx context.Context, mg resource.LegacyManaged) error
	newClient func(creds map[string][]byte, database string, poolCfg pool.Config) xsql.DB
}

var _ managed.TypedExternalConnector[*v1alpha1.User] = &connector{}

func (c *connector) Connect(ctx context.Context, mg *v1alpha1.User) (managed.TypedExternalClient[*v1alpha1.User], error) {
	if err := c.track(ctx, mg); err != nil {
		return nil, errors.Wrap(err, errTrackPCUsage)
	}

	// ProviderConfigReference could theoretically be nil, but in practice the
	// DefaultProviderConfig initializer will set it before we get here.
	pc := &v1alpha1.ProviderConfig{}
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
	poolCfg := pc.Spec.ConnectionPool.ToPoolConfig()
	database := ptr.Deref(mg.Spec.ForProvider.Database, "")
	userDB := c.newClient(secretData, database, poolCfg.ForDatabase(database, ""))
	loginDB := userDB
	if mg.Spec.ForProvider.LoginDatabase != nil {
		loginDatabase := *mg.Spec.ForProvider.LoginDatabase
		loginDB = c.newClient(secretData, loginDatabase, poolCfg.ForDatabase(loginDatabase, ""))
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

var _ managed.TypedExternalClient[*v1alpha1.User] = &external{}

func (c *external) Observe(ctx context.Context, mg *v1alpha1.User) (managed.ExternalObservation, error) {
	var name string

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

func (c *external) Create(ctx context.Context, mg *v1alpha1.User) (managed.ExternalCreation, error) {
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
		userQuery := fmt.Sprintf("CREATE USER %s WITH PASSWORD=%s", mssql.QuoteIdentifier(meta.GetExternalName(mg)), mssql.QuoteValue(pw))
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

func (c *external) Update(ctx context.Context, mg *v1alpha1.User) (managed.ExternalUpdate, error) {
	pw, changed, err := c.getPassword(ctx, mg)
	if err != nil {
		return managed.ExternalUpdate{}, err
	}

	if changed {
		if mg.Spec.ForProvider.Contained != nil && *mg.Spec.ForProvider.Contained {
			// For contained users, use ALTER USER syntax
			query := fmt.Sprintf("ALTER USER %s WITH PASSWORD=%s", mssql.QuoteIdentifier(meta.GetExternalName(mg)), mssql.QuoteValue(pw))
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
func (c *external) createLoginAndUser(ctx context.Context, mg *v1alpha1.User, pw string) error {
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

	var sessionIDs []int
	for rows.Next() {
		var sessionID int
		if err := rows.Scan(&sessionID); err != nil {
			return errors.Wrap(err, errCannotGetLogins)
		}
		sessionIDs = append(sessionIDs, sessionID)
	}
	if err := rows.Err(); err != nil {
		return errors.Wrap(err, errCannotGetLogins)
	}
	// Free the connection first: KILL needs one from the same bounded pool.
	if err := rows.Close(); err != nil {
		return errors.Wrap(err, errCannotGetLogins)
	}

	for _, sessionID := range sessionIDs {
		if err := c.userDB.Exec(ctx, xsql.Query{String: fmt.Sprintf("KILL %d", sessionID)}); err != nil {
			return errors.Wrapf(err, errCannotKillLoginSession, sessionID, loginName)
		}
	}
	return nil
}

func (c *external) Delete(ctx context.Context, mg *v1alpha1.User) (managed.ExternalDelete, error) {
	isContained := mg.Spec.ForProvider.Contained != nil && *mg.Spec.ForProvider.Contained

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
	cr, ok := o.(*v1alpha1.User)
	if !ok || cr.Spec.ForProvider.PasswordSecretRef == nil {
		return types.NamespacedName{}, false
	}
	ref := cr.Spec.ForProvider.PasswordSecretRef
	return types.NamespacedName{Namespace: ref.Namespace, Name: ref.Name}, true
}

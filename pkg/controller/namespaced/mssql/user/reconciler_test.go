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
	"database/sql"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/crossplane-contrib/provider-sql/apis/namespaced/mssql/v1alpha1"
	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"github.com/pkg/errors"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/managed"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	"github.com/crossplane/crossplane-runtime/v2/pkg/test"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"

	"github.com/crossplane-contrib/provider-sql/pkg/clients/xsql"
	provErrors "github.com/crossplane-contrib/provider-sql/pkg/controller/namespaced/errors"
)

type mockDB struct {
	database             string
	MockExec             func(ctx context.Context, q xsql.Query) error
	MockExecTx           func(ctx context.Context, ql []xsql.Query) error
	MockScan             func(ctx context.Context, q xsql.Query, dest ...interface{}) error
	MockQuery            func(ctx context.Context, q xsql.Query) (*sql.Rows, error)
	MockGetServerVersion func(ctx context.Context) (int, error)
}

func (m mockDB) Exec(ctx context.Context, q xsql.Query) error {
	return m.MockExec(ctx, q)
}
func (m mockDB) ExecTx(ctx context.Context, ql []xsql.Query) error {
	return m.MockExecTx(ctx, ql)
}
func (m mockDB) Scan(ctx context.Context, q xsql.Query, dest ...interface{}) error {
	return m.MockScan(ctx, q, dest...)
}
func (m mockDB) Query(ctx context.Context, q xsql.Query) (*sql.Rows, error) {
	return m.MockQuery(ctx, q)
}
func (m mockDB) GetConnectionDetails(username, password string) managed.ConnectionDetails {
	return managed.ConnectionDetails{
		xpv2.CredentialsSecretUserKey:     []byte(username),
		xpv2.CredentialsSecretPasswordKey: []byte(password),
		xpv2.CredentialsSecretEndpointKey: []byte("localhost"),
		xpv2.CredentialsSecretPortKey:     []byte("3306"),
	}
}
func (m mockDB) GetServerVersion(ctx context.Context) (int, error) {
	if m.MockGetServerVersion == nil {
		return 0, nil
	}
	return m.MockGetServerVersion(ctx)
}

func mockRowsToSQLRows(mockRows *sqlmock.Rows) *sql.Rows {
	db, mock, _ := sqlmock.New()
	mock.ExpectQuery("select").WillReturnRows(mockRows)
	rows, err := db.Query("select")
	if err != nil {
		println("%v", err)
		return nil
	}
	return rows
}

func TestConnect(t *testing.T) {
	errBoom := errors.New("boom")

	type fields struct {
		kube  client.Client
		track func(context.Context, resource.ModernManaged) error
		newDB func(creds map[string][]byte, database string) xsql.DB
	}

	type args struct {
		ctx context.Context
		mg  *v1alpha1.User
	}

	type want struct {
		sameClient *bool
		err        error
	}

	cases := map[string]struct {
		reason string
		fields fields
		args   args
		want   want
	}{
		"ErrTrackProviderConfigUsage": {
			reason: "An error should be returned if we can't track our ProviderConfig usage",
			fields: fields{
				track: func(ctx context.Context, mg resource.ModernManaged) error { return errBoom },
			},
			args: args{
				mg: &v1alpha1.User{},
			},
			want: want{
				err: errors.Wrap(errBoom, errTrackPCUsage),
			},
		},
		"ErrInvalidProviderConfigKind": {
			reason: "An error should be returned if our ProviderConfigReference kind is invalid",
			fields: fields{
				track: func(ctx context.Context, mg resource.ModernManaged) error { return nil },
			},
			args: args{
				mg: &v1alpha1.User{
					Spec: v1alpha1.UserSpec{
						ManagedResourceSpec: xpv2.ManagedResourceSpec{
							ProviderConfigReference: &xpv2.ProviderConfigReference{Kind: "InvalidKind"},
						},
					},
				},
			},
			want: want{
				err: provErrors.InvalidProviderConfigKindError("InvalidKind"),
			},
		},
		"ErrGetProviderConfig": {
			reason: "An error should be returned if we can't get our ProviderConfig",
			fields: fields{
				kube: &test.MockClient{
					MockGet: test.NewMockGetFn(errBoom),
				},
				track: func(ctx context.Context, mg resource.ModernManaged) error { return nil },
			},
			args: args{
				mg: &v1alpha1.User{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: "default",
					},
					Spec: v1alpha1.UserSpec{
						ManagedResourceSpec: xpv2.ManagedResourceSpec{
							ProviderConfigReference: &xpv2.ProviderConfigReference{
								Kind: v1alpha1.ProviderConfigKind,
								Name: "example",
							},
						},
					},
				},
			},
			want: want{
				err: provErrors.GetProviderConfigError(errBoom),
			},
		},
		"ErrGetClusterProviderConfig": {
			reason: "An error should be returned if we can't get our ClusterProviderConfig",
			fields: fields{
				kube: &test.MockClient{
					MockGet: test.NewMockGetFn(errBoom),
				},
				track: func(ctx context.Context, mg resource.ModernManaged) error { return nil },
			},
			args: args{
				mg: &v1alpha1.User{
					Spec: v1alpha1.UserSpec{
						ManagedResourceSpec: xpv2.ManagedResourceSpec{
							ProviderConfigReference: &xpv2.ProviderConfigReference{
								Kind: v1alpha1.ClusterProviderConfigKind,
								Name: "example",
							},
						},
					},
				},
			},
			want: want{
				err: provErrors.GetClusterProviderConfigError(errBoom),
			},
		},
		"ErrMissingConnectionSecret": {
			reason: "An error should be returned if our ProviderConfig doesn't specify a connection secret",
			fields: fields{
				kube: &test.MockClient{
					// We call get to populate the User struct, then again
					// to populate the (empty) ProviderConfig struct, resulting
					// in a ProviderConfig with a nil connection secret.
					MockGet: test.NewMockGetFn(nil),
				},
				track: func(ctx context.Context, mg resource.ModernManaged) error { return nil },
			},
			args: args{
				mg: &v1alpha1.User{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: "default",
					},
					Spec: v1alpha1.UserSpec{
						ManagedResourceSpec: xpv2.ManagedResourceSpec{
							ProviderConfigReference: &xpv2.ProviderConfigReference{
								Kind: v1alpha1.ProviderConfigKind,
								Name: "example",
							},
						},
					},
				},
			},
			want: want{
				err: provErrors.MissingSecretRefError(),
			},
		},
		"ErrGetConnectionSecret": {
			reason: "An error should be returned if we can't get our ProviderConfig's connection secret",
			fields: fields{
				kube: &test.MockClient{
					MockGet: test.NewMockGetFn(nil, func(obj client.Object) error {
						switch o := obj.(type) {
						case *v1alpha1.ProviderConfig:
							o.Spec.Credentials.ConnectionSecretRef = xpv2.LocalSecretReference{Name: "example"}
						case *corev1.Secret:
							return errBoom
						}
						return nil
					}),
				},
				track: func(ctx context.Context, mg resource.ModernManaged) error { return nil },
			},
			args: args{
				mg: &v1alpha1.User{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: "default",
					},
					Spec: v1alpha1.UserSpec{
						ManagedResourceSpec: xpv2.ManagedResourceSpec{
							ProviderConfigReference: &xpv2.ProviderConfigReference{
								Kind: v1alpha1.ProviderConfigKind,
								Name: "example",
							},
						},
					},
				},
			},
			want: want{
				err: provErrors.GetSecretError(errBoom),
			},
		},
		"Success": {
			reason: "With NO login database defined, the clients should be the same",
			fields: fields{
				kube: &test.MockClient{
					MockGet: test.NewMockGetFn(nil, func(obj client.Object) error {
						switch o := obj.(type) {
						case *v1alpha1.ProviderConfig:
							o.Spec.Credentials.ConnectionSecretRef = xpv2.LocalSecretReference{Name: "example"}
						case *corev1.Secret:
							secret := corev1.Secret{
								Data: map[string][]byte{},
							}
							secret.DeepCopyInto(obj.(*corev1.Secret))
						}
						return nil
					}),
				},
				track: func(ctx context.Context, mg resource.ModernManaged) error { return nil },
				newDB: func(creds map[string][]byte, database string) xsql.DB { return mockDB{database: database} },
			},
			args: args{
				mg: &v1alpha1.User{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: "default",
					},
					Spec: v1alpha1.UserSpec{
						ManagedResourceSpec: xpv2.ManagedResourceSpec{
							ProviderConfigReference: &xpv2.ProviderConfigReference{
								Kind: v1alpha1.ProviderConfigKind,
								Name: "example",
							},
						},
						ForProvider: v1alpha1.UserParameters{
							Database: ptr.To("success-database"),
						},
					},
				},
			},
			want: want{
				err:        nil,
				sameClient: ptr.To(true),
			},
		},
		"SuccessLoginDB": {
			reason: "With the login database defined, the clients should differ",
			fields: fields{
				kube: &test.MockClient{
					MockGet: test.NewMockGetFn(nil, func(obj client.Object) error {
						switch o := obj.(type) {
						case *v1alpha1.ProviderConfig:
							o.Spec.Credentials.ConnectionSecretRef = xpv2.LocalSecretReference{Name: "example"}
						case *corev1.Secret:
							secret := corev1.Secret{
								Data: map[string][]byte{},
							}
							secret.DeepCopyInto(obj.(*corev1.Secret))
						}
						return nil
					}),
				},
				track: func(ctx context.Context, mg resource.ModernManaged) error { return nil },
				newDB: func(creds map[string][]byte, database string) xsql.DB { return mockDB{database: database} },
			},
			args: args{
				mg: &v1alpha1.User{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: "default",
					},
					Spec: v1alpha1.UserSpec{
						ManagedResourceSpec: xpv2.ManagedResourceSpec{
							ProviderConfigReference: &xpv2.ProviderConfigReference{
								Kind: v1alpha1.ProviderConfigKind,
								Name: "example",
							},
						},
						ForProvider: v1alpha1.UserParameters{
							Database:      ptr.To("success-database"),
							LoginDatabase: ptr.To("success-login-database"),
						},
					},
				},
			},
			want: want{
				err:        nil,
				sameClient: ptr.To(false),
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			e := &connector{kube: tc.fields.kube, track: tc.fields.track, newClient: tc.fields.newDB}
			ec, err := e.Connect(tc.args.ctx, tc.args.mg)
			if diff := cmp.Diff(tc.want.err, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\ne.Connect(...): -want error, +got error:\n%s\n", tc.reason, diff)
			}
			if tc.want.sameClient != nil {
				ext := ec.(*external)
				db1 := ext.userDB.(mockDB).database
				db2 := ext.loginDB.(mockDB).database
				if *tc.want.sameClient && db1 != db2 {
					t.Errorf("\n%s\ne.Connect(...): want clients to be on the same database\n%s / %s\n",
						tc.reason, db1, db2)
				} else if !*tc.want.sameClient && db1 == db2 {
					t.Errorf("\n%s\ne.Connect(...): want clients NOT to be the same instance\n%s\n",
						tc.reason, db1)
				}
			}
		})
	}
}

func TestObserve(t *testing.T) {
	errBoom := errors.New("boom")

	// Observe publishes the server's details from mockDB, and never the
	// password. Without an external name the username is empty, so it is
	// left out.
	serverConnectionDetails := managed.ConnectionDetails{
		xpv2.CredentialsSecretEndpointKey: []byte("localhost"),
		xpv2.CredentialsSecretPortKey:     []byte("3306"),
	}

	type fields struct {
		db   xsql.DB
		kube client.Client
	}

	type args struct {
		ctx context.Context
		mg  *v1alpha1.User
	}

	type want struct {
		o   managed.ExternalObservation
		err error
	}

	cases := map[string]struct {
		reason string
		fields fields
		args   args
		want   want
	}{
		"ErrNoUser": {
			reason: "We should return ResourceExists: false when no user is found",
			fields: fields{
				db: mockDB{
					MockScan: func(ctx context.Context, q xsql.Query, dest ...interface{}) error { return sql.ErrNoRows },
				},
			},
			args: args{
				mg: &v1alpha1.User{},
			},
			want: want{
				o: managed.ExternalObservation{ResourceExists: false},
			},
		},
		"ErrSelectUser": {
			reason: "We should return any errors encountered while trying to select the user",
			fields: fields{
				db: mockDB{
					MockScan: func(ctx context.Context, q xsql.Query, dest ...interface{}) error { return errBoom },
				},
			},
			args: args{
				mg: &v1alpha1.User{},
			},
			want: want{
				err: errors.Wrap(errBoom, errSelectUser),
			},
		},
		"Success": {
			reason: "We should return no error if we can successfully select our user, and publish its username and the server's endpoint and port",
			fields: fields{
				db: mockDB{
					MockScan: func(ctx context.Context, q xsql.Query, dest ...interface{}) error { return nil },
				},
			},
			args: args{
				mg: &v1alpha1.User{
					ObjectMeta: metav1.ObjectMeta{
						Annotations: map[string]string{
							meta.AnnotationKeyExternalName: "example",
						},
					},
				},
			},
			want: want{
				o: managed.ExternalObservation{
					ResourceExists:          true,
					ResourceUpToDate:        true,
					ResourceLateInitialized: false,
					ConnectionDetails: managed.ConnectionDetails{
						xpv2.CredentialsSecretUserKey:     []byte("example"),
						xpv2.CredentialsSecretEndpointKey: []byte("localhost"),
						xpv2.CredentialsSecretPortKey:     []byte("3306"),
					},
				},
				err: nil,
			},
		},
		"PasswordChanged": {
			reason: "We should return ResourceUpToDate=false if the password changed",
			fields: fields{
				db: mockDB{
					MockScan: func(ctx context.Context, q xsql.Query, dest ...interface{}) error { return nil },
				},
				kube: &test.MockClient{
					MockGet: func(_ context.Context, key client.ObjectKey, obj client.Object) error {
						secret := corev1.Secret{
							Data: map[string][]byte{},
						}
						secret.Data[xpv2.CredentialsSecretPasswordKey] = []byte(key.Name)
						secret.DeepCopyInto(obj.(*corev1.Secret))
						return nil
					},
				},
			},
			args: args{
				mg: &v1alpha1.User{
					Spec: v1alpha1.UserSpec{
						ForProvider: v1alpha1.UserParameters{
							PasswordSecretRef: &xpv2.LocalSecretKeySelector{
								LocalSecretReference: xpv2.LocalSecretReference{
									Name: "example",
								},
								Key: "password",
							},
						},
						ManagedResourceSpec: xpv2.ManagedResourceSpec{
							WriteConnectionSecretToReference: &xpv2.LocalSecretReference{
								Name: "connection-secret",
							},
						},
					},
				},
			},
			want: want{
				o: managed.ExternalObservation{
					ResourceExists:    true,
					ResourceUpToDate:  false,
					ConnectionDetails: serverConnectionDetails,
				},
				err: nil,
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			e := external{
				userDB:  tc.fields.db,
				loginDB: tc.fields.db,
				kube:    tc.fields.kube,
			}
			got, err := e.Observe(tc.args.ctx, tc.args.mg)
			if diff := cmp.Diff(tc.want.err, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\ne.Observe(...): -want error, +got error:\n%s\n", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.o, got); diff != "" {
				t.Errorf("\n%s\ne.Observe(...): -want, +got:\n%s\n", tc.reason, diff)
			}
		})
	}
}

func TestCreate(t *testing.T) {
	errBoom := errors.New("boom")

	type fields struct {
		db   xsql.DB
		kube client.Client
	}

	type args struct {
		ctx context.Context
		mg  *v1alpha1.User
	}

	type want struct {
		c   managed.ExternalCreation
		err error
	}

	cases := map[string]struct {
		reason    string
		comparePw bool
		fields    fields
		args      args
		want      want
	}{
		"ErrExec": {
			reason: "Any errors encountered while creating the user should be returned",
			fields: fields{
				db: &mockDB{
					MockScan: func(ctx context.Context, q xsql.Query, dest ...interface{}) error { return sql.ErrNoRows },
					MockExec: func(ctx context.Context, q xsql.Query) error { return errBoom },
				},
			},
			args: args{
				mg: &v1alpha1.User{},
			},
			want: want{
				err: errors.Wrapf(errBoom, errCreateLogin, ""),
			},
		},
		"SelectLoginError": {
			reason: "Errors selecting the existing login should be returned",
			fields: fields{
				db: &mockDB{
					MockScan: func(ctx context.Context, q xsql.Query, dest ...interface{}) error { return errBoom },
					MockExec: func(ctx context.Context, q xsql.Query) error { return nil },
				},
			},
			args: args{
				mg: &v1alpha1.User{},
			},
			want: want{
				err: errors.Wrapf(errBoom, errSelectLogin, ""),
			},
		},
		"Success": {
			reason: "No error should be returned when we successfully create a user",
			fields: fields{
				db: &mockDB{
					MockScan: func(ctx context.Context, q xsql.Query, dest ...interface{}) error { return sql.ErrNoRows },
					MockExec: func(ctx context.Context, q xsql.Query) error { return nil },
				},
			},
			args: args{
				mg: &v1alpha1.User{
					ObjectMeta: metav1.ObjectMeta{
						Annotations: map[string]string{
							meta.AnnotationKeyExternalName: "example",
						},
					},
				},
			},
			want: want{
				err: nil,
				c: managed.ExternalCreation{
					ConnectionDetails: managed.ConnectionDetails{
						xpv2.CredentialsSecretUserKey:     []byte("example"),
						xpv2.CredentialsSecretPasswordKey: []byte(""),
						xpv2.CredentialsSecretEndpointKey: []byte("localhost"),
						xpv2.CredentialsSecretPortKey:     []byte("3306"),
					},
				},
			},
		},
		"LoginExists": {
			reason: "When the login already exists we should skip CREATE LOGIN and only run CREATE USER FOR LOGIN",
			fields: fields{
				db: &mockDB{
					// Login already exists: Scan returns no error.
					MockScan: func(ctx context.Context, q xsql.Query, dest ...interface{}) error { return nil },
					MockExec: func(ctx context.Context, q xsql.Query) error {
						// Fail if CREATE LOGIN is attempted for an existing login.
						if strings.HasPrefix(q.String, "CREATE LOGIN") {
							return errBoom
						}
						return nil
					},
				},
			},
			args: args{
				mg: &v1alpha1.User{
					ObjectMeta: metav1.ObjectMeta{
						Annotations: map[string]string{
							meta.AnnotationKeyExternalName: "example",
						},
					},
				},
			},
			want: want{
				err: nil,
				c: managed.ExternalCreation{
					ConnectionDetails: managed.ConnectionDetails{
						xpv2.CredentialsSecretUserKey:     []byte("example"),
						xpv2.CredentialsSecretPasswordKey: []byte(""),
						xpv2.CredentialsSecretEndpointKey: []byte("localhost"),
						xpv2.CredentialsSecretPortKey:     []byte("3306"),
					},
				},
			},
		},
		"UserWithPasswordRef": {
			reason:    "The password must be read from the secret",
			comparePw: true,
			fields: fields{
				db: &mockDB{
					MockScan: func(ctx context.Context, q xsql.Query, dest ...interface{}) error { return sql.ErrNoRows },
					MockExec: func(ctx context.Context, q xsql.Query) error { return nil },
				},
				kube: &test.MockClient{
					MockGet: func(_ context.Context, key client.ObjectKey, obj client.Object) error {
						switch key.Name {
						case "example":
							secret := corev1.Secret{
								Data: map[string][]byte{},
							}
							secret.Data["password-custom"] = []byte("test1234")
							secret.DeepCopyInto(obj.(*corev1.Secret))
							return nil
						default:
							return nil
						}
					},
				},
			},
			args: args{
				mg: &v1alpha1.User{
					ObjectMeta: metav1.ObjectMeta{
						Annotations: map[string]string{
							meta.AnnotationKeyExternalName: "example",
						},
					},
					Spec: v1alpha1.UserSpec{
						ForProvider: v1alpha1.UserParameters{
							PasswordSecretRef: &xpv2.LocalSecretKeySelector{
								LocalSecretReference: xpv2.LocalSecretReference{
									Name: "example",
								},
								Key: "password-custom",
							},
						},
					},
				},
			},
			want: want{
				err: nil,
				c: managed.ExternalCreation{
					ConnectionDetails: managed.ConnectionDetails{
						xpv2.CredentialsSecretUserKey:     []byte("example"),
						xpv2.CredentialsSecretPasswordKey: []byte("test1234"),
						xpv2.CredentialsSecretEndpointKey: []byte("localhost"),
						xpv2.CredentialsSecretPortKey:     []byte("3306"),
					},
				},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			e := external{
				userDB:  tc.fields.db,
				loginDB: tc.fields.db,
				kube:    tc.fields.kube,
			}
			got, err := e.Create(tc.args.ctx, tc.args.mg)
			if diff := cmp.Diff(tc.want.err, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\ne.Create(...): -want error, +got error:\n%s\n", tc.reason, diff)
			}
			var opts []cmp.Option
			if !tc.comparePw {
				opts = append(opts, cmpopts.IgnoreMapEntries(func(key string, _ []byte) bool { return key == "password" }))
			}
			if diff := cmp.Diff(tc.want.c, got, opts...); diff != "" {
				t.Errorf("\n%s\ne.Create(...): -want, +got:\n%s\n", tc.reason, diff)
			}
		})
	}
}

func TestUpdate(t *testing.T) {
	errBoom := errors.New("boom")

	type fields struct {
		db xsql.DB
	}

	type args struct {
		ctx  context.Context
		mg   *v1alpha1.User
		kube client.Client
	}

	type want struct {
		c   managed.ExternalUpdate
		err error
	}

	cases := map[string]struct {
		reason string
		fields fields
		args   args
		want   want
	}{
		"ErrExec": {
			reason: "Any errors encountered while updating the user should be returned",
			fields: fields{
				db: &mockDB{
					MockExec: func(ctx context.Context, q xsql.Query) error { return errBoom },
				},
			},
			args: args{
				mg: &v1alpha1.User{
					Spec: v1alpha1.UserSpec{
						ForProvider: v1alpha1.UserParameters{
							PasswordSecretRef: &xpv2.LocalSecretKeySelector{
								LocalSecretReference: xpv2.LocalSecretReference{
									Name: "connection-secret",
								},
								Key: xpv2.CredentialsSecretPasswordKey,
							},
						},
						ManagedResourceSpec: xpv2.ManagedResourceSpec{
							WriteConnectionSecretToReference: &xpv2.LocalSecretReference{
								Name: "password-secret",
							},
						},
					},
				},
				kube: &test.MockClient{
					MockGet: func(_ context.Context, key client.ObjectKey, obj client.Object) error {
						secret := corev1.Secret{
							Data: map[string][]byte{},
						}
						secret.Data[xpv2.CredentialsSecretPasswordKey] = []byte(key.Name)
						secret.DeepCopyInto(obj.(*corev1.Secret))
						return nil
					},
				},
			},
			want: want{
				err: errors.Wrap(errBoom, errUpdateUser),
			},
		},
		"Success": {
			reason: "No error should be returned when we don't have to update a user",
			fields: fields{
				db: &mockDB{
					MockExec: func(ctx context.Context, q xsql.Query) error { return nil },
				},
			},
			args: args{
				mg: &v1alpha1.User{
					ObjectMeta: metav1.ObjectMeta{
						Annotations: map[string]string{
							meta.AnnotationKeyExternalName: "example",
						},
					},
				},
			},
			want: want{
				err: nil,
				c:   managed.ExternalUpdate{},
			},
		},
		"SamePassword": {
			reason: "No DB query should be executed if the password didn't change",
			fields: fields{
				db: &mockDB{},
			},
			args: args{
				mg: &v1alpha1.User{
					Spec: v1alpha1.UserSpec{
						ForProvider: v1alpha1.UserParameters{
							PasswordSecretRef: &xpv2.LocalSecretKeySelector{
								LocalSecretReference: xpv2.LocalSecretReference{
									Name: "connection-secret",
								},
								Key: xpv2.CredentialsSecretPasswordKey,
							},
						},
						ManagedResourceSpec: xpv2.ManagedResourceSpec{
							WriteConnectionSecretToReference: &xpv2.LocalSecretReference{
								Name: "connection-secret",
							},
						},
					},
				},
				kube: &test.MockClient{
					MockGet: func(_ context.Context, key client.ObjectKey, obj client.Object) error {
						secret := corev1.Secret{
							Data: map[string][]byte{},
						}
						secret.Data[xpv2.CredentialsSecretPasswordKey] = []byte("samesame")
						secret.DeepCopyInto(obj.(*corev1.Secret))
						return nil
					},
				},
			},
			want: want{},
		},
		"UpdatePassword": {
			reason: "The password must be updated",
			fields: fields{
				db: &mockDB{
					MockExec: func(ctx context.Context, q xsql.Query) error { return nil },
				},
			},
			args: args{
				mg: &v1alpha1.User{
					ObjectMeta: metav1.ObjectMeta{
						Annotations: map[string]string{
							meta.AnnotationKeyExternalName: "example",
						},
					},
					Spec: v1alpha1.UserSpec{
						ForProvider: v1alpha1.UserParameters{
							PasswordSecretRef: &xpv2.LocalSecretKeySelector{
								LocalSecretReference: xpv2.LocalSecretReference{
									Name: "example",
								},
								Key: "password-custom",
							},
						},
						ManagedResourceSpec: xpv2.ManagedResourceSpec{
							WriteConnectionSecretToReference: &xpv2.LocalSecretReference{
								Name: "connection-secret",
							},
						},
					},
				},
				kube: &test.MockClient{
					MockGet: func(_ context.Context, key client.ObjectKey, obj client.Object) error {
						switch key.Name {
						case "example":
							secret := corev1.Secret{
								Data: map[string][]byte{},
							}
							secret.Data["password-custom"] = []byte("newpassword")
							secret.DeepCopyInto(obj.(*corev1.Secret))
							return nil
						case "connection-secret":
							secret := corev1.Secret{
								Data: map[string][]byte{},
							}
							secret.Data[xpv2.CredentialsSecretPasswordKey] = []byte("oldpassword")
							secret.DeepCopyInto(obj.(*corev1.Secret))
							return nil
						default:
							return nil
						}
					},
				},
			},
			want: want{
				err: nil,
				c: managed.ExternalUpdate{
					ConnectionDetails: managed.ConnectionDetails{
						xpv2.CredentialsSecretUserKey:     []byte("example"),
						xpv2.CredentialsSecretPasswordKey: []byte("newpassword"),
						xpv2.CredentialsSecretEndpointKey: []byte("localhost"),
						xpv2.CredentialsSecretPortKey:     []byte("3306"),
					},
				},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			e := external{
				userDB:  tc.fields.db,
				loginDB: tc.fields.db,
				kube:    tc.args.kube,
			}
			got, err := e.Update(tc.args.ctx, tc.args.mg)
			if diff := cmp.Diff(tc.want.err, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\ne.Create(...): -want error, +got error:\n%s\n", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.c, got, cmpopts.IgnoreMapEntries(func(key string, _ []byte) bool { return key == "password" })); diff != "" {
				t.Errorf("\n%s\ne.Create(...): -want, +got:\n%s\n", tc.reason, diff)
			}
		})
	}
}

func TestDelete(t *testing.T) {
	errBoom := errors.New("boom")

	type fields struct {
		userDB  xsql.DB
		loginDB xsql.DB
	}

	type args struct {
		ctx context.Context
		mg  *v1alpha1.User
	}

	cases := map[string]struct {
		reason string
		fields fields
		args   args
		want   error
	}{
		"ErrDropDB": {
			reason: "Errors dropping a user should be returned",
			fields: fields{
				userDB: &mockDB{
					MockQuery: func(ctx context.Context, q xsql.Query) (*sql.Rows, error) {
						return mockRowsToSQLRows(sqlmock.NewRows([]string{})), nil
					},
					MockExec: func(ctx context.Context, q xsql.Query) error {
						return errBoom
					},
				},
				loginDB: &mockDB{},
			},
			args: args{
				mg: &v1alpha1.User{},
			},
			want: errors.Wrapf(errBoom, errDropUser, ""),
		},
		"SuccessLoginPresent": {
			reason: "When the login still exists we should drop the user and the login",
			fields: fields{
				userDB: &mockDB{
					MockQuery: func(ctx context.Context, q xsql.Query) (*sql.Rows, error) {
						return mockRowsToSQLRows(sqlmock.NewRows([]string{})), nil
					},
					MockExec: func(ctx context.Context, q xsql.Query) error {
						return nil
					},
				},
				loginDB: &mockDB{
					// Login present: Scan returns no error.
					MockScan: func(ctx context.Context, q xsql.Query, dest ...interface{}) error { return nil },
					MockExec: func(ctx context.Context, q xsql.Query) error {
						return nil
					},
				},
			},
			args: args{
				mg: &v1alpha1.User{},
			},
		},
		"SuccessLoginAbsent": {
			reason: "When the login was already dropped we should drop the user but not attempt to drop the login",
			fields: fields{
				userDB: &mockDB{
					MockQuery: func(ctx context.Context, q xsql.Query) (*sql.Rows, error) {
						return mockRowsToSQLRows(sqlmock.NewRows([]string{})), nil
					},
					MockExec: func(ctx context.Context, q xsql.Query) error {
						return nil
					},
				},
				loginDB: &mockDB{
					// Login absent: Scan returns no rows.
					MockScan: func(ctx context.Context, q xsql.Query, dest ...interface{}) error { return sql.ErrNoRows },
					// Fail if DROP LOGIN is attempted for a missing login.
					MockExec: func(ctx context.Context, q xsql.Query) error {
						return errBoom
					},
				},
			},
			args: args{
				mg: &v1alpha1.User{},
			},
		},
		"SelectLoginError": {
			reason: "Errors selecting the existing login should be returned",
			fields: fields{
				userDB: &mockDB{
					MockQuery: func(ctx context.Context, q xsql.Query) (*sql.Rows, error) {
						return mockRowsToSQLRows(sqlmock.NewRows([]string{})), nil
					},
					MockExec: func(ctx context.Context, q xsql.Query) error {
						return nil
					},
				},
				loginDB: &mockDB{
					MockScan: func(ctx context.Context, q xsql.Query, dest ...interface{}) error { return errBoom },
				},
			},
			args: args{
				mg: &v1alpha1.User{},
			},
			want: errors.Wrapf(errBoom, errSelectLogin, ""),
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			e := external{userDB: tc.fields.userDB, loginDB: tc.fields.loginDB}
			_, err := e.Delete(tc.args.ctx, tc.args.mg)
			if diff := cmp.Diff(tc.want, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\ne.Delete(...): -want error, +got error:\n%s\n", tc.reason, diff)
			}
		})
	}
}

func TestCreateAzureEntraUser(t *testing.T) {
	mg := &v1alpha1.User{
		Spec: v1alpha1.UserSpec{
			ForProvider: v1alpha1.UserParameters{
				AzureEntra: &v1alpha1.AzureEntraPrincipal{
					ClientID:      ptr.To("00112233-4455-6677-8899-aabbccddeeff"),
					PrincipalType: v1alpha1.AzureEntraPrincipalTypeServicePrincipal,
				},
			},
		},
	}
	meta.SetExternalName(mg, "application]identity")

	var executed xsql.Query
	e := &external{userDB: mockDB{
		MockExec: func(_ context.Context, q xsql.Query) error {
			executed = q
			return nil
		},
	}}

	if _, err := e.Create(context.Background(), mg); err != nil {
		t.Fatalf("Create returned an unexpected error: %v", err)
	}
	const want = "CREATE USER [application]]identity] WITH SID = 0x33221100554477668899aabbccddeeff, TYPE = E"
	if executed.String != want {
		t.Fatalf("executed query = %q, want %q", executed.String, want)
	}
}

func TestObserveRejectsMismatchedAzureEntraUser(t *testing.T) {
	mg := &v1alpha1.User{
		Spec: v1alpha1.UserSpec{
			ForProvider: v1alpha1.UserParameters{
				AzureEntra: &v1alpha1.AzureEntraPrincipal{
					ClientID:      ptr.To("00112233-4455-6677-8899-aabbccddeeff"),
					PrincipalType: v1alpha1.AzureEntraPrincipalTypeServicePrincipal,
				},
			},
		},
	}
	meta.SetExternalName(mg, "application-identity")

	e := &external{userDB: mockDB{
		MockScan: func(_ context.Context, _ xsql.Query, dest ...interface{}) error {
			*dest[0].(*string) = "application-identity"
			*dest[1].(*string) = "E"
			*dest[2].(*string) = "11111111-2222-3333-4444-555555555555"
			return nil
		},
	}}

	if _, err := e.Observe(context.Background(), mg); err == nil || !strings.Contains(err.Error(), "is not mapped to Entra identifier") {
		t.Fatalf("Observe error = %v, want an Entra principal mismatch", err)
	}
}

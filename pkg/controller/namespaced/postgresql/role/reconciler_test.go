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
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/crossplane-contrib/provider-sql/apis/namespaced/postgresql/v1alpha1"
	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"github.com/lib/pq"
	"github.com/pkg/errors"
	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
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
	MockExec             func(ctx context.Context, q xsql.Query) error
	MockExecTx           func(ctx context.Context, ql []xsql.Query) error
	MockScan             func(ctx context.Context, q xsql.Query, dest ...interface{}) error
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
	return &sql.Rows{}, nil
}

func (m mockDB) GetConnectionDetails(rolename, password string) managed.ConnectionDetails {
	return managed.ConnectionDetails{
		xpv2.CredentialsSecretUserKey:     []byte(rolename),
		xpv2.CredentialsSecretPasswordKey: []byte(password),
		xpv2.CredentialsSecretEndpointKey: []byte("localhost"),
		xpv2.CredentialsSecretPortKey:     []byte("5432"),
	}
}

func (m mockDB) GetServerVersion(ctx context.Context) (int, error) {
	if m.MockGetServerVersion == nil {
		return 0, nil
	}
	return m.MockGetServerVersion(ctx)
}

func TestConnect(t *testing.T) {
	errBoom := errors.New("boom")
	nopUsage := func(ctx context.Context, mg resource.ModernManaged) error { return nil }

	type fields struct {
		kube  client.Client
		track func(context.Context, resource.ModernManaged) error
		newDB func(creds map[string][]byte, database string, sslmode string, _ xsql.PasswordProvider) xsql.DB
	}

	type args struct {
		ctx context.Context
		mg  *v1alpha1.Role
	}

	cases := map[string]struct {
		reason string
		fields fields
		args   args
		want   error
	}{
		"ErrTrackProviderConfigUsage": {
			reason: "An error should be returned if we can't track our ProviderConfig usage",
			fields: fields{
				track: func(ctx context.Context, mg resource.ModernManaged) error { return errBoom },
			},
			args: args{
				mg: &v1alpha1.Role{},
			},
			want: errors.Wrap(errBoom, errTrackPCUsage),
		},
		"InvalideProviderConfigKind": {
			reason: "An error should be returned if our ProviderConfig kind is invalid",
			fields: fields{
				track: nopUsage,
			},
			args: args{
				mg: &v1alpha1.Role{
					Spec: v1alpha1.RoleSpec{
						ManagedResourceSpec: xpv2.ManagedResourceSpec{
							ProviderConfigReference: &xpv2.ProviderConfigReference{Kind: "Invalid"},
						},
					},
				},
			},
			want: provErrors.InvalidProviderConfigKindError("Invalid"),
		},
		"ErrGetProviderConfig": {
			reason: "An error should be returned if we can't get our ProviderConfig",
			fields: fields{
				kube: &test.MockClient{
					MockGet: test.NewMockGetFn(errBoom),
				},
				track: nopUsage,
			},
			args: args{
				mg: &v1alpha1.Role{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: "default",
					},
					Spec: v1alpha1.RoleSpec{
						ManagedResourceSpec: xpv2.ManagedResourceSpec{
							ProviderConfigReference: &xpv2.ProviderConfigReference{
								Kind: v1alpha1.ProviderConfigKind,
								Name: "example",
							},
						},
					},
				},
			},
			want: provErrors.GetProviderConfigError(errBoom),
		},
		"ErrGetClusterProviderConfig": {
			reason: "An error should be returned if we can't get our ClusterProviderConfig",
			fields: fields{
				kube: &test.MockClient{
					MockGet: test.NewMockGetFn(errBoom),
				},
				track: nopUsage,
			},
			args: args{
				mg: &v1alpha1.Role{
					Spec: v1alpha1.RoleSpec{
						ManagedResourceSpec: xpv2.ManagedResourceSpec{
							ProviderConfigReference: &xpv2.ProviderConfigReference{
								Kind: v1alpha1.ClusterProviderConfigKind,
								Name: "example",
							},
						},
					},
				},
			},
			want: provErrors.GetClusterProviderConfigError(errBoom),
		},
		"ErrMissingConnectionSecret": {
			reason: "An error should be returned if our ProviderConfig doesn't specify a connection secret",
			fields: fields{
				kube: &test.MockClient{
					// We call get to populate the Role struct, then again
					// to populate the (empty) ProviderConfig struct, resulting
					// in a ProviderConfig with a nil connection secret.
					MockGet: test.NewMockGetFn(nil),
				},
				track: nopUsage,
			},
			args: args{
				mg: &v1alpha1.Role{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: "default",
					},
					Spec: v1alpha1.RoleSpec{
						ManagedResourceSpec: xpv2.ManagedResourceSpec{
							ProviderConfigReference: &xpv2.ProviderConfigReference{
								Kind: v1alpha1.ProviderConfigKind,
								Name: "example",
							},
						},
					},
				},
			},
			want: provErrors.MissingSecretRefError(),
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
				track: nopUsage,
			},
			args: args{
				mg: &v1alpha1.Role{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: "default",
					},
					Spec: v1alpha1.RoleSpec{
						ManagedResourceSpec: xpv2.ManagedResourceSpec{
							ProviderConfigReference: &xpv2.ProviderConfigReference{
								Kind: v1alpha1.ProviderConfigKind,
								Name: "example",
							},
						},
					},
				},
			},
			want: provErrors.GetSecretError(errBoom),
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			e := &connector{kube: tc.fields.kube, track: tc.fields.track, newDB: tc.fields.newDB}
			_, err := e.Connect(tc.args.ctx, tc.args.mg)
			if diff := cmp.Diff(tc.want, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\ne.Connect(...): -want error, +got error:\n%s\n", tc.reason, diff)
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
		xpv2.CredentialsSecretPortKey:     []byte("5432"),
	}

	type fields struct {
		db   xsql.DB
		kube client.Client
	}

	type args struct {
		ctx context.Context
		mg  *v1alpha1.Role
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
		"ErrNoRole": {
			reason: "We should return ResourceExists: false when no role is found",
			fields: fields{
				db: mockDB{
					MockScan: func(ctx context.Context, q xsql.Query, dest ...interface{}) error { return sql.ErrNoRows },
				},
			},
			args: args{
				mg: &v1alpha1.Role{},
			},
			want: want{
				o: managed.ExternalObservation{ResourceExists: false},
			},
		},
		"ErrSelectRole": {
			reason: "We should return any errors encountered while trying to select the role",
			fields: fields{
				db: mockDB{
					MockScan: func(ctx context.Context, q xsql.Query, dest ...interface{}) error { return errBoom },
				},
			},
			args: args{
				mg: &v1alpha1.Role{},
			},
			want: want{
				err: errors.Wrap(errBoom, errSelectRole),
			},
		},
		"Success": {
			reason: "We should return no error if we can successfully select our role, and publish its username and the server's endpoint and port",
			fields: fields{
				db: mockDB{
					MockScan: func(ctx context.Context, q xsql.Query, dest ...interface{}) error { return nil },
				},
			},
			args: args{
				mg: &v1alpha1.Role{
					ObjectMeta: metav1.ObjectMeta{
						Annotations: map[string]string{
							meta.AnnotationKeyExternalName: "example",
						},
					},
					Spec: v1alpha1.RoleSpec{
						ForProvider: v1alpha1.RoleParameters{
							Privileges:      v1alpha1.RolePrivilege{},
							ConnectionLimit: nil,
						},
					},
					Status: v1alpha1.RoleStatus{
						AtProvider: v1alpha1.RoleObservation{
							LastPasswordChange: &metav1.Time{Time: metav1.Now().Time},
						},
					},
				},
			},
			want: want{
				o: managed.ExternalObservation{
					ResourceExists:          true,
					ResourceUpToDate:        true,
					ResourceLateInitialized: true,
					ConnectionDetails: managed.ConnectionDetails{
						xpv2.CredentialsSecretUserKey:     []byte("example"),
						xpv2.CredentialsSecretEndpointKey: []byte("localhost"),
						xpv2.CredentialsSecretPortKey:     []byte("5432"),
					},
				},
				err: nil,
			},
		},
		"SameValuesDifferentPointers": {
			reason: "We should return ResourceUpToDate=true when the observed values equal the spec through different pointers",
			fields: fields{
				db: mockDB{
					MockScan: func(ctx context.Context, q xsql.Query, dest ...interface{}) error {
						*(dest[7].(**int32)) = ptr.To(int32(-1))
						return nil
					},
				},
			},
			args: args{
				mg: &v1alpha1.Role{
					Spec: v1alpha1.RoleSpec{
						ForProvider: v1alpha1.RoleParameters{
							Privileges:      v1alpha1.RolePrivilege{},
							ConnectionLimit: ptr.To(int32(-1)),
						},
					},
					Status: v1alpha1.RoleStatus{
						AtProvider: v1alpha1.RoleObservation{
							LastPasswordChange: &metav1.Time{Time: metav1.Now().Time},
						},
					},
				},
			},
			want: want{
				o: managed.ExternalObservation{
					ResourceExists:          true,
					ResourceUpToDate:        true,
					ResourceLateInitialized: true,
					ConnectionDetails:       serverConnectionDetails,
				},
				err: nil,
			},
		},
		"ConnectionLimitChanged": {
			reason: "We should return ResourceUpToDate=false if the connection limit differs from the observed one",
			fields: fields{
				db: mockDB{
					MockScan: func(ctx context.Context, q xsql.Query, dest ...interface{}) error {
						*(dest[7].(**int32)) = ptr.To(int32(-1))
						return nil
					},
				},
			},
			args: args{
				mg: &v1alpha1.Role{
					Spec: v1alpha1.RoleSpec{
						ForProvider: v1alpha1.RoleParameters{
							Privileges:      v1alpha1.RolePrivilege{},
							ConnectionLimit: ptr.To(int32(5)),
						},
					},
					Status: v1alpha1.RoleStatus{
						AtProvider: v1alpha1.RoleObservation{
							LastPasswordChange: &metav1.Time{Time: metav1.Now().Time},
						},
					},
				},
			},
			want: want{
				o: managed.ExternalObservation{
					ResourceExists:          true,
					ResourceUpToDate:        false,
					ResourceLateInitialized: true,
					ConnectionDetails:       serverConnectionDetails,
				},
				err: nil,
			},
		},
		"ErrAzureEntraPrincipalIsAdmin": {
			reason: "We should refuse to adopt an Entra administrator as an application role",
			fields: fields{
				db: mockDB{
					MockScan: func(_ context.Context, q xsql.Query, dest ...interface{}) error {
						if q.String == "SELECT principaltype, objectid, isadmin FROM pg_catalog.pgaadauth_list_principals(false) WHERE rolname = $1" {
							*dest[0].(*string) = "service"
							*dest[1].(*string) = "00000000-0000-0000-0000-000000000001"
							*dest[2].(*bool) = true
						}
						return nil
					},
				},
			},
			args: args{
				mg: &v1alpha1.Role{
					ObjectMeta: metav1.ObjectMeta{
						Name: "application",
						Annotations: map[string]string{
							meta.AnnotationKeyExternalName: "application",
						},
					},
					Spec: v1alpha1.RoleSpec{
						ForProvider: v1alpha1.RoleParameters{
							AzureEntra: &v1alpha1.AzureEntraPrincipal{
								ObjectID:      "00000000-0000-0000-0000-000000000001",
								PrincipalType: v1alpha1.AzureEntraPrincipalTypeServicePrincipal,
							},
						},
					},
				},
			},
			want: want{
				err: errors.Errorf(errEntraPrincipalAdmin, "application"),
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
				mg: &v1alpha1.Role{
					Spec: v1alpha1.RoleSpec{
						ForProvider: v1alpha1.RoleParameters{
							PasswordSecretRef: &xpv2.LocalSecretKeySelector{
								LocalSecretReference: xpv2.LocalSecretReference{
									Name: "example",
								},
								Key: "password",
							},
							Privileges:      v1alpha1.RolePrivilege{},
							ConnectionLimit: ptr.To(int32(10)),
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
					ResourceExists:          true,
					ResourceUpToDate:        false,
					ResourceLateInitialized: true,
					ConnectionDetails:       serverConnectionDetails,
				},
				err: nil,
			},
		},
		"ConfigurationParametersChanged": {
			reason: "We should return ResourceUpToDate=false if ConfigurationParameter is changed",
			fields: fields{
				db: mockDB{
					MockScan: func(ctx context.Context, q xsql.Query, dest ...interface{}) error { return nil },
				},
			},
			args: args{
				mg: &v1alpha1.Role{
					Spec: v1alpha1.RoleSpec{
						ForProvider: v1alpha1.RoleParameters{
							ConfigurationParameters: &[]v1alpha1.RoleConfigurationParameter{
								{
									Name:  "statement_timeout",
									Value: "1",
								},
							},
						},
					},
				},
			},
			want: want{
				o: managed.ExternalObservation{
					ResourceExists:          true,
					ResourceUpToDate:        false,
					ResourceLateInitialized: true,
					ConnectionDetails:       serverConnectionDetails,
				},
				err: nil,
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			e := external{
				db:   tc.fields.db,
				kube: tc.fields.kube,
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
		mg  *v1alpha1.Role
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
			reason: "Any errors encountered while creating the role should be returned",
			fields: fields{
				db: &mockDB{
					MockExec: func(ctx context.Context, q xsql.Query) error { return errBoom },
				},
			},
			args: args{
				mg: &v1alpha1.Role{},
			},
			want: want{
				err: errors.Wrap(errBoom, errCreateRole),
			},
		},
		"Success": {
			reason: "No error should be returned when we successfully create a role",
			fields: fields{
				db: &mockDB{
					MockExec: func(ctx context.Context, q xsql.Query) error { return nil },
				},
			},
			args: args{
				mg: &v1alpha1.Role{
					ObjectMeta: metav1.ObjectMeta{
						Annotations: map[string]string{
							meta.AnnotationKeyExternalName: "example",
						},
					},
					Spec: v1alpha1.RoleSpec{
						ForProvider: v1alpha1.RoleParameters{
							Privileges: v1alpha1.RolePrivilege{
								CreateDb:   new(bool),
								Login:      new(bool),
								CreateRole: new(bool),
							},
							ConfigurationParameters: &[]v1alpha1.RoleConfigurationParameter{
								{
									Name:  "search_path",
									Value: "\"$user\",public",
								},
								{
									Name:  "pgaudit.log",
									Value: "All",
								},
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
						xpv2.CredentialsSecretPasswordKey: []byte(""),
						xpv2.CredentialsSecretEndpointKey: []byte("localhost"),
						xpv2.CredentialsSecretPortKey:     []byte("5432"),
					},
				},
			},
		},
		"RoleWithPasswordRef": {
			reason:    "The password must be read from the secret",
			comparePw: true,
			fields: fields{
				db: &mockDB{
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
				mg: &v1alpha1.Role{
					ObjectMeta: metav1.ObjectMeta{
						Annotations: map[string]string{
							meta.AnnotationKeyExternalName: "example",
						},
					},
					Spec: v1alpha1.RoleSpec{
						ForProvider: v1alpha1.RoleParameters{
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
						xpv2.CredentialsSecretPortKey:     []byte("5432"),
					},
				},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			e := external{
				db:   tc.fields.db,
				kube: tc.fields.kube,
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
		mg   *v1alpha1.Role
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
			reason: "Any errors encountered while updating the role should be returned",
			fields: fields{
				db: &mockDB{
					MockExec: func(ctx context.Context, q xsql.Query) error { return errBoom },
				},
			},
			args: args{
				mg: &v1alpha1.Role{
					Spec: v1alpha1.RoleSpec{
						ForProvider: v1alpha1.RoleParameters{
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
				err: errors.Wrap(errBoom, errUpdateRole),
			},
		},
		"Success": {
			reason: "No error should be returned when we don't have to update a role",
			fields: fields{
				db: &mockDB{
					MockExec: func(ctx context.Context, q xsql.Query) error { return nil },
				},
			},
			args: args{
				mg: &v1alpha1.Role{
					ObjectMeta: metav1.ObjectMeta{
						Annotations: map[string]string{
							meta.AnnotationKeyExternalName: "example",
						},
					},
					Status: v1alpha1.RoleStatus{
						AtProvider: v1alpha1.RoleObservation{
							LastPasswordChange: &metav1.Time{Time: metav1.Now().Time},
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
				mg: &v1alpha1.Role{
					ObjectMeta: metav1.ObjectMeta{
						Annotations: map[string]string{
							meta.AnnotationKeyExternalName: "example",
						},
					},
					Spec: v1alpha1.RoleSpec{
						ForProvider: v1alpha1.RoleParameters{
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
			want: want{
				err: nil,
			},
		},
		"UpdatePassword": {
			reason: "The password must be updated",
			fields: fields{
				db: &mockDB{
					MockExec: func(ctx context.Context, q xsql.Query) error { return nil },
				},
			},
			args: args{
				mg: &v1alpha1.Role{
					ObjectMeta: metav1.ObjectMeta{
						Annotations: map[string]string{
							meta.AnnotationKeyExternalName: "example",
						},
					},
					Spec: v1alpha1.RoleSpec{
						ForProvider: v1alpha1.RoleParameters{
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
						xpv2.CredentialsSecretPortKey:     []byte("5432"),
					},
				},
			},
		},
		"NoUpdateUnchangedPrivs": {
			reason: "We should only try to set privileges whose values have changed.",
			fields: fields{
				db: &mockDB{
					MockExec: func(ctx context.Context, q xsql.Query) error {
						// Verify that query contains only the identifier that we
						// expect, otherwise return a boom.
						crn := pq.QuoteIdentifier("example")
						if q.String != fmt.Sprintf("ALTER ROLE %s NOINHERIT", crn) {
							return errBoom
						}
						return nil
					},
				},
			},
			args: args{
				mg: &v1alpha1.Role{
					ObjectMeta: metav1.ObjectMeta{
						Annotations: map[string]string{
							meta.AnnotationKeyExternalName: "example",
						},
					},
					Spec: v1alpha1.RoleSpec{
						ForProvider: v1alpha1.RoleParameters{
							PasswordSecretRef: &xpv2.LocalSecretKeySelector{
								LocalSecretReference: xpv2.LocalSecretReference{
									Name: "connection-secret",
								},
								Key: xpv2.CredentialsSecretPasswordKey,
							},
							Privileges: v1alpha1.RolePrivilege{
								Login:   ptr.To(true),
								Inherit: ptr.To(false),
							},
						},
					},
					Status: v1alpha1.RoleStatus{
						AtProvider: v1alpha1.RoleObservation{
							// Observed status vs. Requested status means we should ALTER
							// to NOINHERIT. Order is important here, make sure this
							// matches the order in privilegesToClauses()
							PrivilegesAsClauses: []string{"INHERIT", "LOGIN"},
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
		"NoUpdateQueryNoChangedPrivs": {
			reason: "We should not execute an SQL query if privileges are unchanged.",
			fields: fields{
				db: &mockDB{
					MockExec: func(ctx context.Context, q xsql.Query) error {
						return errBoom
					},
				},
			},
			args: args{
				mg: &v1alpha1.Role{
					ObjectMeta: metav1.ObjectMeta{
						Annotations: map[string]string{
							meta.AnnotationKeyExternalName: "example",
						},
					},
					Spec: v1alpha1.RoleSpec{
						ForProvider: v1alpha1.RoleParameters{
							PasswordSecretRef: &xpv2.LocalSecretKeySelector{
								LocalSecretReference: xpv2.LocalSecretReference{
									Name: "connection-secret",
								},
								Key: xpv2.CredentialsSecretPasswordKey,
							},
							Privileges: v1alpha1.RolePrivilege{
								Login:   ptr.To(true),
								Inherit: ptr.To(false),
							},
						},
					},
					Status: v1alpha1.RoleStatus{
						AtProvider: v1alpha1.RoleObservation{
							// Observed privileges are the same as requested,
							// and in the same order. We should not make any
							// query to update privileges.
							PrivilegesAsClauses: []string{"NOINHERIT", "LOGIN"},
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
			want: want{
				err: nil,
			},
		},
		"ApplyFullPrivsWhenObservationShort": {
			reason: "We should apply the full desired privilege list, not error, when the observed privilege list is shorter than desired (e.g. status hasn't been persisted yet).",
			fields: fields{
				db: &mockDB{
					MockExec: func(ctx context.Context, q xsql.Query) error {
						// Verify that query contains all three desired
						// clauses, in privilegesToClauses order.
						crn := pq.QuoteIdentifier("example")
						if q.String != fmt.Sprintf("ALTER ROLE %s NOINHERIT CREATEDB LOGIN", crn) {
							return errBoom
						}
						return nil
					},
				},
			},
			args: args{
				mg: &v1alpha1.Role{
					ObjectMeta: metav1.ObjectMeta{
						Annotations: map[string]string{
							meta.AnnotationKeyExternalName: "example",
						},
					},
					Spec: v1alpha1.RoleSpec{
						ForProvider: v1alpha1.RoleParameters{
							PasswordSecretRef: &xpv2.LocalSecretKeySelector{
								LocalSecretReference: xpv2.LocalSecretReference{
									Name: "connection-secret",
								},
								Key: xpv2.CredentialsSecretPasswordKey,
							},
							Privileges: v1alpha1.RolePrivilege{
								Login:    ptr.To(true),
								Inherit:  ptr.To(false),
								CreateDb: ptr.To(true),
							},
						},
					},
					Status: v1alpha1.RoleStatus{
						AtProvider: v1alpha1.RoleObservation{
							// One privilege field observed but 3 privileges
							// to apply. Apply the full desired set.
							PrivilegesAsClauses: []string{"NOINHERIT"},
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
			want: want{
				err: nil,
			},
		},
		"UpdateConfigurationParameters": {
			reason: "We should set configuration parameters when diff between desired and observed.",
			fields: fields{
				db: &mockDB{
					MockExecTx: func(ctx context.Context, q []xsql.Query) error {
						crn := pq.QuoteIdentifier("example")
						if len(q) != 3 {
							return errBoom
						}
						if q[0].String != fmt.Sprintf("ALTER ROLE %s RESET ALL", crn) {
							return errBoom
						}
						if q[1].String != fmt.Sprintf("ALTER ROLE %s set %s=%s,%s", crn, pq.QuoteIdentifier("search_path"), pq.QuoteLiteral("$user"), pq.QuoteLiteral("public")) {
							return errBoom
						}
						if q[2].String != fmt.Sprintf("ALTER ROLE %s set %s=%s", crn, pq.QuoteIdentifier("pgaudit.log"), pq.QuoteLiteral("All")) {
							return errBoom
						}
						return nil
					},
				},
			},
			args: args{
				mg: &v1alpha1.Role{
					ObjectMeta: metav1.ObjectMeta{
						Annotations: map[string]string{
							meta.AnnotationKeyExternalName: "example",
						},
					},
					Spec: v1alpha1.RoleSpec{
						ForProvider: v1alpha1.RoleParameters{
							PasswordSecretRef: &xpv2.LocalSecretKeySelector{
								LocalSecretReference: xpv2.LocalSecretReference{
									Name: "connection-secret",
								},
								Key: xpv2.CredentialsSecretPasswordKey,
							},
							ConfigurationParameters: &[]v1alpha1.RoleConfigurationParameter{
								{
									Name:  "search_path",
									Value: "\"$user\",public",
								},
								{
									Name:  "pgaudit.log",
									Value: "All",
								},
							},
						},
					},
					Status: v1alpha1.RoleStatus{
						AtProvider: v1alpha1.RoleObservation{
							ConfigurationParameters: &[]v1alpha1.RoleConfigurationParameter{
								{
									Name:  "statement_timeout",
									Value: "123",
								},
								{
									Name:  "pgaudit.log",
									Value: "All",
								},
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
			want: want{
				err: nil,
			},
		},
		"NoUpdateQueryNoChangedConfigurationParameters": {
			reason: "We should not execute an SQL query if configuration parameters are unchanged.",
			fields: fields{
				db: &mockDB{
					MockExecTx: func(ctx context.Context, q []xsql.Query) error {
						return errBoom
					},
				},
			},
			args: args{
				mg: &v1alpha1.Role{
					ObjectMeta: metav1.ObjectMeta{
						Annotations: map[string]string{
							meta.AnnotationKeyExternalName: "example",
						},
					},
					Spec: v1alpha1.RoleSpec{
						ForProvider: v1alpha1.RoleParameters{
							PasswordSecretRef: &xpv2.LocalSecretKeySelector{
								LocalSecretReference: xpv2.LocalSecretReference{
									Name: "connection-secret",
								},
								Key: xpv2.CredentialsSecretPasswordKey,
							},
							ConfigurationParameters: &[]v1alpha1.RoleConfigurationParameter{
								{
									Name:  "search_path",
									Value: "\"$user\",public",
								},
								{
									Name:  "pgaudit.log",
									Value: "All",
								},
							},
						},
					},
					Status: v1alpha1.RoleStatus{
						AtProvider: v1alpha1.RoleObservation{
							// Observed configuration parameters are the same as requested,
							// and in the same order. We should not make any
							// query to update configuration parameters.
							ConfigurationParameters: &[]v1alpha1.RoleConfigurationParameter{
								{
									Name:  "search_path",
									Value: "\"$user\",public",
								},
								{
									Name:  "pgaudit.log",
									Value: "All",
								},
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
			want: want{
				err: nil,
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			e := external{
				db:   tc.fields.db,
				kube: tc.args.kube,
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

// cachedSecretNotFound is the cached kube client for a role whose connection secret is
// missing. It fails any other read, so the Role itself can't be read from the cache.
func cachedSecretNotFound(name string) client.Client {
	return &test.MockClient{
		MockGet: func(_ context.Context, _ client.ObjectKey, obj client.Object) error {
			if _, ok := obj.(*corev1.Secret); !ok {
				return errors.Errorf("unexpected cached read of %T", obj)
			}
			return kerrors.NewNotFound(schema.GroupResource{Resource: "secrets"}, name)
		},
	}
}

// apiServerSecret is the uncached reader for a connection secret as stored on the API server:
// missing when password is nil, otherwise holding password. It fails any other read.
func apiServerSecret(name string, password []byte) client.Reader {
	return &test.MockClient{
		MockGet: func(_ context.Context, _ client.ObjectKey, obj client.Object) error {
			s, ok := obj.(*corev1.Secret)
			if !ok {
				return errors.Errorf("unexpected uncached read of %T", obj)
			}
			if password == nil {
				return kerrors.NewNotFound(schema.GroupResource{Resource: "secrets"}, name)
			}
			s.Data = map[string][]byte{xpv2.CredentialsSecretPasswordKey: password}
			return nil
		},
	}
}

// apiServerRole is the uncached reader for a Role whose status, as stored on the API server,
// records last as its LastPasswordChange. It fails any other read.
func apiServerRole(last *metav1.Time) client.Reader {
	return &test.MockClient{
		MockGet: func(_ context.Context, _ client.ObjectKey, obj client.Object) error {
			r, ok := obj.(*v1alpha1.Role)
			if !ok {
				return errors.Errorf("unexpected uncached read of %T", obj)
			}
			r.Status.AtProvider.LastPasswordChange = last
			return nil
		},
	}
}

// orNoUncachedReads returns r, or when r is nil an uncached reader that fails every read, so
// cases that don't set one assert that the decision was made from the cache alone.
func orNoUncachedReads(r client.Reader) client.Reader {
	if r != nil {
		return r
	}
	return &test.MockClient{
		MockGet: func(_ context.Context, _ client.ObjectKey, obj client.Object) error {
			return errors.Errorf("unexpected uncached read of %T", obj)
		},
	}
}

func TestGetPassword(t *testing.T) {
	type args struct {
		ctx       context.Context
		role      *v1alpha1.Role
		kube      client.Client
		apiReader client.Reader
	}
	type want struct {
		pwd     string
		changed bool
		err     error
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"NilLastPasswordChange": {
			reason: "nil LastPasswordChange with no connection secret reference should not reset (nowhere to publish a regenerated password)",
			args: args{
				role: &v1alpha1.Role{},
			},
			want: want{pwd: "", changed: false},
		},
		"RotationTriggerNilLastChangeSecretHasPassword": {
			reason: "PasswordRotationTrigger with nil LastPasswordChange must not reset when the connection secret already has a password (Create just ran)",
			args: args{
				role: &v1alpha1.Role{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: "test-ns",
					},
					Spec: v1alpha1.RoleSpec{
						ForProvider: v1alpha1.RoleParameters{
							PasswordRotationTrigger: &metav1.Time{Time: time.Now()},
						},
						ManagedResourceSpec: xpv2.ManagedResourceSpec{
							WriteConnectionSecretToReference: &xpv2.LocalSecretReference{
								Name: "test-secret",
							},
						},
					},
				},
				kube: &test.MockClient{
					MockGet: func(_ context.Context, _ client.ObjectKey, obj client.Object) error {
						secret := corev1.Secret{
							Data: map[string][]byte{
								xpv2.CredentialsSecretPasswordKey: []byte("existing-password"),
							},
						}
						secret.DeepCopyInto(obj.(*corev1.Secret))
						return nil
					},
				},
			},
			want: want{pwd: "", changed: false},
		},
		"NilLastPasswordChangeSecretNotFound": {
			reason: "nil LastPasswordChange with a missing connection secret should trigger a reset (restoration scenario)",
			args: args{
				role: &v1alpha1.Role{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: "test-ns",
					},
					Spec: v1alpha1.RoleSpec{
						ManagedResourceSpec: xpv2.ManagedResourceSpec{
							WriteConnectionSecretToReference: &xpv2.LocalSecretReference{
								Name: "test-secret",
							},
						},
					},
				},
				kube:      cachedSecretNotFound("test-secret"),
				apiReader: apiServerSecret("test-secret", nil),
			},
			want: want{pwd: "", changed: true},
		},
		"NilLastPasswordChangeSecretHasPassword": {
			reason: "nil LastPasswordChange with existing connection secret password should not reset (Create already ran)",
			args: args{
				role: &v1alpha1.Role{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: "test-ns",
					},
					Spec: v1alpha1.RoleSpec{
						ManagedResourceSpec: xpv2.ManagedResourceSpec{
							WriteConnectionSecretToReference: &xpv2.LocalSecretReference{
								Name: "test-secret",
							},
						},
					},
				},
				kube: &test.MockClient{
					MockGet: func(_ context.Context, _ client.ObjectKey, obj client.Object) error {
						secret := corev1.Secret{
							Data: map[string][]byte{
								xpv2.CredentialsSecretPasswordKey: []byte("existing-password"),
							},
						}
						secret.DeepCopyInto(obj.(*corev1.Secret))
						return nil
					},
				},
			},
			want: want{pwd: "", changed: false},
		},
		"LastPasswordChangeSetNoTrigger": {
			reason: "LastPasswordChange set and no rotation trigger should not reset",
			args: args{
				role: &v1alpha1.Role{
					Status: v1alpha1.RoleStatus{
						AtProvider: v1alpha1.RoleObservation{
							LastPasswordChange: &metav1.Time{Time: metav1.Now().Time},
						},
					},
				},
			},
			want: want{pwd: "", changed: false},
		},
		"RotationTriggerAfterLastChange": {
			reason: "PasswordRotationTrigger set after LastPasswordChange and already passed should trigger rotation",
			args: args{
				role: &v1alpha1.Role{
					Spec: v1alpha1.RoleSpec{
						ForProvider: v1alpha1.RoleParameters{
							PasswordRotationTrigger: &metav1.Time{Time: time.Now().Add(-time.Minute)},
						},
					},
					Status: v1alpha1.RoleStatus{
						AtProvider: v1alpha1.RoleObservation{
							LastPasswordChange: &metav1.Time{Time: time.Now().Add(-time.Hour)},
						},
					},
				},
				apiReader: apiServerRole(&metav1.Time{Time: time.Now().Add(-time.Hour)}),
			},
			want: want{pwd: "", changed: true},
		},
		"RotationTriggerBeforeLastChange": {
			reason: "PasswordRotationTrigger set before LastPasswordChange should not trigger rotation",
			args: args{
				role: &v1alpha1.Role{
					Spec: v1alpha1.RoleSpec{
						ForProvider: v1alpha1.RoleParameters{
							PasswordRotationTrigger: &metav1.Time{Time: time.Now().Add(-2 * time.Hour)},
						},
					},
					Status: v1alpha1.RoleStatus{
						AtProvider: v1alpha1.RoleObservation{
							LastPasswordChange: &metav1.Time{Time: time.Now().Add(-time.Hour)},
						},
					},
				},
			},
			want: want{pwd: "", changed: false},
		},
		"RotationTriggerDueButFreshShowsRotated": {
			reason: "cached role reporting a due trigger must not rotate again when a fresh read from the API server shows LastPasswordChange already moved past it, e.g. right after the reconcile that rotated, before that write reaches the cache used to fetch role",
			args: args{
				role: &v1alpha1.Role{
					Spec: v1alpha1.RoleSpec{
						ForProvider: v1alpha1.RoleParameters{
							PasswordRotationTrigger: &metav1.Time{Time: time.Now().Add(-time.Minute)},
						},
					},
					Status: v1alpha1.RoleStatus{
						AtProvider: v1alpha1.RoleObservation{
							LastPasswordChange: &metav1.Time{Time: time.Now().Add(-time.Hour)},
						},
					},
				},
				apiReader: apiServerRole(&metav1.Time{Time: time.Now()}),
			},
			want: want{pwd: "", changed: false},
		},
		"NilLastPasswordChangeStaleCacheFreshSecretHasPassword": {
			reason: "nil LastPasswordChange with a connection secret missing from the cache must not trigger a reset when a fresh read from the API server shows it holds a password, e.g. right after Create or a restore published it",
			args: args{
				role: &v1alpha1.Role{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: "restored-ns",
					},
					Spec: v1alpha1.RoleSpec{
						ManagedResourceSpec: xpv2.ManagedResourceSpec{
							WriteConnectionSecretToReference: &xpv2.LocalSecretReference{
								Name: "restored-secret",
							},
						},
					},
				},
				kube:      cachedSecretNotFound("restored-secret"),
				apiReader: apiServerSecret("restored-secret", []byte("published")),
			},
			want: want{pwd: "", changed: false},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			e := external{kube: tc.args.kube, apiReader: orNoUncachedReads(tc.args.apiReader)}
			pwd, changed, err := e.getPassword(tc.args.ctx, tc.args.role)
			if diff := cmp.Diff(tc.want.err, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\ne.getPassword(...): -want error, +got error:\n%s\n", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.pwd, pwd); diff != "" {
				t.Errorf("\n%s\ne.getPassword(...): -want pwd, +got pwd:\n%s\n", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.changed, changed); diff != "" {
				t.Errorf("\n%s\ne.getPassword(...): -want changed, +got changed:\n%s\n", tc.reason, diff)
			}
		})
	}
}

func TestRotationDue(t *testing.T) {
	last := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	trigger := &metav1.Time{Time: time.Date(2026, 10, 10, 12, 0, 0, 0, time.UTC)}

	// A future trigger schedules a rotation: nothing happens until its time,
	// it fires on the first reconcile after it, and once LastPasswordChange
	// records that rotation it never fires again for the same trigger value.
	steps := []struct {
		now  time.Time
		want bool
	}{
		{now: trigger.Add(-time.Hour), want: false},
		{now: trigger.Add(5 * time.Minute), want: true},
		{now: trigger.Add(15 * time.Minute), want: false},
		{now: trigger.Add(30 * 24 * time.Hour), want: false},
	}

	lastChange := &metav1.Time{Time: last}
	rotations := 0
	for i, step := range steps {
		got := rotationDue(trigger, lastChange, step.now)
		if got != step.want {
			t.Errorf("step %d (now=%s): rotationDue(...) = %t, want %t", i, step.now, got, step.want)
		}
		if got {
			rotations++
			lastChange = &metav1.Time{Time: step.now}
		}
	}
	if rotations != 1 {
		t.Errorf("rotations = %d, want exactly 1", rotations)
	}

	if rotationDue(nil, lastChange, time.Now()) {
		t.Error("rotationDue(nil trigger, ...) = true, want false")
	}
	if rotationDue(trigger, nil, time.Now()) {
		t.Error("rotationDue(..., nil LastPasswordChange, ...) = true, want false")
	}
}

func TestUpdatePasswordReset(t *testing.T) {
	errBoom := errors.New("boom")

	type fields struct {
		// execQuery receives the SQL query string from MockExec, if called.
		execQuery *string
	}

	type args struct {
		ctx       context.Context
		mg        *v1alpha1.Role
		kube      client.Client
		apiReader client.Reader
	}

	type want struct {
		err error
		// passwordGenerated asserts that ALTER ROLE was called with a non-empty
		// generated password and that ConnectionDetails carry a non-empty password.
		passwordGenerated bool
	}

	cases := map[string]struct {
		reason string
		fields fields
		args   args
		want   want
	}{
		"NilLastPasswordChangeGeneratesPassword": {
			reason: "nil LastPasswordChange with a connection secret reference but missing secret should generate a new password (restoration scenario)",
			fields: fields{execQuery: new(string)},
			args: args{
				mg: &v1alpha1.Role{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: "test-ns",
						Annotations: map[string]string{
							meta.AnnotationKeyExternalName: "example",
						},
					},
					Spec: v1alpha1.RoleSpec{
						ManagedResourceSpec: xpv2.ManagedResourceSpec{
							WriteConnectionSecretToReference: &xpv2.LocalSecretReference{
								Name: "test-secret",
							},
						},
					},
				},
				kube:      cachedSecretNotFound("test-secret"),
				apiReader: apiServerSecret("test-secret", nil),
			},
			want: want{
				err:               nil,
				passwordGenerated: true,
			},
		},
		"LastPasswordChangeSetNoReset": {
			reason: "LastPasswordChange set and no rotation trigger should not reset",
			fields: fields{execQuery: nil},
			args: args{
				mg: &v1alpha1.Role{
					ObjectMeta: metav1.ObjectMeta{
						Annotations: map[string]string{
							meta.AnnotationKeyExternalName: "example",
						},
					},
					Status: v1alpha1.RoleStatus{
						AtProvider: v1alpha1.RoleObservation{
							LastPasswordChange: &metav1.Time{Time: metav1.Now().Time},
						},
					},
				},
				kube: &test.MockClient{},
			},
			want: want{
				err:               nil,
				passwordGenerated: false,
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			execQuery := tc.fields.execQuery
			db := &mockDB{
				MockExec: func(ctx context.Context, q xsql.Query) error {
					if execQuery == nil {
						// No DB call expected.
						return errBoom
					}
					*execQuery = q.String
					return nil
				},
			}
			e := external{
				db:        db,
				kube:      tc.args.kube,
				apiReader: orNoUncachedReads(tc.args.apiReader),
			}
			got, err := e.Update(tc.args.ctx, tc.args.mg)
			if diff := cmp.Diff(tc.want.err, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\ne.Update(...): -want error, +got error:\n%s\n", tc.reason, diff)
			}
			if tc.want.passwordGenerated {
				// Verify the ALTER ROLE query was issued with a non-empty password.
				if execQuery == nil || *execQuery == "" {
					t.Errorf("\n%s\ne.Update(...): expected ALTER ROLE PASSWORD query to be executed\n", tc.reason)
				} else if *execQuery == fmt.Sprintf("ALTER ROLE %s PASSWORD ''", pq.QuoteIdentifier("example")) {
					t.Errorf("\n%s\ne.Update(...): ALTER ROLE PASSWORD query contained an empty password\n", tc.reason)
				}
				// Verify the returned ConnectionDetails carry a non-empty password.
				if pw := got.ConnectionDetails[xpv2.CredentialsSecretPasswordKey]; len(pw) == 0 {
					t.Errorf("\n%s\ne.Update(...): expected non-empty password in ConnectionDetails\n", tc.reason)
				}
			}
		})
	}
}

func TestDelete(t *testing.T) {
	errBoom := errors.New("boom")

	type fields struct {
		db xsql.DB
	}

	type args struct {
		ctx context.Context
		mg  *v1alpha1.Role
	}

	cases := map[string]struct {
		reason string
		fields fields
		args   args
		want   error
	}{
		"ErrDropDB": {
			reason: "Errors dropping a role should be returned",
			fields: fields{
				db: &mockDB{
					MockExec: func(ctx context.Context, q xsql.Query) error {
						return errBoom
					},
				},
			},
			args: args{
				mg: &v1alpha1.Role{},
			},
			want: errors.Wrap(errBoom, errDropRole),
		},
		"Success": {
			reason: "No error should be returned",
			fields: fields{
				db: &mockDB{
					MockExec: func(ctx context.Context, q xsql.Query) error {
						return nil
					},
				},
			},
			args: args{
				mg: &v1alpha1.Role{},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			e := external{db: tc.fields.db}
			_, err := e.Delete(tc.args.ctx, tc.args.mg)
			if diff := cmp.Diff(tc.want, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\ne.Delete(...): -want error, +got error:\n%s\n", tc.reason, diff)
			}
		})
	}
}

func TestUpToDate(t *testing.T) {
	observed := &v1alpha1.RoleParameters{
		ConnectionLimit: ptr.To(int32(-1)),
		Privileges: v1alpha1.RolePrivilege{
			SuperUser:   ptr.To(false),
			Inherit:     ptr.To(true),
			CreateDb:    ptr.To(false),
			CreateRole:  ptr.To(false),
			Login:       ptr.To(true),
			Replication: ptr.To(false),
			BypassRls:   ptr.To(false),
		},
	}
	desired := &v1alpha1.RoleParameters{
		ConnectionLimit: ptr.To(int32(-1)),
		Privileges: v1alpha1.RolePrivilege{
			SuperUser:   ptr.To(false),
			Inherit:     ptr.To(true),
			CreateDb:    ptr.To(false),
			CreateRole:  ptr.To(false),
			Login:       ptr.To(true),
			Replication: ptr.To(false),
			BypassRls:   ptr.To(false),
		},
	}

	if !upToDate(observed, desired) {
		t.Error("equal values at different pointer addresses should be up to date")
	}

	desired.Privileges.Login = ptr.To(false)
	if upToDate(observed, desired) {
		t.Error("different privilege values should not be up to date")
	}
}

func TestCreateAzureEntraRole(t *testing.T) {
	mg := &v1alpha1.Role{
		Spec: v1alpha1.RoleSpec{
			ForProvider: v1alpha1.RoleParameters{
				AzureEntra: &v1alpha1.AzureEntraPrincipal{
					ObjectID:      "00112233-4455-6677-8899-aabbccddeeff",
					PrincipalType: v1alpha1.AzureEntraPrincipalTypeServicePrincipal,
				},
			},
		},
	}
	meta.SetExternalName(mg, "application-identity")

	var executed []xsql.Query
	e := &external{db: mockDB{
		MockExec: func(_ context.Context, q xsql.Query) error {
			executed = append(executed, q)
			return nil
		},
	}}

	if _, err := e.Create(context.Background(), mg); err != nil {
		t.Fatalf("Create returned an unexpected error: %v", err)
	}
	if len(executed) != 1 {
		t.Fatalf("executed %d queries, want 1", len(executed))
	}
	const wantQuery = "SELECT pg_catalog.pgaadauth_create_principal_with_oid($1, $2, $3, false, false)"
	if executed[0].String != wantQuery {
		t.Fatalf("executed query = %q, want %q", executed[0].String, wantQuery)
	}
	wantParameters := []interface{}{"application-identity", "00112233-4455-6677-8899-aabbccddeeff", "service"}
	if diff := cmp.Diff(wantParameters, executed[0].Parameters); diff != "" {
		t.Fatalf("query parameters: -want, +got:\n%s", diff)
	}
}

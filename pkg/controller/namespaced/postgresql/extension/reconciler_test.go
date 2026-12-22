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
	"database/sql"
	"testing"

	"github.com/crossplane-contrib/provider-sql/apis/namespaced/postgresql/v1alpha1"
	"github.com/google/go-cmp/cmp"
	"github.com/pkg/errors"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/managed"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	"github.com/crossplane/crossplane-runtime/v2/pkg/test"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"

	"github.com/crossplane-contrib/provider-sql/pkg/clients/pool"
	"github.com/crossplane-contrib/provider-sql/pkg/clients/xsql"
	provErrors "github.com/crossplane-contrib/provider-sql/pkg/controller/namespaced/errors"
)

type mockDB struct {
	MockExec                 func(ctx context.Context, q xsql.Query) error
	MockExecTx               func(ctx context.Context, ql []xsql.Query) error
	MockScan                 func(ctx context.Context, q xsql.Query, dest ...interface{}) error
	MockGetConnectionDetails func(username, password string) managed.ConnectionDetails
	MockGetServerVersion     func(ctx context.Context) (int, error)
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
func (m mockDB) GetConnectionDetails(username, password string) managed.ConnectionDetails {
	return m.MockGetConnectionDetails(username, password)
}

func (m mockDB) GetServerVersion(ctx context.Context) (int, error) {
	if m.MockGetServerVersion == nil {
		return 0, nil
	}
	return m.MockGetServerVersion(ctx)
}

func TestConnect(t *testing.T) {
	errBoom := errors.New("boom")

	type fields struct {
		kube  client.Client
		track func(context.Context, resource.ModernManaged) error
		newDB func(creds map[string][]byte, database string, sslmode string, _ xsql.PasswordProvider, _ pool.Options) xsql.DB
	}

	type args struct {
		ctx context.Context
		mg  *v1alpha1.Extension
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
				mg: &v1alpha1.Extension{},
			},
			want: errors.Wrap(errBoom, errTrackPCUsage),
		},
		"InvalideProviderConfigKind": {
			reason: "An error should be returned if our ProviderConfig kind is invalid",
			fields: fields{
				track: func(ctx context.Context, mg resource.ModernManaged) error { return nil },
			},
			args: args{
				mg: &v1alpha1.Extension{
					Spec: v1alpha1.ExtensionSpec{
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
				track: func(ctx context.Context, mg resource.ModernManaged) error { return nil },
			},
			args: args{
				mg: &v1alpha1.Extension{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: "default",
					},
					Spec: v1alpha1.ExtensionSpec{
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
				track: func(ctx context.Context, mg resource.ModernManaged) error { return nil },
			},
			args: args{
				mg: &v1alpha1.Extension{
					Spec: v1alpha1.ExtensionSpec{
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
				track: func(ctx context.Context, mg resource.ModernManaged) error { return nil },
			},
			args: args{
				mg: &v1alpha1.Extension{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: "default",
					},
					Spec: v1alpha1.ExtensionSpec{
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
				track: func(ctx context.Context, mg resource.ModernManaged) error { return nil },
			},
			args: args{
				mg: &v1alpha1.Extension{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: "default",
					},
					Spec: v1alpha1.ExtensionSpec{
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

	type fields struct {
		db xsql.DB
	}

	type args struct {
		ctx context.Context
		mg  *v1alpha1.Extension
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
		"ErrNoExtension": {
			reason: "We should return ResourceExists: false when no extension is found",
			fields: fields{
				db: mockDB{
					MockScan: func(ctx context.Context, q xsql.Query, dest ...interface{}) error { return sql.ErrNoRows },
				},
			},
			args: args{
				mg: &v1alpha1.Extension{},
			},
			want: want{
				o: managed.ExternalObservation{ResourceExists: false},
			},
		},
		"ErrSelectExtension": {
			reason: "We should return any errors encountered while trying to select the extension",
			fields: fields{
				db: mockDB{
					MockScan: func(ctx context.Context, q xsql.Query, dest ...interface{}) error { return errBoom },
				},
			},
			args: args{
				mg: &v1alpha1.Extension{
					Spec: v1alpha1.ExtensionSpec{
						ForProvider: v1alpha1.ExtensionParameters{
							Version: new(string),
						},
					},
				},
			},
			want: want{
				err: errors.Wrap(errBoom, errSelectExtension),
			},
		},
		"Success": {
			reason: "We should return no error if we can successfully select our extension",
			fields: fields{
				db: mockDB{
					MockScan: func(ctx context.Context, q xsql.Query, dest ...interface{}) error { return nil },
				},
			},
			args: args{
				mg: &v1alpha1.Extension{
					Spec: v1alpha1.ExtensionSpec{
						ForProvider: v1alpha1.ExtensionParameters{
							Version: new(string),
						},
					},
				},
			},
			want: want{
				o: managed.ExternalObservation{
					ResourceExists:          true,
					ResourceUpToDate:        true,
					ResourceLateInitialized: false,
				},
				err: nil,
			},
		},
		"SuccessLateInit": {
			reason: "No error should be returned via lateInit when version is provided",
			fields: fields{
				db: mockDB{
					MockScan: func(ctx context.Context, q xsql.Query, dest ...interface{}) error {
						bv := dest[0].(*string)
						*bv = "blah"
						return nil
					},
				},
			},
			args: args{
				mg: &v1alpha1.Extension{
					Spec: v1alpha1.ExtensionSpec{
						ForProvider: v1alpha1.ExtensionParameters{},
					},
				},
			},
			want: want{
				o: managed.ExternalObservation{
					ResourceExists:          true,
					ResourceUpToDate:        true,
					ResourceLateInitialized: true,
				},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			e := external{db: tc.fields.db}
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

// TestObserveStatus checks Observe reports the installed and default
// version in status, clears them once the extension is gone, and stays
// read-only: one query, no Exec.
func TestObserveStatus(t *testing.T) {
	const query = "SELECT e.extversion, COALESCE(a.default_version, '') " +
		"FROM pg_extension e " +
		"LEFT JOIN pg_available_extensions a ON a.name = e.extname " +
		"WHERE e.extname = $1"

	cases := map[string]struct {
		scan error
		want v1alpha1.ExtensionObservation
	}{
		"Installed": {
			want: v1alpha1.ExtensionObservation{InstalledVersion: "1.7", DefaultVersion: "1.8"},
		},
		"Gone": {
			scan: sql.ErrNoRows,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			scans := 0
			db := mockDB{
				MockExec: func(_ context.Context, q xsql.Query) error {
					t.Errorf("Observe must not write, got Exec %q", q.String)
					return nil
				},
				MockScan: func(_ context.Context, q xsql.Query, dest ...interface{}) error {
					scans++
					if q.String != query {
						t.Errorf("query:\n got %q\nwant %q", q.String, query)
					}
					if tc.scan != nil {
						return tc.scan
					}
					if len(dest) != 2 {
						return errors.Errorf("scan into %d columns, want 2", len(dest))
					}
					*dest[0].(*string) = "1.7"
					*dest[1].(*string) = "1.8"
					return nil
				},
			}
			mg := &v1alpha1.Extension{
				Spec: v1alpha1.ExtensionSpec{ForProvider: v1alpha1.ExtensionParameters{Extension: "hstore"}},
			}
			// A stale observation from an earlier poll must not survive.
			mg.Status.AtProvider = v1alpha1.ExtensionObservation{InstalledVersion: "1.6", DefaultVersion: "1.6"}

			e := external{db: db}
			if _, err := e.Observe(context.Background(), mg); err != nil {
				t.Fatalf("Observe: %v", err)
			}
			if scans != 1 {
				t.Errorf("Scan calls = %d, want 1", scans)
			}
			if diff := cmp.Diff(tc.want, mg.Status.AtProvider); diff != "" {
				t.Errorf("status.atProvider: -want, +got:\n%s", diff)
			}
		})
	}
}

func TestCreate(t *testing.T) {
	errBoom := errors.New("boom")

	type fields struct {
		db xsql.DB
	}

	type args struct {
		ctx context.Context
		mg  *v1alpha1.Extension
	}

	type want struct {
		c   managed.ExternalCreation
		err error
	}

	cases := map[string]struct {
		reason string
		fields fields
		args   args
		want   want
	}{
		"ErrExec": {
			reason: "Any errors encountered while creating the extension should be returned",
			fields: fields{
				db: &mockDB{
					MockExec: func(ctx context.Context, q xsql.Query) error { return errBoom },
				},
			},
			args: args{
				mg: &v1alpha1.Extension{},
			},
			want: want{
				err: errors.Wrap(errBoom, errCreateExtension),
			},
		},
		"Success": {
			reason: "No error should be returned when we successfully create a extension",
			fields: fields{
				db: &mockDB{
					MockExec: func(ctx context.Context, q xsql.Query) error { return nil },
				},
			},
			args: args{
				mg: &v1alpha1.Extension{
					Spec: v1alpha1.ExtensionSpec{
						ForProvider: v1alpha1.ExtensionParameters{
							Version: new(string),
						},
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
			e := external{db: tc.fields.db}
			got, err := e.Create(tc.args.ctx, tc.args.mg)
			if diff := cmp.Diff(tc.want.err, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\ne.Create(...): -want error, +got error:\n%s\n", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.c, got); diff != "" {
				t.Errorf("\n%s\ne.Create(...): -want, +got:\n%s\n", tc.reason, diff)
			}
		})
	}
}

func TestUpdate(t *testing.T) {
	type fields struct {
		db xsql.DB
	}

	type args struct {
		ctx context.Context
		mg  *v1alpha1.Extension
	}

	type want struct {
		u   managed.ExternalUpdate
		err error
	}

	cases := map[string]struct {
		reason string
		fields fields
		args   args
		want   want
	}{
		"Success": {
			reason: "No error should be returned when we successfully update a extension",
			fields: fields{
				db: &mockDB{
					MockExec: func(ctx context.Context, q xsql.Query) error { return nil },
				},
			},
			args: args{
				mg: &v1alpha1.Extension{
					Spec: v1alpha1.ExtensionSpec{
						ForProvider: v1alpha1.ExtensionParameters{
							Version: new(string),
						},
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
			e := external{db: tc.fields.db}
			got, err := e.Update(tc.args.ctx, tc.args.mg)
			if diff := cmp.Diff(tc.want.err, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\ne.Update(...): -want error, +got error:\n%s\n", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.u, got); diff != "" {
				t.Errorf("\n%s\ne.Update(...): -want, +got:\n%s\n", tc.reason, diff)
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
		mg  *v1alpha1.Extension
	}

	cases := map[string]struct {
		reason string
		fields fields
		args   args
		want   error
	}{
		"ErrDropExtension": {
			reason: "Errors dropping a extension should be returned",
			fields: fields{
				db: &mockDB{
					MockExec: func(ctx context.Context, q xsql.Query) error {
						return errBoom
					},
				},
			},
			args: args{
				mg: &v1alpha1.Extension{},
			},
			want: errors.Wrap(errBoom, errDropExtension),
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

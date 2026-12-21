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

package database

import (
	"context"
	"database/sql"
	"os"
	"strings"
	"testing"

	"github.com/crossplane-contrib/provider-sql/apis/cluster/mysql/v1alpha1"
	"github.com/google/go-cmp/cmp"
	"github.com/pkg/errors"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/managed"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	"github.com/crossplane/crossplane-runtime/v2/pkg/test"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"

	"github.com/crossplane-contrib/provider-sql/pkg/clients/pool"
	"github.com/crossplane-contrib/provider-sql/pkg/clients/xsql"
)

type mockDB struct {
	MockExec                 func(ctx context.Context, q xsql.Query) error
	MockScan                 func(ctx context.Context, q xsql.Query, dest ...interface{}) error
	MockExecTx               func(ctx context.Context, ql []xsql.Query) error
	MockGetConnectionDetails func(username, password string) managed.ConnectionDetails
	MockGetServerVersion     func(ctx context.Context) (int, error)
}

func (m mockDB) ExecTx(ctx context.Context, ql []xsql.Query) error {
	return m.MockExecTx(ctx, ql)
}
func (m mockDB) Exec(ctx context.Context, q xsql.Query) error {
	return m.MockExec(ctx, q)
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
	nopUsage := func(ctx context.Context, mg resource.LegacyManaged) error { return nil }

	// Keep this real-signing test independent of the developer's AWS configuration.
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(key, "AWS_") {
			t.Setenv(key, "")
		}
	}
	for key, value := range map[string]string{
		"AWS_ACCESS_KEY_ID": "SYNTHETIC-TEST-KEY", "AWS_SECRET_ACCESS_KEY": "synthetic-test-secret",
		"AWS_SESSION_TOKEN": "synthetic-session", "AWS_REGION": "eu-central-1", "AWS_EC2_METADATA_DISABLED": "true",
		"AWS_CONFIG_FILE": os.DevNull, "AWS_SHARED_CREDENTIALS_FILE": os.DevNull,
		"AWS_PROFILE": "", "AWS_DEFAULT_PROFILE": "",
	} {
		t.Setenv(key, value)
	}

	type fields struct {
		kube  client.Client
		track func(context.Context, resource.LegacyManaged) error
		newDB func(creds map[string][]byte, tls *string, binlog *bool, cleartext bool, _ xsql.PasswordProvider, _ pool.Options) xsql.DB
	}

	type args struct {
		ctx context.Context
		mg  *v1alpha1.Database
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
				track: func(ctx context.Context, mg resource.LegacyManaged) error { return errBoom },
			},
			args: args{
				mg: &v1alpha1.Database{},
			},
			want: errors.Wrap(errBoom, errTrackPCUsage),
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
				mg: &v1alpha1.Database{
					Spec: v1alpha1.DatabaseSpec{
						ClusterManagedResourceSpec: xpv2.ClusterManagedResourceSpec{
							ProviderConfigReference: &xpv2.Reference{},
						},
					},
				},
			},
			want: errors.Wrap(errBoom, errGetPC),
		},
		"ErrMissingConnectionSecret": {
			reason: "An error should be returned if our ProviderConfig doesn't specify a connection secret",
			fields: fields{
				kube: &test.MockClient{
					// We call get to populate the Database struct, then again
					// to populate the (empty) ProviderConfig struct, resulting
					// in a ProviderConfig with a nil connection secret.
					MockGet: test.NewMockGetFn(nil),
				},
				track: nopUsage,
			},
			args: args{
				mg: &v1alpha1.Database{
					Spec: v1alpha1.DatabaseSpec{
						ClusterManagedResourceSpec: xpv2.ClusterManagedResourceSpec{
							ProviderConfigReference: &xpv2.Reference{},
						},
					},
				},
			},
			want: errors.New(errNoSecretRef),
		},
		"ErrGetConnectionSecret": {
			reason: "An error should be returned if we can't get our ProviderConfig's connection secret",
			fields: fields{
				kube: &test.MockClient{
					MockGet: test.NewMockGetFn(nil, func(obj client.Object) error {
						switch o := obj.(type) {
						case *v1alpha1.ProviderConfig:
							o.Spec.Credentials.ConnectionSecretRef = &xpv2.SecretReference{}
						case *corev1.Secret:
							return errBoom
						}
						return nil
					}),
				},
				track: nopUsage,
			},
			args: args{
				mg: &v1alpha1.Database{
					Spec: v1alpha1.DatabaseSpec{
						ClusterManagedResourceSpec: xpv2.ClusterManagedResourceSpec{
							ProviderConfigReference: &xpv2.Reference{},
						},
					},
				},
			},
			want: errors.Wrap(errBoom, errGetSecret),
		},
		"SuccessAWSIAMAuth": {
			reason: "When source is AWSIAMAuth, a token is injected as the password, cleartext is enabled and TLS is forced.",
			fields: fields{
				kube: &test.MockClient{
					MockGet: test.NewMockGetFn(nil, func(obj client.Object) error {
						switch o := obj.(type) {
						case *v1alpha1.ProviderConfig:
							o.Spec.Credentials.Source = v1alpha1.CredentialsSourceAWSIAMAuth
							o.Spec.Credentials.ConnectionSecretRef = &xpv2.SecretReference{Namespace: "ns", Name: "s"}
						case *corev1.Secret:
							o.Data = map[string][]byte{
								xpv2.CredentialsSecretEndpointKey: []byte("db.example.rds.amazonaws.com"),
								xpv2.CredentialsSecretPortKey:     []byte("3306"),
								xpv2.CredentialsSecretUserKey:     []byte("crossplane_admin"),
							}
						}
						return nil
					}),
				},
				track: nopUsage,
				newDB: func(creds map[string][]byte, tls *string, _ *bool, cleartext bool, password xsql.PasswordProvider, _ pool.Options) xsql.DB {
					if !cleartext {
						t.Error("expected cleartext=true for AWS IAM auth")
					}
					if password == nil {
						t.Fatal("missing per-connection password provider")
					}
					if got, err := password(context.Background()); err != nil || !strings.Contains(got, "X-Amz-Signature=") {
						t.Errorf("token: %q, %v", got, err)
					}
					if _, ok := creds[xpv2.CredentialsSecretPasswordKey]; ok {
						t.Error("token must not be cached in credentials")
					}
					if tls == nil || *tls != "true" {
						t.Errorf("expected verified TLS by default, got %v", tls)
					}
					return mockDB{}
				},
			},
			args: args{
				mg: &v1alpha1.Database{
					Spec: v1alpha1.DatabaseSpec{
						ClusterManagedResourceSpec: xpv2.ClusterManagedResourceSpec{
							ProviderConfigReference: &xpv2.Reference{},
						},
					},
				},
			},
			want: nil,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			e := &connector{kube: tc.fields.kube, track: tc.fields.track, newDB: tc.fields.newDB}
			if tc.args.ctx == nil {
				tc.args.ctx = context.Background()
			}
			_, err := e.Connect(tc.args.ctx, tc.args.mg)
			if diff := cmp.Diff(tc.want, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\ne.Connect(...): -want error, +got error:\n%s\n", tc.reason, diff)
			}
		})
	}
}

func ptrStr(s string) *string { return &s }

func mockScanRow(name, charset, collation string) func(ctx context.Context, q xsql.Query, dest ...interface{}) error {
	return func(ctx context.Context, q xsql.Query, dest ...interface{}) error {
		if len(dest) >= 3 {
			*dest[0].(*string) = name
			*dest[1].(*string) = charset
			*dest[2].(*string) = collation
		}
		return nil
	}
}

func TestObserve(t *testing.T) {
	errBoom := errors.New("boom")

	type fields struct {
		db xsql.DB
	}

	type args struct {
		ctx context.Context
		mg  *v1alpha1.Database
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
		"ErrNoDatabase": {
			reason: "We should return ResourceExists: false when no database is found",
			fields: fields{
				db: mockDB{
					MockScan: func(ctx context.Context, q xsql.Query, dest ...interface{}) error { return sql.ErrNoRows },
				},
			},
			args: args{
				mg: &v1alpha1.Database{},
			},
			want: want{
				o: managed.ExternalObservation{ResourceExists: false},
			},
		},
		"ErrSelectDatabase": {
			reason: "We should return any errors encountered while trying to select the database",
			fields: fields{
				db: mockDB{
					MockScan: func(ctx context.Context, q xsql.Query, dest ...interface{}) error { return errBoom },
				},
			},
			args: args{
				mg: &v1alpha1.Database{},
			},
			want: want{
				err: errors.Wrap(errBoom, errSelectDB),
			},
		},
		"Success": {
			reason: "We should return no error if we can successfully select our database",
			fields: fields{
				db: mockDB{
					MockScan: mockScanRow("testdb", "utf8mb4", "utf8mb4_bin"),
				},
			},
			args: args{
				mg: &v1alpha1.Database{},
			},
			want: want{
				o: managed.ExternalObservation{
					ResourceExists:          true,
					ResourceUpToDate:        true,
					ResourceLateInitialized: true,
				},
				err: nil,
			},
		},
		"SuccessUpToDate": {
			reason: "ResourceUpToDate should be true when desired charset/collation match the observed values",
			fields: fields{
				db: mockDB{
					MockScan: mockScanRow("testdb", "utf8mb4", "utf8mb4_bin"),
				},
			},
			args: args{
				mg: &v1alpha1.Database{
					Spec: v1alpha1.DatabaseSpec{
						ForProvider: v1alpha1.DatabaseParameters{
							DefaultCharacterSet: ptrStr("utf8mb4"),
							DefaultCollation:    ptrStr("utf8mb4_bin"),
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
		"SuccessNotUpToDate": {
			reason: "ResourceUpToDate should be false when desired charset differs from the observed value",
			fields: fields{
				db: mockDB{
					MockScan: mockScanRow("testdb", "latin1", "latin1_swedish_ci"),
				},
			},
			args: args{
				mg: &v1alpha1.Database{
					Spec: v1alpha1.DatabaseSpec{
						ForProvider: v1alpha1.DatabaseParameters{
							DefaultCharacterSet: ptrStr("utf8mb4"),
							DefaultCollation:    ptrStr("utf8mb4_bin"),
						},
					},
				},
			},
			want: want{
				o: managed.ExternalObservation{
					ResourceExists:          true,
					ResourceUpToDate:        false,
					ResourceLateInitialized: false,
				},
				err: nil,
			},
		},
		"SuccessLateInitAfterFieldRemoval": {
			reason: "When charset/collation are removed from spec, observed values should be late-initialized back and resource stays up to date",
			fields: fields{
				db: mockDB{
					MockScan: mockScanRow("testdb", "utf8mb4", "utf8mb4_bin"),
				},
			},
			args: args{
				mg: &v1alpha1.Database{
					Spec: v1alpha1.DatabaseSpec{
						ForProvider: v1alpha1.DatabaseParameters{},
					},
				},
			},
			want: want{
				o: managed.ExternalObservation{
					ResourceExists:          true,
					ResourceUpToDate:        true,
					ResourceLateInitialized: true,
				},
				err: nil,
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

func TestCreate(t *testing.T) {
	errBoom := errors.New("boom")

	type fields struct {
		db xsql.DB
	}

	type args struct {
		ctx context.Context
		mg  *v1alpha1.Database
	}

	type want struct {
		c     managed.ExternalCreation
		err   error
		query string
	}

	cases := map[string]struct {
		reason string
		fields fields
		args   args
		want   want
	}{
		"ErrExec": {
			reason: "Any errors encountered while creating the database should be returned",
			fields: fields{
				db: &mockDB{
					MockExec: func(ctx context.Context, q xsql.Query) error { return errBoom },
				},
			},
			args: args{
				mg: &v1alpha1.Database{},
			},
			want: want{
				err: errors.Wrap(errBoom, errCreateDB),
			},
		},
		"Success": {
			reason: "No error should be returned when we successfully create a database",
			fields: fields{
				db: &mockDB{
					MockExec: func(ctx context.Context, q xsql.Query) error { return nil },
				},
			},
			args: args{
				mg: &v1alpha1.Database{},
			},
			want: want{
				err: nil,
			},
		},
		"SuccessWithCharsetAndCollation": {
			reason: "The CREATE statement should include CHARACTER SET and COLLATE when specified",
			fields: fields{
				db: &mockDB{
					MockExec: func(ctx context.Context, q xsql.Query) error { return nil },
				},
			},
			args: args{
				mg: &v1alpha1.Database{
					Spec: v1alpha1.DatabaseSpec{
						ForProvider: v1alpha1.DatabaseParameters{
							DefaultCharacterSet: ptrStr("utf8mb4"),
							DefaultCollation:    ptrStr("utf8mb4_bin"),
						},
					},
				},
			},
			want: want{
				err:   nil,
				query: "CREATE DATABASE `` CHARACTER SET 'utf8mb4' COLLATE 'utf8mb4_bin'",
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var lastQuery string
			if tc.want.query != "" {
				origDB := tc.fields.db.(*mockDB)
				origExec := origDB.MockExec
				origDB.MockExec = func(ctx context.Context, q xsql.Query) error {
					lastQuery = q.String
					return origExec(ctx, q)
				}
			}
			e := external{db: tc.fields.db}
			got, err := e.Create(tc.args.ctx, tc.args.mg)
			if diff := cmp.Diff(tc.want.err, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\ne.Create(...): -want error, +got error:\n%s\n", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.c, got); diff != "" {
				t.Errorf("\n%s\ne.Create(...): -want, +got:\n%s\n", tc.reason, diff)
			}
			if tc.want.query != "" {
				if diff := cmp.Diff(tc.want.query, lastQuery); diff != "" {
					t.Errorf("\n%s\ne.Create(...): -want query, +got query:\n%s\n", tc.reason, diff)
				}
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
		ctx context.Context
		mg  *v1alpha1.Database
	}

	type want struct {
		u     managed.ExternalUpdate
		err   error
		query string
	}

	cases := map[string]struct {
		reason string
		fields fields
		args   args
		want   want
	}{
		"ErrExec": {
			reason: "Any errors encountered while updating the database should be returned",
			fields: fields{
				db: &mockDB{
					MockExec: func(ctx context.Context, q xsql.Query) error { return errBoom },
				},
			},
			args: args{
				mg: &v1alpha1.Database{
					Spec: v1alpha1.DatabaseSpec{
						ForProvider: v1alpha1.DatabaseParameters{
							DefaultCharacterSet: ptrStr("utf8mb4"),
						},
					},
				},
			},
			want: want{
				err: errors.Wrap(errBoom, errUpdateDB),
			},
		},
		"SuccessWithCharsetAndCollation": {
			reason: "The ALTER statement should include CHARACTER SET and COLLATE when specified",
			fields: fields{
				db: &mockDB{
					MockExec: func(ctx context.Context, q xsql.Query) error { return nil },
				},
			},
			args: args{
				mg: &v1alpha1.Database{
					Spec: v1alpha1.DatabaseSpec{
						ForProvider: v1alpha1.DatabaseParameters{
							DefaultCharacterSet: ptrStr("utf8mb4"),
							DefaultCollation:    ptrStr("utf8mb4_bin"),
						},
					},
				},
			},
			want: want{
				err:   nil,
				query: "ALTER DATABASE `` CHARACTER SET 'utf8mb4' COLLATE 'utf8mb4_bin'",
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var lastQuery string
			if tc.want.query != "" {
				origDB := tc.fields.db.(*mockDB)
				origExec := origDB.MockExec
				origDB.MockExec = func(ctx context.Context, q xsql.Query) error {
					lastQuery = q.String
					return origExec(ctx, q)
				}
			}
			e := external{db: tc.fields.db}
			got, err := e.Update(tc.args.ctx, tc.args.mg)
			if diff := cmp.Diff(tc.want.err, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\ne.Update(...): -want error, +got error:\n%s\n", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.u, got); diff != "" {
				t.Errorf("\n%s\ne.Update(...): -want, +got:\n%s\n", tc.reason, diff)
			}
			if tc.want.query != "" {
				if diff := cmp.Diff(tc.want.query, lastQuery); diff != "" {
					t.Errorf("\n%s\ne.Update(...): -want query, +got query:\n%s\n", tc.reason, diff)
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
		mg  *v1alpha1.Database
	}

	cases := map[string]struct {
		reason string
		fields fields
		args   args
		want   error
	}{
		"ErrDropDB": {
			reason: "Errors dropping a database should be returned",
			fields: fields{
				db: &mockDB{
					MockExec: func(ctx context.Context, q xsql.Query) error {
						return errBoom
					},
				},
			},
			args: args{
				mg: &v1alpha1.Database{},
			},
			want: errors.Wrap(errBoom, errDropDB),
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

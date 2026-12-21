/*
Copyright 2026 The Crossplane Authors.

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

package mysql

import (
	"context"
	"testing"

	"github.com/crossplane-contrib/provider-sql/pkg/clients/pool"
	"github.com/crossplane-contrib/provider-sql/pkg/clients/xsql"

	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
)

func TestPoolKey(t *testing.T) {
	creds := map[string][]byte{
		xpv2.CredentialsSecretEndpointKey: []byte("db.example.com"),
		xpv2.CredentialsSecretPortKey:     []byte("3306"),
		xpv2.CredentialsSecretUserKey:     []byte("user"),
	}
	opts := pool.Options{Config: pool.Default}
	iam := pool.Options{Config: pool.Default, Identity: "aws-iam\x00eu-west-1"}
	token := func(context.Context) (string, error) { return "token", nil }
	tlsMode := tlsVerify
	db := func(c xsql.DB) any {
		d, err := c.(mySQLDB).db()
		if err != nil {
			t.Fatal(err)
		}
		return d
	}

	static := db(New(creds, &tlsMode, nil, false, opts))
	if db(New(creds, &tlsMode, nil, false, opts)) != static {
		t.Error("clients with the same settings should share a pool")
	}
	if db(NewWithPasswordProvider(creds, &tlsMode, nil, false, token, iam)) == static {
		t.Error("a client that signs in with IAM should not share a pool with one that uses the stored password")
	}
	other := pool.Options{Config: pool.Default, Identity: "aws-iam\x00eu-central-1"}
	if db(NewWithPasswordProvider(creds, &tlsMode, nil, false, token, iam)) == db(NewWithPasswordProvider(creds, &tlsMode, nil, false, token, other)) {
		t.Error("clients that sign IAM tokens for different regions should not share a pool")
	}
}

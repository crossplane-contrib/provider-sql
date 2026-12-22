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

package postgresql

import (
	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/crossplane/crossplane-runtime/v2/pkg/controller"

	"github.com/crossplane-contrib/provider-sql/pkg/controller/namespaced/postgresql/config"
	"github.com/crossplane-contrib/provider-sql/pkg/controller/namespaced/postgresql/database"
	"github.com/crossplane-contrib/provider-sql/pkg/controller/namespaced/postgresql/default_privileges"
	"github.com/crossplane-contrib/provider-sql/pkg/controller/namespaced/postgresql/extension"
	"github.com/crossplane-contrib/provider-sql/pkg/controller/namespaced/postgresql/grant"
	"github.com/crossplane-contrib/provider-sql/pkg/controller/namespaced/postgresql/role"
	"github.com/crossplane-contrib/provider-sql/pkg/controller/namespaced/postgresql/schema"
	"github.com/crossplane-contrib/provider-sql/pkg/controller/setup"
)

// Setup creates all PostgreSQL controllers with the supplied logger and adds
// them to the supplied manager.
func Setup(mgr ctrl.Manager, o controller.Options, po setup.ProviderOptions) error {
	for _, setup := range []func(ctrl.Manager, controller.Options, setup.ProviderOptions) error{
		config.Setup,
		database.Setup,
		role.Setup,
		grant.Setup,
		extension.Setup,
		schema.Setup,
		default_privileges.Setup,
	} {
		if err := setup(mgr, o, po); err != nil {
			return err
		}
	}
	return nil
}

// SetupGated creates all PostgreSQL controllers and adds them to the supplied manager.
// Each controller starts once its CRDs are available.
func SetupGated(mgr ctrl.Manager, o controller.Options, po setup.ProviderOptions) error {
	for _, setup := range []func(ctrl.Manager, controller.Options, setup.ProviderOptions) error{
		config.SetupGated,
		database.SetupGated,
		role.SetupGated,
		grant.SetupGated,
		extension.SetupGated,
		schema.SetupGated,
		default_privileges.SetupGated,
	} {
		if err := setup(mgr, o, po); err != nil {
			return err
		}
	}
	return nil
}

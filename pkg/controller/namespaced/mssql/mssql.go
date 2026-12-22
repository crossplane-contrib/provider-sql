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

package mssql

import (
	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/crossplane/crossplane-runtime/v2/pkg/controller"

	"github.com/crossplane-contrib/provider-sql/pkg/controller/namespaced/mssql/config"
	"github.com/crossplane-contrib/provider-sql/pkg/controller/namespaced/mssql/database"
	"github.com/crossplane-contrib/provider-sql/pkg/controller/namespaced/mssql/grant"
	"github.com/crossplane-contrib/provider-sql/pkg/controller/namespaced/mssql/user"
	"github.com/crossplane-contrib/provider-sql/pkg/controller/setup"
)

// Setup creates all MSSQL controllers with the supplied logger and adds
// them to the supplied manager.
func Setup(mgr ctrl.Manager, o controller.Options, po setup.ProviderOptions) error {
	for _, setup := range []func(ctrl.Manager, controller.Options, setup.ProviderOptions) error{
		config.Setup,
		database.Setup,
		user.Setup,
		grant.Setup,
	} {
		if err := setup(mgr, o, po); err != nil {
			return err
		}
	}
	return nil
}

// SetupGated creates all MSSQL controllers and adds them to the supplied manager.
// Each controller starts once its CRDs are available.
func SetupGated(mgr ctrl.Manager, o controller.Options, po setup.ProviderOptions) error {
	for _, setup := range []func(ctrl.Manager, controller.Options, setup.ProviderOptions) error{
		config.SetupGated,
		database.SetupGated,
		user.SetupGated,
		grant.SetupGated,
	} {
		if err := setup(mgr, o, po); err != nil {
			return err
		}
	}
	return nil
}

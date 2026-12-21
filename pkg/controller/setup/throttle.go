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

package setup

import (
	"context"
	"time"

	"github.com/crossplane/crossplane-runtime/v2/pkg/ratelimiter"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

// Throttle wraps r so every reconcile first waits for a token from the shared bucket l,
// which caps reconciles per second across all controllers that share it.
//
// It replaces ratelimiter.NewReconciler, which returns RequeueAfter with a nil error when the bucket is empty.
// controller-runtime treats that as a success and Forgets the item,
// so a failing resource's backoff restarts at 1s on every throttled attempt (see #510 and #529).
// Waiting here instead hands r's result, error included, back to controller-runtime unchanged,
// and the per-item exponential backoff keeps growing.
func Throttle(r reconcile.Reconciler, l ratelimiter.RateLimiter) reconcile.Reconciler {
	return reconcile.Func(func(ctx context.Context, req reconcile.Request) (reconcile.Result, error) {
		// A bucket limiter ignores the item; When reserves a token and returns how long to wait for it.
		if d := l.When(req.String()); d > 0 {
			t := time.NewTimer(d)
			defer t.Stop()
			select {
			case <-ctx.Done():
				return reconcile.Result{}, ctx.Err()
			case <-t.C:
			}
		}
		return r.Reconcile(ctx, req)
	})
}

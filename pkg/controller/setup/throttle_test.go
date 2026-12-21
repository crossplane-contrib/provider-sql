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
	"errors"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

// fixedDelay is a limiter whose every token is available after d.
type fixedDelay struct{ d time.Duration }

func (f fixedDelay) When(string) time.Duration { return f.d }
func (fixedDelay) Forget(string)               {}
func (fixedDelay) NumRequeues(string) int      { return 0 }

func TestThrottle(t *testing.T) {
	t.Parallel()

	errBoom := errors.New("boom")
	req := reconcile.Request{}
	req.Name = "role"

	t.Run("PassesResultAndErrorThrough", func(t *testing.T) {
		t.Parallel()

		want := reconcile.Result{RequeueAfter: time.Minute}
		r := Throttle(reconcile.Func(func(context.Context, reconcile.Request) (reconcile.Result, error) {
			return want, errBoom
		}), fixedDelay{})

		got, err := r.Reconcile(t.Context(), req)
		if !errors.Is(err, errBoom) {
			t.Errorf("Reconcile() error = %v, want %v", err, errBoom)
		}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("Reconcile() result -want, +got:\n%s", diff)
		}
	})

	t.Run("WaitsForTokenBeforeReconciling", func(t *testing.T) {
		t.Parallel()

		const delay = 50 * time.Millisecond
		start := time.Now()
		var calledAfter time.Duration
		r := Throttle(reconcile.Func(func(context.Context, reconcile.Request) (reconcile.Result, error) {
			calledAfter = time.Since(start)
			return reconcile.Result{}, nil
		}), fixedDelay{d: delay})

		if _, err := r.Reconcile(t.Context(), req); err != nil {
			t.Fatalf("Reconcile() error = %v", err)
		}
		if calledAfter < delay {
			t.Errorf("inner reconciler ran after %s, want at least %s", calledAfter, delay)
		}
	})

	t.Run("StopsWaitingWhenContextIsDone", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		called := false
		r := Throttle(reconcile.Func(func(context.Context, reconcile.Request) (reconcile.Result, error) {
			called = true
			return reconcile.Result{}, nil
		}), fixedDelay{d: time.Hour})

		if _, err := r.Reconcile(ctx, req); !errors.Is(err, context.Canceled) {
			t.Errorf("Reconcile() error = %v, want %v", err, context.Canceled)
		}
		if called {
			t.Error("inner reconciler must not run without a token")
		}
	})
}

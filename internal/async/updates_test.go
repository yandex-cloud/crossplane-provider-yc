/*
Copyright 2026 YANDEX LLC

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

package async

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/managed"
	xpresource "github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	xpfake "github.com/crossplane/crossplane-runtime/v2/pkg/resource/fake"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	"github.com/crossplane/upjet/v2/pkg/resource"
	tferrors "github.com/crossplane/upjet/v2/pkg/terraform/errors"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	cluster "github.com/yandex-cloud/crossplane-provider-yc/apis/cluster/mdb/v1alpha1"
	namespaced "github.com/yandex-cloud/crossplane-provider-yc/apis/namespaced/mdb/v1alpha1"
)

func newKafkaClient(t *testing.T, user xpresource.Managed) client.WithWatch {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := cluster.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := namespaced.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	user.SetName("test-user")
	user.SetGeneration(1)
	kube := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(user).WithObjects(user).Build()
	if err := kube.Get(t.Context(), client.ObjectKeyFromObject(user), user); err != nil {
		t.Fatal(err)
	}
	return kube
}

func TestKafkaUserUpdate(t *testing.T) {
	for _, tc := range []struct {
		name   string
		user   xpresource.Managed
		result error
	}{
		{"SuccessAfterSuccess", &cluster.KafkaUser{}, nil},
		{"NamespacedSuccessAfterSuccess", &namespaced.KafkaUser{ObjectMeta: metav1.ObjectMeta{Namespace: "default"}}, nil},
		{"Failure", &cluster.KafkaUser{}, tferrors.NewApplyFailed(nil)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			user := tc.user
			previous := metav1.NewTime(time.Unix(100, 0))
			for _, c := range []xpv2.Condition{
				resource.AsyncOperationFinishedCondition(), resource.LastAsyncOperationCondition(nil),
				xpv2.Available(), xpv2.ReconcileSuccess(),
			} {
				c.LastTransitionTime = previous
				user.SetConditions(c)
			}
			kube := newKafkaClient(t, user)
			key := client.ObjectKeyFromObject(user)
			callbacks := NewUpdates(kube, kube, nil, nil)
			// Rotating the Secret starts an update without changing the KafkaUser generation.
			external := managed.ExternalClientFns{UpdateFn: func(ctx context.Context, mg xpresource.Managed) (managed.ExternalUpdate, error) {
				current := mg.DeepCopyObject().(xpresource.Managed)
				if err := kube.Get(ctx, key, current); err != nil {
					t.Fatal(err)
				}
				if got := current.GetCondition(resource.TypeAsyncOperation); !got.Equal(resource.AsyncOperationOngoingCondition()) {
					t.Errorf("during update: AsyncOperation = %+v", got)
				}
				if got := current.GetCondition(resource.TypeLastAsyncOperation); got.Status != corev1.ConditionUnknown || got.Reason != resource.ReasonOngoing {
					t.Errorf("during update: LastAsyncOperation = %+v", got)
				}
				return managed.ExternalUpdate{}, nil
			}}
			ec := &updateClient{ExternalClient: external, updates: callbacks}
			if _, err := ec.Update(ctx, user); err != nil {
				t.Fatal(err)
			}
			// The reconciler writes status after Update. Its resource version must be current.
			if err := kube.Status().Update(ctx, user); err != nil {
				t.Fatal(err)
			}
			if err := callbacks.Update(key, false)(tc.result, ctx); err != nil {
				t.Fatal(err)
			}
			if err := kube.Get(ctx, key, user); err != nil {
				t.Fatal(err)
			}
			for _, want := range []xpv2.Condition{resource.AsyncOperationFinishedCondition(), resource.LastAsyncOperationCondition(tc.result)} {
				got := user.GetCondition(want.Type)
				if !got.Equal(want) || !got.LastTransitionTime.After(previous.Time) {
					t.Errorf("after update: got %+v, want fresh %s/%s", got, want.Type, want.Reason)
				}
			}
			if got := user.GetCondition(xpv2.TypeReady); !got.LastTransitionTime.Equal(&previous) {
				t.Errorf("Ready changed: %+v", got)
			}
		})
	}
}

func TestUpdateStartFailure(t *testing.T) {
	ctx := t.Context()
	user := &cluster.KafkaUser{}
	user.SetConditions(resource.AsyncOperationFinishedCondition(), resource.LastAsyncOperationCondition(nil))
	kube := newKafkaClient(t, user)
	startErr := errors.New("cannot start apply")
	started := false
	external := managed.ExternalClientFns{UpdateFn: func(context.Context, xpresource.Managed) (managed.ExternalUpdate, error) {
		started = true
		return managed.ExternalUpdate{}, startErr
	}}
	ec := &updateClient{ExternalClient: external, updates: NewUpdates(kube, kube, nil, nil)}
	stale := user.DeepCopy()
	user.SetLabels(map[string]string{"version": "new"})
	if err := kube.Update(ctx, user); err != nil {
		t.Fatal(err)
	}
	if _, err := ec.Update(ctx, stale); !apierrors.IsConflict(err) || started {
		t.Fatalf("stale update: err = %v, started = %t", err, started)
	}
	if !stale.GetCondition(resource.TypeLastAsyncOperation).Equal(resource.LastAsyncOperationCondition(nil)) {
		t.Fatal("a rejected status write changed the previous result")
	}
	if _, err := ec.Update(ctx, user); !errors.Is(err, startErr) {
		t.Fatalf("got %v, want %v", err, startErr)
	}
	if got := user.GetCondition(resource.TypeLastAsyncOperation); got.Reason != resource.ReasonAsyncUpdateFailure {
		t.Errorf("failed start: LastAsyncOperation = %+v", got)
	}
	if !user.GetCondition(resource.TypeAsyncOperation).Equal(resource.AsyncOperationFinishedCondition()) {
		t.Fatal("failed start left the update running")
	}
}

func TestUpdateCallbackConflict(t *testing.T) {
	ctx := t.Context()
	user := &cluster.KafkaUser{}
	kube := newKafkaClient(t, user)
	key := client.ObjectKeyFromObject(user)
	reads := 0
	concurrent := interceptor.NewClient(kube, interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if err := c.Get(ctx, key, obj, opts...); err != nil {
				return err
			}
			reads++
			if reads == 1 {
				// Simulate the reconciler winning the first status write.
				current := obj.(*cluster.KafkaUser).DeepCopy()
				current.SetConditions(xpv2.Available())
				return c.Status().Update(ctx, current)
			}
			return nil
		},
	})
	callbacks := NewUpdates(kube, concurrent, nil, nil)
	ec := &updateClient{ExternalClient: &managed.NopClient{}, updates: callbacks}
	if _, err := ec.Update(ctx, user); err != nil {
		t.Fatal(err)
	}
	if err := callbacks.Update(key, false)(nil, ctx); err != nil {
		t.Fatal(err)
	}
	if err := kube.Get(ctx, key, user); err != nil {
		t.Fatal(err)
	}
	if reads != 2 || !user.GetCondition(xpv2.TypeReady).Equal(xpv2.Available()) ||
		!user.GetCondition(resource.TypeLastAsyncOperation).Equal(resource.LastAsyncOperationCondition(nil)) {
		t.Fatalf("got %d reads and conditions %+v", reads, user.Status.Conditions)
	}
}

func TestSupersededCallback(t *testing.T) {
	ctx := t.Context()
	user := &cluster.KafkaUser{}
	kube := newKafkaClient(t, user)
	key := client.ObjectKeyFromObject(user)
	callbacks := NewUpdates(kube, kube, nil, nil)
	ec := &updateClient{ExternalClient: &managed.NopClient{}, updates: callbacks}
	if _, err := ec.Update(ctx, user); err != nil {
		t.Fatal(err)
	}
	first := callbacks.Update(key, true)
	// The workspace can accept another rotation before the first callback returns.
	if _, err := ec.Update(ctx, user); err != nil {
		t.Fatal(err)
	}
	second := callbacks.Update(key, true)
	if err := first(nil, ctx); err != nil {
		t.Fatal(err)
	}
	if err := kube.Get(ctx, key, user); err != nil {
		t.Fatal(err)
	}
	if !user.GetCondition(resource.TypeAsyncOperation).Equal(resource.AsyncOperationOngoingCondition()) ||
		user.GetCondition(resource.TypeLastAsyncOperation).Status != corev1.ConditionUnknown {
		t.Fatalf("first callback completed the second rotation: %+v", user.Status.Conditions)
	}
	if err := second(tferrors.NewApplyFailed(nil), ctx); err != nil {
		t.Fatal(err)
	}
	if err := kube.Get(ctx, key, user); err != nil {
		t.Fatal(err)
	}
	if got := user.GetCondition(resource.TypeLastAsyncOperation); got.Reason != resource.ReasonApplyFailure {
		t.Errorf("second callback: %+v", got)
	}
}

func TestUpdateTimeout(t *testing.T) {
	ctx := t.Context()
	user := &cluster.KafkaUser{}
	kube := newKafkaClient(t, user)
	key := client.ObjectKeyFromObject(user)
	// A cached read would still return the pre-update object.
	stale := fake.NewClientBuilder().WithScheme(kube.Scheme()).WithObjects(user).Build()
	cached := interceptor.NewClient(kube, interceptor.Funcs{Get: func(ctx context.Context, _ client.WithWatch, k client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
		return stale.Get(ctx, k, obj, opts...)
	}})
	live := interceptor.NewClient(kube, interceptor.Funcs{Get: func(ctx context.Context, c client.WithWatch, k client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		return c.Get(ctx, k, obj, opts...)
	}})
	callbacks := NewUpdates(cached, live, nil, nil)
	ec := &updateClient{ExternalClient: &managed.NopClient{}, updates: callbacks}
	if _, err := ec.Update(ctx, user); err != nil {
		t.Fatal(err)
	}
	expired, cancel := context.WithTimeout(ctx, 0)
	defer cancel()
	if err := callbacks.Update(key, true)(tferrors.NewApplyFailed(nil), expired); err != nil {
		t.Fatal(err)
	}
	if err := kube.Get(ctx, key, user); err != nil {
		t.Fatal(err)
	}
	if got := user.GetCondition(resource.TypeLastAsyncOperation); got.Reason != resource.ReasonApplyFailure {
		t.Errorf("timeout result: %+v", got)
	}
}

func TestRecoverCallback(t *testing.T) {
	for _, tc := range []struct {
		name    string
		deleted bool
	}{
		{"MissingSecret", false},
		{"OrphanDeleted", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			user := &cluster.KafkaUser{}
			kube := newKafkaClient(t, user)
			key := client.ObjectKeyFromObject(user)
			unavailable := errors.New("API unavailable")
			failing := interceptor.NewClient(kube, interceptor.Funcs{Get: func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
				return unavailable
			}})
			callbacks := NewUpdates(kube, failing, nil, nil)
			ec := &updateClient{ExternalClient: &managed.NopClient{}, updates: callbacks}
			if _, err := ec.Update(ctx, user); err != nil {
				t.Fatal(err)
			}
			if err := callbacks.Update(key, true)(nil, ctx); !errors.Is(err, unavailable) {
				t.Fatalf("expected API failure, got %v", err)
			}
			if tc.deleted {
				if err := kube.Delete(ctx, user); err != nil {
					t.Fatal(err)
				}
			}
			// A missing Secret or deleted object prevents Observe from running.
			missingSecret := errors.New("missing Secret")
			next := callbacks.WithRecovery(reconcile.Func(func(ctx context.Context, req reconcile.Request) (reconcile.Result, error) {
				if callbacks.lookup(req.NamespacedName) != nil {
					t.Fatal("attempt retained after recovery")
				}
				if tc.deleted {
					return reconcile.Result{}, nil
				}
				if err := kube.Get(ctx, req.NamespacedName, user); err != nil {
					t.Fatal(err)
				}
				if !user.GetCondition(resource.TypeLastAsyncOperation).Equal(resource.LastAsyncOperationCondition(nil)) {
					t.Fatalf("result not recovered before Connect: %+v", user.Status.Conditions)
				}
				return reconcile.Result{}, missingSecret
			}))
			req := reconcile.Request{NamespacedName: key}
			if _, err := next.Reconcile(ctx, req); !errors.Is(err, unavailable) {
				t.Fatalf("expected retry while API unavailable, got %v", err)
			}
			callbacks.reader = kube
			_, err := next.Reconcile(ctx, req)
			if tc.deleted && err != nil || !tc.deleted && !errors.Is(err, missingSecret) {
				t.Errorf("unexpected reconcile error: %v", err)
			}
		})
	}
}

func TestLostUpdateAfterRestart(t *testing.T) {
	ctx := t.Context()
	user := &cluster.KafkaUser{}
	kube := newKafkaClient(t, user)
	ec := &updateClient{ExternalClient: &managed.NopClient{}, updates: NewUpdates(kube, kube, nil, nil)}
	if _, err := ec.Update(ctx, user); err != nil {
		t.Fatal(err)
	}
	if err := ec.updates.Initialize(ctx, user); err != nil {
		t.Fatal(err)
	}
	if got := user.GetCondition(resource.TypeLastAsyncOperation); got.Reason != resource.ReasonOngoing {
		t.Fatalf("active update: %+v", got)
	}
	// Neither Observe-only import nor a missing resource marks the operation
	// finished. Recovery must not depend on these paths updating the status.
	restarted := NewUpdates(kube, kube, nil, nil)
	if err := restarted.Initialize(ctx, user); err != nil {
		t.Fatal(err)
	}
	if got := user.GetCondition(resource.TypeLastAsyncOperation); got.Reason != "ResultUnavailable" || got.Status != corev1.ConditionUnknown {
		t.Errorf("unknown outcome: %+v", got)
	}
	if got := user.GetCondition(resource.TypeAsyncOperation); !got.Equal(resource.AsyncOperationFinishedCondition()) {
		t.Errorf("orphaned update: %+v", got)
	}
}

func TestRestartWithMissingClusterReference(t *testing.T) {
	ctx := t.Context()
	user := &cluster.KafkaUser{}
	id, always := "cluster-id", xpv2.ResolvePolicyAlways
	user.Spec.ForProvider.ClusterID = &id
	user.Spec.ForProvider.ClusterIDRef = &xpv2.Reference{Name: "removed", Policy: &xpv2.Policy{Resolve: &always}}
	user.SetManagementPolicies(xpv2.ManagementPolicies{xpv2.ManagementActionAll})
	kube := newKafkaClient(t, user)
	ec := &updateClient{ExternalClient: &managed.NopClient{}, updates: NewUpdates(kube, kube, nil, nil)}
	if _, err := ec.Update(ctx, user); err != nil {
		t.Fatal(err)
	}

	mgr := &xpfake.Manager{Client: kube, Scheme: kube.Scheme()}
	restarted := NewUpdates(kube, kube, nil, nil)
	r := managed.NewReconciler(mgr, xpresource.ManagedKind(cluster.KafkaUser_GroupVersionKind),
		managed.WithManagementPolicies(), managed.WithInitializers(restarted),
		restarted.WithConnector(managed.ExternalConnectorFn(func(context.Context, xpresource.Managed) (managed.ExternalClient, error) {
			t.Fatal("reference resolution should fail before Connect")
			return nil, nil
		})))
	key := client.ObjectKeyFromObject(user)
	if _, err := restarted.WithRecovery(r).Reconcile(ctx, reconcile.Request{NamespacedName: key}); err != nil {
		t.Fatal(err)
	}
	if err := kube.Get(ctx, key, user); err != nil {
		t.Fatal(err)
	}
	if got := user.GetCondition(resource.TypeLastAsyncOperation); got.Reason != "ResultUnavailable" || got.Status != corev1.ConditionUnknown {
		t.Errorf("unknown outcome with broken reference: %+v", user.Status.Conditions)
	}
}

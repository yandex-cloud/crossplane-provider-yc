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

// Package async tracks Terraform CLI updates that can finish between polls.
package async

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/managed"
	xpresource "github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	"github.com/crossplane/upjet/v2/pkg/controller"
	"github.com/crossplane/upjet/v2/pkg/controller/handler"
	"github.com/crossplane/upjet/v2/pkg/resource"
	"github.com/crossplane/upjet/v2/pkg/terraform"
	tferrors "github.com/crossplane/upjet/v2/pkg/terraform/errors"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

// Updates tracks Terraform CLI updates for a single controller. Create and
// destroy still use the standard Upjet callbacks.
type Updates struct {
	controller.CallbackProvider
	kube   client.Client
	reader client.Reader
	events *handler.EventHandler
	active sync.Map // client.ObjectKey -> *attempt
}

type attempt struct {
	user    xpresource.Managed
	pending xpv2.Condition
	result  atomic.Pointer[completion]
}

type completion struct {
	last, finished, synced xpv2.Condition
}

// NewUpdates uses the API reader for completion because the informer may
// still be serving the resource version from before the update.
func NewUpdates(kube client.Client, reader client.Reader, callbacks controller.CallbackProvider, events *handler.EventHandler) *Updates {
	return &Updates{CallbackProvider: callbacks, kube: kube, reader: reader, events: events}
}

// WithConnector records the start of an asynchronous Terraform CLI update.
func (u *Updates) WithConnector(connector managed.ExternalConnector) managed.ReconcilerOption {
	connect := func(ctx context.Context, mg xpresource.Managed) (managed.ExternalClient, error) {
		external, err := connector.Connect(ctx, mg)
		if err != nil {
			return nil, err
		}
		return &updateClient{ExternalClient: external, updates: u}, nil
	}
	return managed.WithExternalConnector(managed.ExternalConnectorFn(connect))
}

type updateClient struct {
	managed.ExternalClient
	updates *Updates
}

func (c *updateClient) Update(ctx context.Context, mg xpresource.Managed) (managed.ExternalUpdate, error) {
	// Upjet first reports Ongoing on the next Observe. If ApplyAsync finishes
	// before then, Crossplane sees the same result and keeps both timestamps.
	ongoing := resource.AsyncOperationOngoingCondition()
	pending := ongoing
	pending.Type = resource.TypeLastAsyncOperation
	pending.Status = corev1.ConditionUnknown
	// Secret rotations can share a generation and even a timestamp. The
	// resource version of the successful precondition write is unique.
	pending.Message = "Updating from resource version " + mg.GetResourceVersion()

	// Persist the transition before starting Terraform. On conflict the
	// reconciler must keep the previous conditions and retry the update.
	starting := mg.DeepCopyObject().(xpresource.Managed)
	starting.SetConditions(ongoing, pending)
	if err := c.updates.kube.Status().Update(ctx, starting); err != nil {
		return managed.ExternalUpdate{}, fmt.Errorf("mark async update in progress: %w", err)
	}
	mg.SetResourceVersion(starting.GetResourceVersion())
	mg.SetConditions(ongoing, pending)

	key := client.ObjectKeyFromObject(mg)
	op := &attempt{user: starting, pending: pending}
	c.updates.active.Store(key, op)
	update, err := c.ExternalClient.Update(ctx, mg)
	if err != nil {
		c.updates.active.CompareAndDelete(key, op)
		// No callback will run if Terraform could not start.
		mg.SetConditions(
			resource.AsyncOperationFinishedCondition(),
			resource.LastAsyncOperationCondition(tferrors.NewAsyncUpdateFailed(err)),
		)
	}
	return update, err
}

// WithRecovery retries failed writes before the managed reconciler can exit
// early, e.g. on deletion, a missing Secret or an invalid ProviderConfig.
func (u *Updates) WithRecovery(next reconcile.Reconciler) reconcile.Reconciler {
	return reconcile.Func(func(ctx context.Context, req reconcile.Request) (reconcile.Result, error) {
		key := req.NamespacedName
		if op := u.lookup(key); op != nil {
			if result := op.result.Load(); result != nil {
				if err := u.finish(ctx, key, op, result); err != nil {
					return reconcile.Result{}, fmt.Errorf("recover update result: %w", err)
				}
			}
		}
		return next.Reconcile(ctx, req)
	})
}

// Initialize closes a lost update before reference resolution can prevent
// the controller from reaching the external connector.
func (u *Updates) Initialize(ctx context.Context, mg xpresource.Managed) error {
	last := mg.GetCondition(resource.TypeLastAsyncOperation)
	if last.Reason != resource.ReasonOngoing || u.lookup(client.ObjectKeyFromObject(mg)).matches(mg) {
		return nil
	}
	// A restarted provider cannot verify a password from Terraform state.
	// Import and a missing resource leave AsyncOperation untouched.
	last.Reason = "ResultUnavailable"
	last.Message = "The provider lost the update result. Verify the change before relying on it."
	last.LastTransitionTime = metav1.Now()
	mg.SetConditions(last, resource.AsyncOperationFinishedCondition())
	return u.kube.Status().Update(ctx, mg)
}

func (op *attempt) matches(mg xpresource.Managed) bool {
	return op != nil && op.user.GetUID() == mg.GetUID() && op.pending.Equal(mg.GetCondition(resource.TypeLastAsyncOperation))
}

func (u *Updates) lookup(key client.ObjectKey) *attempt {
	value, _ := u.active.Load(key)
	op, _ := value.(*attempt)
	return op
}

// Update captures the attempt before Upjet starts the Terraform goroutine.
func (u *Updates) Update(key types.NamespacedName, requestReconcile bool) terraform.CallbackFn {
	op := u.lookup(key)
	return func(applyErr error, ctx context.Context) error {
		if op == nil {
			return fmt.Errorf("missing async update for %s", key)
		}
		// A Terraform timeout must not cancel the API call reporting it.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		result := &completion{
			last:     resource.LastAsyncOperationCondition(applyErr),
			finished: resource.AsyncOperationFinishedCondition(),
			synced:   xpv2.ReconcileSuccess(),
		}
		if applyErr != nil {
			result.synced = xpv2.ReconcileError(fmt.Errorf("update failed: %w", applyErr))
		}
		err := u.finish(ctx, key, op, result)
		if err != nil {
			op.result.Store(result)
		}
		if requestReconcile && u.events != nil {
			rate := handler.NoRateLimiter
			if applyErr != nil {
				rate = "asyncCallback"
			} else {
				u.events.Forget("asyncCallback", key)
			}
			u.events.RequestReconcile(rate, key, nil)
		}
		return err
	}
}

func (u *Updates) finish(ctx context.Context, key client.ObjectKey, op *attempt, result *completion) error {
	err := retry.RetryOnConflict(retry.DefaultBackoff, func() error {
		current := op.user.DeepCopyObject().(xpresource.Managed)
		if err := u.reader.Get(ctx, key, current); err != nil {
			return client.IgnoreNotFound(err)
		}
		// Upjet releases the workspace before invoking the callback. Another
		// update or a replacement resource may now own this name.
		if !op.matches(current) {
			return nil
		}
		current.SetConditions(result.last, result.finished, result.synced)
		return client.IgnoreNotFound(u.kube.Status().Update(ctx, current))
	})
	if err == nil {
		u.active.CompareAndDelete(key, op)
	}
	return err
}

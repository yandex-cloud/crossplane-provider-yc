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

	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/managed"
	xpresource "github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	"github.com/crossplane/upjet/v2/pkg/controller"
	"github.com/crossplane/upjet/v2/pkg/resource"
	"github.com/crossplane/upjet/v2/pkg/terraform"
	tferrors "github.com/crossplane/upjet/v2/pkg/terraform/errors"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// WithUpdates records the start of an asynchronous Terraform CLI update.
func WithUpdates(kube client.Client, connector managed.ExternalConnector) managed.ReconcilerOption {
	connect := func(ctx context.Context, mg xpresource.Managed) (managed.ExternalClient, error) {
		external, err := connector.Connect(ctx, mg)
		if err != nil {
			return nil, err
		}
		return &updateClient{ExternalClient: external, kube: kube}, nil
	}
	return managed.WithExternalConnector(managed.ExternalConnectorFn(connect))
}

type updateClient struct {
	managed.ExternalClient
	kube client.Client
}

func (c *updateClient) Update(ctx context.Context, mg xpresource.Managed) (managed.ExternalUpdate, error) {
	// Upjet first reports Ongoing on the next Observe. If ApplyAsync finishes
	// before then, Crossplane sees the same result and keeps both timestamps.
	ongoing := resource.AsyncOperationOngoingCondition()
	pending := ongoing
	pending.Type = resource.TypeLastAsyncOperation
	pending.Status = corev1.ConditionUnknown

	// Persist the transition before starting Terraform. On conflict the
	// reconciler must keep the previous conditions and retry the update.
	starting := mg.DeepCopyObject().(xpresource.Managed)
	starting.SetConditions(ongoing, pending)
	if err := c.kube.Status().Update(ctx, starting); err != nil {
		return managed.ExternalUpdate{}, fmt.Errorf("mark async update in progress: %w", err)
	}
	mg.SetResourceVersion(starting.GetResourceVersion())
	mg.SetConditions(ongoing, pending)

	update, err := c.ExternalClient.Update(ctx, mg)
	if err != nil {
		// No callback will run if Terraform could not start.
		mg.SetConditions(
			resource.AsyncOperationFinishedCondition(),
			resource.LastAsyncOperationCondition(tferrors.NewAsyncUpdateFailed(err)),
		)
	}
	return update, err
}

// WithCallbackProvider retries an update result if the reconciler wrote status
// between Upjet's read and write. Every attempt re-reads the managed resource.
func WithCallbackProvider(callbacks controller.CallbackProvider) controller.Option {
	return controller.WithCallbackProvider(updateCallbacks{callbacks})
}

type updateCallbacks struct {
	controller.CallbackProvider
}

func (c updateCallbacks) Update(name types.NamespacedName, requestReconcile bool) terraform.CallbackFn {
	complete := c.CallbackProvider.Update(name, requestReconcile)
	return func(err error, ctx context.Context) error {
		return retry.RetryOnConflict(retry.DefaultBackoff, func() error {
			return complete(err, ctx)
		})
	}
}

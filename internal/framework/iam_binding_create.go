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

package framework

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/yandex-cloud/go-genproto/yandex/cloud/access"
	"github.com/yandex-cloud/go-genproto/yandex/cloud/operation"
	ycsdk "github.com/yandex-cloud/go-sdk/v2"
	sdkop "github.com/yandex-cloud/go-sdk/v2/pkg/operation"
	"github.com/yandex-cloud/go-sdk/v2/pkg/transport"
	kafka "github.com/yandex-cloud/go-sdk/v2/services/mdb/kafka/v1"
	mongodb "github.com/yandex-cloud/go-sdk/v2/services/mdb/mongodb/v1"
	ydb "github.com/yandex-cloud/go-sdk/v2/services/ydb/v1"
	iam "github.com/yandex-cloud/terraform-provider-yandex/yandex/services/iam/framework/iam_access"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/reflect/protoreflect"
	"k8s.io/apimachinery/pkg/util/sets"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const unconfirmedWrite = "unconfirmed"

type grantTarget struct {
	idField, pendingGrants, pendingOperation string
	poller                                   protoreflect.FullName
	dispatch                                 func(context.Context, *ycsdk.SDK, *access.UpdateAccessBindingsRequest) (sdkop.AbstractOperation, error)
}

var ydbGrants = grantTarget{
	idField:          "database_id",
	pendingGrants:    "ydb.yandex-cloud.jet.crossplane.io/pending-grants",
	pendingOperation: "ydb.yandex-cloud.jet.crossplane.io/pending-operation",
	poller:           ydb.DatabaseOperationPoller,
	dispatch: func(ctx context.Context, sdk *ycsdk.SDK, req *access.UpdateAccessBindingsRequest) (sdkop.AbstractOperation, error) {
		op, err := ydb.NewDatabaseClient(sdk).UpdateAccessBindings(ctx, req)
		if err != nil {
			return nil, err
		}
		return op.Abstract(), nil
	},
}

var kafkaGrants = clusterGrants(kafka.ClusterOperationPoller, kafka.NewClusterClient)
var mongoDBGrants = clusterGrants(mongodb.ClusterOperationPoller, mongodb.NewClusterClient)

type grantOperation interface {
	Abstract() sdkop.AbstractOperation
}

type clusterClient[O grantOperation] interface {
	UpdateAccessBindings(context.Context, *access.UpdateAccessBindingsRequest, ...grpc.CallOption) (O, error)
}

func clusterGrants[O grantOperation, C clusterClient[O]](poller protoreflect.FullName, newClient func(transport.Connector) C) grantTarget {
	return grantTarget{
		idField:          "cluster_id",
		pendingGrants:    "mdb.yandex-cloud.jet.crossplane.io/pending-grants",
		pendingOperation: "mdb.yandex-cloud.jet.crossplane.io/pending-operation",
		poller:           poller,
		dispatch: func(ctx context.Context, sdk *ycsdk.SDK, req *access.UpdateAccessBindingsRequest) (sdkop.AbstractOperation, error) {
			op, err := newClient(sdk).UpdateAccessBindings(ctx, req)
			if err != nil {
				return nil, err
			}
			return op.Abstract(), nil
		},
	}
}

// Crossplane persists annotations even when synchronous Create fails. Record
// attempted additions separately from the external name so a retry still goes
// through Create, including when the management policy disallows Update.
type grantWrite struct {
	grantTarget
	object client.Object
	kube   client.Writer
	sdk    *ycsdk.SDK
	owned  bool
}

type attemptedGrants struct {
	ID      string           `json:"id"`
	Members sets.Set[string] `json:"members"`
}

// A transport or internal error can arrive after the service accepted the request
// but before the SDK received an operation ID.
func writeRejected(err error) bool {
	return slices.Contains([]codes.Code{
		codes.InvalidArgument, codes.NotFound, codes.AlreadyExists, codes.PermissionDenied,
		codes.Unauthenticated, codes.FailedPrecondition, codes.OutOfRange, codes.Unimplemented,
	}, status.Code(err))
}

func (c grantWrite) load() (attemptedGrants, error) {
	var grants attemptedGrants
	if c.object != nil {
		if raw := c.object.GetAnnotations()[c.pendingGrants]; raw != "" {
			if err := json.Unmarshal([]byte(raw), &grants); err != nil {
				return grants, fmt.Errorf("reading pending IAM grants: %w", err)
			}
		}
	}
	return grants, nil
}

// The Terraform updater hides the operation ID on polling errors. Keep it
// until the operation finishes so a temporarily empty list cannot release
// the finalizer while the service is still granting access.
func (c grantWrite) apply(ctx context.Context, id, role string, changes []*access.AccessBindingDelta, creating bool) error {
	grants, err := c.load()
	if err != nil {
		return err
	}
	if grants.Members == nil {
		grants = attemptedGrants{ID: id + "/" + role, Members: sets.New[string]()}
	}
	// Match the upstream IAM updaters' batch size. Record only sent batches.
	for batch := range slices.Chunk(changes, 1000) {
		req := &access.UpdateAccessBindingsRequest{
			ResourceId: id, AccessBindingDeltas: batch,
		}
		if !creating {
			if err := c.update(ctx, req); err != nil {
				return err
			}
			continue
		}
		op, err := c.dispatch(ctx, c.sdk, req)
		if err != nil && writeRejected(err) {
			return errors.Join(err, c.record(grants))
		}
		for _, change := range batch {
			if change.GetAction() == access.AccessBindingAction_ADD {
				grants.Members.Insert(iam.CanonicalMember(change.GetAccessBinding()))
			}
		}
		if err != nil {
			meta.AddAnnotations(c.object, map[string]string{c.pendingOperation: unconfirmedWrite})
		} else {
			if _, err = op.Wait(ctx); err != nil && !op.Done() {
				meta.AddAnnotations(c.object, map[string]string{c.pendingOperation: op.ID()})
			}
		}
		if err != nil {
			return errors.Join(err, c.record(grants))
		}
	}
	return nil
}

func (c grantWrite) record(grants attemptedGrants) error {
	if len(grants.Members) == 0 {
		return nil
	}
	data, err := json.Marshal(grants)
	if err != nil {
		return err
	}
	meta.AddAnnotations(c.object, map[string]string{c.pendingGrants: string(data)})
	return nil
}

// Crossplane marks Create as pending before writing, but persists only
// status for Update. Mark the update before dispatch so a crash between
// acceptance and recording the operation ID cannot release the finalizer.
func (c grantWrite) update(ctx context.Context, req *access.UpdateAccessBindingsRequest) error {
	if err := c.patchOperation(ctx, unconfirmedWrite); err != nil {
		return fmt.Errorf("marking IAM update pending: %w", err)
	}
	op, err := c.dispatch(ctx, c.sdk, req)
	if err != nil {
		if !writeRejected(err) {
			return err
		}
		return errors.Join(err, c.saveResult(ctx, ""))
	}
	if !op.Done() {
		if err := c.saveResult(ctx, op.ID()); err != nil {
			return fmt.Errorf("saving accepted IAM operation %s: %w", op.ID(), err)
		}
	}
	if _, err = op.Wait(ctx); err != nil && !op.Done() {
		return err
	}
	return errors.Join(err, c.saveResult(ctx, ""))
}

// The external operation deadline can expire as the service returns its ID.
// Bound the Kubernetes write independently of that deadline.
func (c grantWrite) saveResult(ctx context.Context, id string) error {
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return c.patchOperation(saveCtx, id)
}

func (c grantWrite) patchOperation(ctx context.Context, id string) error {
	if c.kube == nil {
		return fmt.Errorf("missing Kubernetes client for IAM operation %q", id)
	}
	before := c.object.DeepCopyObject().(client.Object)
	if id == "" {
		meta.RemoveAnnotations(c.object, c.pendingOperation)
	} else {
		meta.AddAnnotations(c.object, map[string]string{c.pendingOperation: id})
	}
	if err := c.kube.Patch(ctx, c.object, client.MergeFrom(before)); err != nil {
		c.object.SetAnnotations(before.GetAnnotations())
		return err
	}
	return nil
}

func (c grantWrite) checkOperation(ctx context.Context) error {
	if c.object == nil {
		return nil
	}
	id := c.object.GetAnnotations()[c.pendingOperation]
	if id == "" {
		return nil
	}
	if id == unconfirmedWrite {
		return fmt.Errorf("IAM write outcome unknown: verify the operation has finished before removing the %s annotation", c.pendingOperation)
	}
	// Use the same service endpoint as the service's operation poller.
	conn, err := c.sdk.GetConnection(ctx, c.poller)
	if err != nil {
		return err
	}
	op, err := operation.NewOperationServiceClient(conn).Get(ctx, &operation.GetOperationRequest{OperationId: id})
	if err != nil {
		return err
	}
	if !op.GetDone() {
		return fmt.Errorf("IAM operation %s is still running", id)
	}
	return c.patchOperation(ctx, "")
}

func (c grantWrite) clear() {
	if c.object != nil {
		meta.RemoveAnnotations(c.object, c.pendingGrants)
	}
}

func (c grantWrite) deleting() bool {
	return c.object != nil && meta.WasDeleted(c.object)
}

func (c grantWrite) members(ctx context.Context, state tfsdk.State, ds *diag.Diagnostics) sets.Set[string] {
	if c.owned {
		return nil
	}
	grants, err := c.load()
	if err != nil {
		ds.AddError("Reading pending IAM grants", err.Error())
		return nil
	}
	if len(grants.Members) == 0 {
		return nil
	}
	var id, role string
	ds.Append(state.GetAttribute(ctx, path.Root(c.idField), &id)...)
	ds.Append(state.GetAttribute(ctx, path.Root("role"), &role)...)
	if grants.ID != id+"/"+role {
		ds.AddError("Mismatched pending IAM grants", "The pending grants belong to a different resource or role.")
		return nil
	}
	return grants.Members
}

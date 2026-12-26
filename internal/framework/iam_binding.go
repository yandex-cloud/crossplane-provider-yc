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
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/yandex-cloud/go-genproto/yandex/cloud/access"
	certificate "github.com/yandex-cloud/terraform-provider-yandex/yandex/services/certificatemanager/framework/yandex_cm_certificate_iam_binding"
	diskPlacementGroup "github.com/yandex-cloud/terraform-provider-yandex/yandex/services/compute/framework/yandex_compute_disk_placement_group_iam_binding"
	filesystem "github.com/yandex-cloud/terraform-provider-yandex/yandex/services/compute/framework/yandex_compute_filesystem_iam_binding"
	gpuCluster "github.com/yandex-cloud/terraform-provider-yandex/yandex/services/compute/framework/yandex_compute_gpu_cluster_iam_binding"
	image "github.com/yandex-cloud/terraform-provider-yandex/yandex/services/compute/framework/yandex_compute_image_iam_binding"
	instance "github.com/yandex-cloud/terraform-provider-yandex/yandex/services/compute/framework/yandex_compute_instance_iam_binding"
	placementGroup "github.com/yandex-cloud/terraform-provider-yandex/yandex/services/compute/framework/yandex_compute_placement_group_iam_binding"
	snapshot "github.com/yandex-cloud/terraform-provider-yandex/yandex/services/compute/framework/yandex_compute_snapshot_iam_binding"
	snapshotSchedule "github.com/yandex-cloud/terraform-provider-yandex/yandex/services/compute/framework/yandex_compute_snapshot_schedule_iam_binding"
	dns "github.com/yandex-cloud/terraform-provider-yandex/yandex/services/dns/framework/yandex_dns_zone_iam_binding"
	iam "github.com/yandex-cloud/terraform-provider-yandex/yandex/services/iam/framework/iam_access"
	kubernetes "github.com/yandex-cloud/terraform-provider-yandex/yandex/services/k8s/framework/yandex_kubernetes_cluster_iam_binding"
	ydb "github.com/yandex-cloud/terraform-provider-yandex/yandex/services/ydb/framework/yandex_ydb_database_iam_binding"
	"google.golang.org/grpc/codes"
	"k8s.io/apimachinery/pkg/util/sets"
)

// Keep the generated resource's schema, configuration, import and plan hooks.
type bindingResource interface {
	resource.ResourceWithImportState
	resource.ResourceWithModifyPlan
	iam.ResourceIamUpdater
}

type iamBinding struct {
	bindingResource
	idField         string
	protectExisting bool
	pending         grantWrite
}

func protectedBinding(updater bindingResource, idField string) *iamBinding {
	return &iamBinding{bindingResource: updater, idField: idField, protectExisting: true}
}

func newCertificateIAMBinding() resource.Resource {
	return &iamBinding{bindingResource: &certificate.IAMUpdater{}, idField: "certificate_id"}
}

func newDiskPlacementGroupIAMBinding() resource.Resource {
	return protectedBinding(&diskPlacementGroup.IAMUpdater{}, "disk_placement_group_id")
}

func newFilesystemIAMBinding() resource.Resource {
	return protectedBinding(&filesystem.IAMUpdater{}, "filesystem_id")
}

func newGpuClusterIAMBinding() resource.Resource {
	return protectedBinding(&gpuCluster.IAMUpdater{}, "gpu_cluster_id")
}

func newImageIAMBinding() resource.Resource {
	return protectedBinding(&image.IAMUpdater{}, "image_id")
}

func newInstanceIAMBinding() resource.Resource {
	return protectedBinding(&instance.IAMUpdater{}, "instance_id")
}

func newPlacementGroupIAMBinding() resource.Resource {
	return protectedBinding(&placementGroup.IAMUpdater{}, "placement_group_id")
}

func newSnapshotIAMBinding() resource.Resource {
	return protectedBinding(&snapshot.IAMUpdater{}, "snapshot_id")
}

func newSnapshotScheduleIAMBinding() resource.Resource {
	return protectedBinding(&snapshotSchedule.IAMUpdater{}, "snapshot_schedule_id")
}

func newDNSZoneIAMBinding() resource.Resource {
	return &iamBinding{bindingResource: &dns.IAMUpdater{}, idField: "dns_zone_id"}
}

func newKubernetesClusterIAMBinding() resource.Resource {
	return protectedBinding(&kubernetes.IAMUpdater{}, "cluster_id")
}

func (p Provider) newYDBDatabaseIAMBinding() resource.Resource {
	b := protectedBinding(&ydb.IAMUpdater{}, "database_id")
	b.pending = p.pending
	b.pending.grantTarget = ydbGrants
	return b
}

func (b *iamBinding) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	if err := b.pending.checkOperation(ctx); err != nil {
		resp.Diagnostics.AddError("Checking IAM operation", err.Error())
		return
	}
	// A failed Create may have applied only some additions. During deletion
	// let the upstream reader filter the role to those subjects.
	if members := b.pending.members(ctx, req.State, &resp.Diagnostics); len(members) > 0 && b.pending.deleting() {
		resp.Diagnostics.Append(req.State.SetAttribute(ctx, path.Root("members"), sets.List(members))...)
		if !resp.Diagnostics.HasError() {
			b.bindingResource.Read(ctx, req, resp)
		}
		return
	}
	if resp.Diagnostics.HasError() {
		return
	}
	// Upjet constructs an initial state from the spec even without an import
	// key. Returning an existing role here would immediately authorize Update
	// to revoke grants that the new binding has never managed.
	if b.protectExisting {
		var id types.String
		resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("id"), &id)...)
		if resp.Diagnostics.HasError() {
			return
		}
		if id.ValueString() == "" {
			resp.State.RemoveResource(ctx)
			return
		}
	}

	// The upstream reader filters the role by the members in prior state. Read
	// the whole role as during import so that Upjet can reconcile extra grants.
	resp.Diagnostics.Append(req.State.SetAttribute(ctx, path.Root("members"), []string{})...)
	if resp.Diagnostics.HasError() {
		return
	}
	b.bindingResource.Read(ctx, req, resp)
}

func (b *iamBinding) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	b.reconcileRole(ctx, tfsdk.State(req.Plan), &resp.State, &resp.Diagnostics, !b.protectExisting)
	if resp.Diagnostics.HasError() {
		return
	}
	b.pending.clear()
	waitForGrants(ctx, resp)
}

func waitForGrants(ctx context.Context, resp *resource.CreateResponse) {
	var sleep types.Int64
	resp.Diagnostics.Append(resp.State.GetAttribute(ctx, path.Root("sleep_after"), &sleep)...)
	if sleep.ValueInt64() > 0 {
		select {
		case <-ctx.Done():
			// The grants are already applied. Failing the optional wait would
			// prevent Upjet from recording the binding ID needed for deletion.
			resp.Diagnostics.AddWarning("Waiting for IAM grants", ctx.Err().Error())
		case <-time.After(time.Duration(sleep.ValueInt64()) * time.Second):
		}
	}
}

func (b *iamBinding) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	b.reconcileRole(ctx, tfsdk.State(req.Plan), &resp.State, &resp.Diagnostics, true)
}

func (b *iamBinding) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	b.reconcileRole(ctx, req.State, nil, &resp.Diagnostics, true)
}

// Replacing the whole policy from a snapshot can lose concurrent changes
// to other roles. Send only deltas for the role owned by this binding.
func (b *iamBinding) reconcileRole(ctx context.Context, state tfsdk.State, result *tfsdk.State, ds *diag.Diagnostics, allowRevocation bool) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	deleting := result == nil
	b.Initialize(ctx, state, ds)
	var id, role string
	ds.Append(state.GetAttribute(ctx, path.Root(b.idField), &id)...)
	ds.Append(state.GetAttribute(ctx, path.Root("role"), &role)...)
	var members []string
	if !deleting {
		ds.Append(state.GetAttribute(ctx, path.Root("members"), &members)...)
		if len(members) == 0 {
			ds.AddError("Empty IAM binding", "Specify at least one member or delete the binding to revoke the role.")
		}
	}
	if ds.HasError() {
		return
	}
	current, err := b.GetResourceIamPolicy(ctx)
	if err != nil {
		if deleting && iam.IsStatusWithCode(err, codes.NotFound) {
			return
		}
		ds.AddError("Reading IAM grants", err.Error())
		return
	}
	delta, err := roleDelta(role, members, current.Bindings)
	if err != nil {
		ds.AddError("Invalid IAM binding", err.Error())
		return
	}
	b.applyDelta(ctx, state, id, role, delta, deleting, allowRevocation, ds)
	if !deleting && !ds.HasError() {
		ds.Append(state.SetAttribute(ctx, path.Root("id"), id+"/"+role)...)
		*result = state
	}
}

func (b *iamBinding) applyDelta(ctx context.Context, state tfsdk.State, id, role string, delta *iam.PolicyDelta, deleting, allowRevocation bool, ds *diag.Diagnostics) {
	pending := b.pending.members(ctx, state, ds)
	if ds.HasError() {
		return
	}
	if !allowRevocation {
		for _, change := range delta.Deltas {
			if change.GetAction() == access.AccessBindingAction_REMOVE && !pending.Has(iam.CanonicalMember(change.GetAccessBinding())) {
				ds.AddError("IAM role already has other members", fmt.Sprintf(
					"Include all existing members or import the role with crossplane.io/external-name=%s,%s to replace its membership.", id, role))
				return
			}
		}
	}
	if deleting && len(pending) > 0 {
		delta.Deltas = slices.DeleteFunc(delta.Deltas, func(d *access.AccessBindingDelta) bool {
			return !pending.Has(iam.CanonicalMember(d.GetAccessBinding()))
		})
	}
	if len(delta.Deltas) == 0 {
		return
	}
	var err error
	if !deleting && b.pending.object != nil {
		err = b.pending.apply(ctx, id, role, delta.Deltas, !allowRevocation)
	} else {
		err = b.UpdateResourceIamPolicy(ctx, delta)
	}
	if err != nil {
		ds.AddError("Updating IAM grants", err.Error())
	}
}

func roleDelta(role string, members []string, current []*access.AccessBinding) (*iam.PolicyDelta, error) {
	missing := make(map[string]*access.Subject, len(members))
	for _, member := range members {
		kind, id, ok := strings.Cut(member, ":")
		if !ok || kind == "" || id == "" {
			return nil, fmt.Errorf("expected member type:id, got %q", member)
		}
		missing[member] = &access.Subject{Type: kind, Id: id}
	}
	delta := &iam.PolicyDelta{}
	for _, grant := range current {
		if grant.GetRoleId() != role {
			continue
		}
		member := iam.CanonicalMember(grant)
		if _, ok := missing[member]; ok {
			delete(missing, member)
			continue
		}
		delta.Deltas = append(delta.Deltas, &access.AccessBindingDelta{
			Action: access.AccessBindingAction_REMOVE, AccessBinding: grant,
		})
	}
	for _, subject := range missing {
		delta.Deltas = append(delta.Deltas, &access.AccessBindingDelta{
			Action: access.AccessBindingAction_ADD, AccessBinding: &access.AccessBinding{RoleId: role, Subject: subject},
		})
	}
	return delta, nil
}

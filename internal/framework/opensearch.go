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
	"time"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
	maintenance "github.com/yandex-cloud/go-genproto/yandex/cloud/maintenance/v2"
	opensearch "github.com/yandex-cloud/go-sdk/v2/services/mdb/opensearch/v1"
	cluster "github.com/yandex-cloud/terraform-provider-yandex/yandex/services/mdb/opensearch/framework/mdb_opensearch_cluster"
	freeze "github.com/yandex-cloud/terraform-provider-yandex/yandex/services/mdb/opensearch/framework/yandex_mdb_opensearch_cluster_change_freeze"
	binding "github.com/yandex-cloud/terraform-provider-yandex/yandex/services/mdb/opensearch/framework/yandex_mdb_opensearch_cluster_iam_binding"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func newOpenSearchClusterIAMBinding() resource.Resource {
	return protectedBinding(&binding.IAMUpdater{}, "cluster_id")
}

// Preserve the upstream validation, topology planning and state upgrades.
type clusterResource interface {
	resource.ResourceWithConfigure
	resource.ResourceWithImportState
	resource.ResourceWithConfigValidators
	resource.ResourceWithValidateConfig
	resource.ResourceWithModifyPlan
	resource.ResourceWithUpgradeState
}

type openSearchCluster struct {
	clusterResource
	observeOnly bool
}

func (p Provider) newOpenSearchCluster() resource.Resource {
	return &openSearchCluster{clusterResource: cluster.NewResource().(clusterResource), observeOnly: p.observeOnly}
}

// Upjet skips Terraform's block validators. Never let a missing or empty
// topology reach the planner as a request to delete all existing groups.
func (r *openSearchCluster) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if !req.Plan.Raw.IsNull() {
		if r.observeOnly {
			if !req.State.Raw.IsNull() {
				resp.Plan.Raw = req.State.Raw
			}
			return
		}
		var groups types.List
		groupPath := path.Root("config").AtName("opensearch").AtName("node_groups")
		resp.Diagnostics.Append(req.Config.GetAttribute(ctx, groupPath, &groups)...)
		if resp.Diagnostics.HasError() {
			return
		}
		if len(groups.Elements()) == 0 {
			resp.Diagnostics.AddAttributeError(groupPath, "Missing OpenSearch topology", "Specify at least one node group in config.opensearch.nodeGroups to manage a cluster.")
			return
		}
	}
	r.clusterResource.ModifyPlan(ctx, req, resp)
}

// Upjet reconstructs state from the spec before the first Create.
func missingID(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) bool {
	var id types.String
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("id"), &id)...)
	if resp.Diagnostics.HasError() {
		return true
	}
	if id.ValueString() == "" {
		resp.State.RemoveResource(ctx)
		return true
	}
	return false
}

func (r *openSearchCluster) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	if missingID(ctx, req, resp) {
		return
	}
	r.clusterResource.Read(ctx, req, resp)
	if resp.Diagnostics.HasError() || resp.State.Raw.IsNull() {
		return
	}
	// Terraform reports NotFound as an unknown id. Upjet needs null state.
	var id types.String
	resp.Diagnostics.Append(resp.State.GetAttribute(ctx, path.Root("id"), &id)...)
	if id.IsUnknown() {
		resp.State.RemoveResource(ctx)
	}
}

type freezeResource interface {
	resource.ResourceWithConfigure
	resource.ResourceWithImportState
	resource.ResourceWithModifyPlan
}

type openSearchFreeze struct {
	freezeResource
	client      opensearch.ChangeFreezeClient
	observeOnly bool
}

// Match the Terraform provider's internal default for the SDK calls below.
const freezeTimeout = 30 * time.Minute

func (p Provider) newOpenSearchClusterChangeFreeze() resource.Resource {
	r := &openSearchFreeze{freezeResource: freeze.NewResource().(freezeResource), observeOnly: p.observeOnly}
	if p.SDKConfig != nil {
		r.client = opensearch.NewChangeFreezeClient(p.SDKConfig.SDK)
	}
	return r
}

// A read-only import or explicit delete has no desired interval to
// compare. Preserve Terraform's active replacement guard on updates.
func (r *openSearchFreeze) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if r.observeOnly && !req.State.Raw.IsNull() && !req.Plan.Raw.IsNull() {
		resp.Plan.Raw = req.State.Raw
		return
	}
	r.freezeResource.ModifyPlan(ctx, req, resp)
}

// Get and Terminate only take a freeze ID. Verify ownership from the same
// response that supplies the observed interval, including on cold imports.
func (r *openSearchFreeze) getFreeze(ctx context.Context, id, parent, observed types.String, ds *diag.Diagnostics) *maintenance.ChangeFreeze {
	if ds.HasError() || id.ValueString() == "" {
		return nil
	}
	if observed.ValueString() != "" && !observed.Equal(id) {
		ds.AddError("Change freeze ID mismatch", "The observed freeze does not match the external name.")
		return nil
	}
	f, err := r.client.Get(ctx, &maintenance.GetChangeFreezeRequest{ChangeFreezeId: id.ValueString()})
	if status.Code(err) == codes.NotFound {
		return nil
	}
	if err != nil {
		ds.AddError("Cannot read change freeze", err.Error())
		return nil
	}
	resources := f.GetResourcePath()
	if len(resources) == 0 || resources[0].GetId() != parent.ValueString() || parent.ValueString() == "" {
		ds.AddError("Change freeze cluster mismatch", "The API must identify the referenced OpenSearch cluster as the owner of the freeze.")
		return nil
	}
	return f
}

func (r *openSearchFreeze) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	m := freeze.NewYandexMdbOpensearchClusterChangeFreezeModel()
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	timeout, ds := m.Timeouts.Delete(ctx, freezeTimeout)
	resp.Diagnostics.Append(ds...)
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if r.getFreeze(ctx, m.ID, m.ResourceId, m.ChangeFreezeId, &resp.Diagnostics) != nil {
		r.freezeResource.Delete(ctx, req, resp)
	}
}

func (r *openSearchFreeze) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	m := freeze.NewYandexMdbOpensearchClusterChangeFreezeModel()
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if m.ID.ValueString() == "" {
		resp.State.RemoveResource(ctx)
		return
	}
	timeout, ds := m.Timeouts.Read(ctx, freezeTimeout)
	resp.Diagnostics.Append(ds...)
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	f := r.getFreeze(ctx, m.ID, m.ResourceId, m.ChangeFreezeId, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if f == nil {
		// Completed periods can disappear from API history. Keep the final
		// observation across controller restarts so reconciliation stays idle.
		if m.Status.ValueString() == maintenance.ChangeFreeze_COMPLETED.String() {
			resp.State = req.State
		} else {
			resp.State.RemoveResource(ctx)
		}
		return
	}
	// The Terraform reader drops fractional seconds, causing a replacement
	// plan even when the API returned exactly the requested interval.
	m.ID = types.StringValue(f.GetId())
	m.ChangeFreezeId = m.ID
	m.StartAt = types.StringValue(f.GetStartAt().AsTime().Format(time.RFC3339Nano))
	m.EndAt = types.StringValue(f.GetEndAt().AsTime().Format(time.RFC3339Nano))
	m.Status = types.StringValue(f.GetStatus().String())
	m.Reason = types.StringValue(f.GetReason())
	m.DurationSeconds = types.Int64Value(f.GetDurationSeconds())
	m.CreatedAt = types.StringValue(f.GetCreatedAt().AsTime().Format(time.RFC3339Nano))
	m.CreatedBy = types.StringValue(f.GetCreatedBy())
	m.UpdatedAt = types.StringValue(f.GetUpdatedAt().AsTime().Format(time.RFC3339Nano))
	m.UpdatedBy = types.StringValue(f.GetUpdatedBy())
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *openSearchFreeze) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	for _, field := range []string{"start_at", "end_at"} {
		var value types.String
		attr := path.Root(field)
		resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, attr, &value)...)
		if resp.Diagnostics.HasError() {
			return
		}
		instant, err := time.Parse(time.RFC3339, value.ValueString())
		if err != nil {
			resp.Diagnostics.AddAttributeError(attr, "Invalid change freeze time", err.Error())
			return
		}
		// The controller may have been offline when the interval ended.
		if field == "end_at" && !instant.After(time.Now()) {
			resp.Diagnostics.AddError("Change freeze has ended", "Delete the expired OpensearchClusterChangeFreeze and create a new one to schedule another interval.")
			return
		}
	}
	r.freezeResource.Create(ctx, req, resp)
}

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

	"github.com/hashicorp/terraform-plugin-framework-timeouts/resource/timeouts"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
	maintenance "github.com/yandex-cloud/go-genproto/yandex/cloud/maintenance/v2"
	kafka "github.com/yandex-cloud/go-sdk/v2/services/mdb/kafka/v1"
	opensearch "github.com/yandex-cloud/go-sdk/v2/services/mdb/opensearch/v1"
	kafkaFreeze "github.com/yandex-cloud/terraform-provider-yandex/yandex/services/mdb/kafka/framework/yandex_mdb_kafka_cluster_change_freeze"
	kafkaBinding "github.com/yandex-cloud/terraform-provider-yandex/yandex/services/mdb/kafka/framework/yandex_mdb_kafka_cluster_iam_binding"
	cluster "github.com/yandex-cloud/terraform-provider-yandex/yandex/services/mdb/opensearch/framework/mdb_opensearch_cluster"
	freeze "github.com/yandex-cloud/terraform-provider-yandex/yandex/services/mdb/opensearch/framework/yandex_mdb_opensearch_cluster_change_freeze"
	binding "github.com/yandex-cloud/terraform-provider-yandex/yandex/services/mdb/opensearch/framework/yandex_mdb_opensearch_cluster_iam_binding"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func (p Provider) newKafkaClusterIAMBinding() resource.Resource {
	b := protectedBinding(&kafkaBinding.IAMUpdater{}, "cluster_id")
	b.pending = p.pending
	b.pending.grantTarget = kafkaGrants
	return b
}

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

type createFreezeOperation interface {
	Wait(context.Context, ...grpc.CallOption) (*maintenance.ChangeFreeze, error)
}

type freezeClient[O createFreezeOperation] interface {
	Create(context.Context, *maintenance.CreateChangeFreezeRequest, ...grpc.CallOption) (O, error)
	Get(context.Context, *maintenance.GetChangeFreezeRequest, ...grpc.CallOption) (*maintenance.ChangeFreeze, error)
}

// Both services expose the same maintenance.v2 state through private Terraform models.
type freezeState struct {
	ID              types.String   `tfsdk:"id"`
	ChangeFreezeID  types.String   `tfsdk:"change_freeze_id"`
	ResourceID      types.String   `tfsdk:"resource_id"`
	StartAt         types.String   `tfsdk:"start_at"`
	EndAt           types.String   `tfsdk:"end_at"`
	Status          types.String   `tfsdk:"status"`
	Reason          types.String   `tfsdk:"reason"`
	DurationSeconds types.Int64    `tfsdk:"duration_seconds"`
	CreatedAt       types.String   `tfsdk:"created_at"`
	CreatedBy       types.String   `tfsdk:"created_by"`
	UpdatedAt       types.String   `tfsdk:"updated_at"`
	UpdatedBy       types.String   `tfsdk:"updated_by"`
	Timeouts        timeouts.Value `tfsdk:"timeouts"`
}

type clusterFreeze[O createFreezeOperation] struct {
	freezeResource
	client      freezeClient[O]
	observeOnly bool
	uid         string
	created     bool
}

// Match the Terraform provider's internal default for the SDK calls below.
const freezeTimeout = 30 * time.Minute

func (p Provider) newKafkaClusterChangeFreeze() resource.Resource {
	r := &clusterFreeze[*kafka.ChangeFreezeCreateOperation]{
		freezeResource: kafkaFreeze.NewResource().(freezeResource),
		observeOnly:    p.observeOnly,
		uid:            p.uid,
		created:        p.created,
	}
	if p.SDKConfig != nil {
		r.client = kafka.NewChangeFreezeClient(p.SDKConfig.SDK)
	}
	return r
}

func (p Provider) newOpenSearchClusterChangeFreeze() resource.Resource {
	r := &clusterFreeze[*opensearch.ChangeFreezeCreateOperation]{
		freezeResource: freeze.NewResource().(freezeResource),
		observeOnly:    p.observeOnly,
		uid:            p.uid,
		created:        p.created,
	}
	if p.SDKConfig != nil {
		r.client = opensearch.NewChangeFreezeClient(p.SDKConfig.SDK)
	}
	return r
}

// A read-only import or explicit delete has no desired interval to
// compare. Preserve Terraform's active replacement guard on updates.
func (r *clusterFreeze[O]) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if r.observeOnly && !req.State.Raw.IsNull() && !req.Plan.Raw.IsNull() {
		resp.Plan.Raw = req.State.Raw
		return
	}
	r.freezeResource.ModifyPlan(ctx, req, resp)
}

// Get and Terminate only take a freeze ID. Verify ownership from the same
// response that supplies the observed interval, including on cold imports.
func (r *clusterFreeze[O]) getFreeze(ctx context.Context, m freezeState, ds *diag.Diagnostics) *maintenance.ChangeFreeze {
	id, parent, observed := m.ID, m.ResourceID, m.ChangeFreezeID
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
	if f.GetId() != id.ValueString() {
		ds.AddError("Change freeze ID mismatch", "The API returned a different freeze than requested.")
		return nil
	}
	resources := f.GetResourcePath()
	if len(resources) == 0 || resources[0].GetId() != parent.ValueString() || parent.ValueString() == "" {
		ds.AddError("Change freeze cluster mismatch", "The API must identify the referenced cluster as the owner of the freeze.")
		return nil
	}
	return f
}

func (r *clusterFreeze[O]) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m freezeState
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	timeout, ds := m.Timeouts.Delete(ctx, freezeTimeout)
	resp.Diagnostics.Append(ds...)
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if r.getFreeze(ctx, m, &resp.Diagnostics) != nil {
		r.freezeResource.Delete(ctx, req, resp)
	}
}

func (r *clusterFreeze[O]) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m freezeState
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
	f := r.getFreeze(ctx, m, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if f == nil {
		// Crossplane persists the external name and create success before
		// status. Either a confirmed create or a previous observation can
		// outlive API history. An import spec alone proves neither.
		end, err := time.Parse(time.RFC3339, m.EndAt.ValueString())
		switch {
		case m.Status.ValueString() == maintenance.ChangeFreeze_COMPLETED.String():
			resp.State = req.State
		case (r.created || m.ChangeFreezeID.Equal(m.ID)) && err == nil && !end.After(time.Now()):
			m.ChangeFreezeID = m.ID
			m.Status = types.StringValue(maintenance.ChangeFreeze_COMPLETED.String())
			resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
		default:
			resp.State.RemoveResource(ctx)
		}
		return
	}
	m.observe(f)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

// Preserve fractional seconds to avoid planning a replacement on the next read.
func (m *freezeState) observe(f *maintenance.ChangeFreeze) {
	m.ID = types.StringValue(f.GetId())
	m.ChangeFreezeID = m.ID
	m.StartAt = types.StringValue(f.GetStartAt().AsTime().Format(time.RFC3339Nano))
	m.EndAt = types.StringValue(f.GetEndAt().AsTime().Format(time.RFC3339Nano))
	m.Status = types.StringValue(f.GetStatus().String())
	m.Reason = types.StringValue(f.GetReason())
	m.DurationSeconds = types.Int64Value(f.GetDurationSeconds())
	m.CreatedAt = types.StringValue(f.GetCreatedAt().AsTime().Format(time.RFC3339Nano))
	m.CreatedBy = types.StringValue(f.GetCreatedBy())
	m.UpdatedAt = types.StringValue(f.GetUpdatedAt().AsTime().Format(time.RFC3339Nano))
	m.UpdatedBy = types.StringValue(f.GetUpdatedBy())
}

func (r *clusterFreeze[O]) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m freezeState
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	start, err := time.Parse(time.RFC3339, m.StartAt.ValueString())
	if err != nil {
		resp.Diagnostics.AddAttributeError(path.Root("start_at"), "Invalid change freeze time", err.Error())
		return
	}
	end, err := time.Parse(time.RFC3339, m.EndAt.ValueString())
	if err != nil {
		resp.Diagnostics.AddAttributeError(path.Root("end_at"), "Invalid change freeze time", err.Error())
		return
	}
	if !end.After(time.Now()) {
		resp.Diagnostics.AddError("Change freeze has ended", "Delete the expired change freeze and create a new one to schedule another interval.")
		return
	}
	timeout, ds := m.Timeouts.Create(ctx, freezeTimeout)
	resp.Diagnostics.Append(ds...)
	if resp.Diagnostics.HasError() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	// Retrying a lost operation response must not schedule a second interval.
	// A replacement has a new Kubernetes UID, even if the name is reused.
	createCtx := ctx
	if r.uid != "" {
		createCtx = metadata.AppendToOutgoingContext(ctx, "idempotency-key", r.uid)
	}
	op, err := r.client.Create(createCtx, &maintenance.CreateChangeFreezeRequest{
		ResourceId: m.ResourceID.ValueString(),
		Reason:     m.Reason.ValueString(),
		StartAt:    timestamppb.New(start),
		EndAt:      timestamppb.New(end),
	})
	if err != nil {
		resp.Diagnostics.AddError("Cannot create change freeze", err.Error())
		return
	}
	// The upstream Create loses the new ID if its follow-up Get fails.
	// The operation already returns the freeze, so persist it directly.
	f, err := op.Wait(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Cannot wait for change freeze creation", err.Error())
		return
	}
	if f.GetId() == "" {
		resp.Diagnostics.AddError("Missing change freeze ID", "The create operation did not return a change freeze ID.")
		return
	}
	m.observe(f)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

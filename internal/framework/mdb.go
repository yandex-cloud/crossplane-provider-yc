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
	"strings"
	"time"

	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/hashicorp/terraform-plugin-framework-timeouts/resource/timeouts"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	maintenance "github.com/yandex-cloud/go-genproto/yandex/cloud/maintenance/v2"
	mongoapi "github.com/yandex-cloud/go-genproto/yandex/cloud/mdb/mongodb/v1"
	mdb "github.com/yandex-cloud/go-genproto/yandex/cloud/mdb/v1"
	"github.com/yandex-cloud/go-genproto/yandex/cloud/operation"
	ycsdk "github.com/yandex-cloud/go-sdk/v2"
	sdkop "github.com/yandex-cloud/go-sdk/v2/pkg/operation"
	"github.com/yandex-cloud/go-sdk/v2/pkg/transport"
	kafka "github.com/yandex-cloud/go-sdk/v2/services/mdb/kafka/v1"
	mongodb "github.com/yandex-cloud/go-sdk/v2/services/mdb/mongodb/v1"
	opensearch "github.com/yandex-cloud/go-sdk/v2/services/mdb/opensearch/v1"
	operations "github.com/yandex-cloud/go-sdk/v2/services/operation"
	kafkaFreeze "github.com/yandex-cloud/terraform-provider-yandex/yandex/services/mdb/kafka/framework/yandex_mdb_kafka_cluster_change_freeze"
	kafkaBinding "github.com/yandex-cloud/terraform-provider-yandex/yandex/services/mdb/kafka/framework/yandex_mdb_kafka_cluster_iam_binding"
	mongoPolicy "github.com/yandex-cloud/terraform-provider-yandex/yandex/services/mdb/mongodb/framework/yandex_mdb_mongodb_backup_retention_policy"
	mongoFreeze "github.com/yandex-cloud/terraform-provider-yandex/yandex/services/mdb/mongodb/framework/yandex_mdb_mongodb_cluster_change_freeze"
	mongoBinding "github.com/yandex-cloud/terraform-provider-yandex/yandex/services/mdb/mongodb/framework/yandex_mdb_mongodb_cluster_iam_binding"
	cluster "github.com/yandex-cloud/terraform-provider-yandex/yandex/services/mdb/opensearch/framework/mdb_opensearch_cluster"
	freeze "github.com/yandex-cloud/terraform-provider-yandex/yandex/services/mdb/opensearch/framework/yandex_mdb_opensearch_cluster_change_freeze"
	binding "github.com/yandex-cloud/terraform-provider-yandex/yandex/services/mdb/opensearch/framework/yandex_mdb_opensearch_cluster_iam_binding"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func (p Provider) newKafkaClusterIAMBinding() resource.Resource {
	b := protectedBinding(&kafkaBinding.IAMUpdater{}, "cluster_id")
	b.pending = p.pending
	b.pending.grantTarget = kafkaGrants
	return b
}

func (p Provider) newMongoDBClusterIAMBinding() resource.Resource {
	b := protectedBinding(&mongoBinding.IAMUpdater{}, "cluster_id")
	b.pending = p.pending
	b.pending.grantTarget = mongoDBGrants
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

type settingResource interface {
	resource.ResourceWithConfigure
	resource.ResourceWithImportState
}

type mdbSetting struct {
	uid          string
	externalName string
	created      bool
	object       client.Object // Only synchronous creates can persist an operation ID.
	sdk          *ycsdk.SDK
	kube         client.Writer
}

// Upjet may cache state across reconciliations of the same UID. Check the
// current external name as well as both ID fields in the Terraform state.
func (s mdbSetting) matches(parent, id, observed types.String) bool {
	key := parent.ValueString() + ":" + id.ValueString()
	external := s.externalName
	if s.object != nil {
		external = meta.GetExternalName(s.object)
	}
	if external != "" && external != key {
		return false
	}
	return observed.ValueString() == "" || observed.Equal(id) ||
		(s.object != nil && external == key && s.object.GetAnnotations()[recreatedSetting] == key)
}

func (s mdbSetting) createContext(ctx context.Context) context.Context {
	if s.uid != "" {
		return metadata.AppendToOutgoingContext(ctx, "idempotency-key", s.uid)
	}
	return ctx
}

const (
	pendingSettingCreate = "mdb.yandex-cloud.jet.crossplane.io/pending-create"
	recreatedSetting     = "mdb.yandex-cloud.jet.crossplane.io/recreated-setting"
)

// Crossplane persists annotations before status. After replacing a missing
// setting, distinguish a new ID from a user edit while status still lags.
func (s mdbSetting) recordReplacement(parent, id string) {
	if s.object != nil && s.externalName != "" {
		meta.AddAnnotations(s.object, map[string]string{recreatedSetting: parent + ":" + id})
	}
}

// Crossplane saves critical annotations even when synchronous Create fails.
// Bind a pending operation to the external name at the time of the request.
func (s mdbSetting) remember(op sdkop.AbstractOperation, err error) {
	if s.object == nil {
		return
	}
	id := unconfirmedWrite
	switch {
	case op == nil && writeRejected(err), op != nil && op.Done() && op.Error() != nil:
		return
	case op != nil && !op.Done() && op.ID() != "":
		id = op.ID()
	}
	meta.AddAnnotations(s.object, map[string]string{pendingSettingCreate: id + "/" + s.externalName})
}

// Check pending operations even when state contains the ID of an older
// setting that was removed outside Crossplane.
func (s mdbSetting) recoverCreate(ctx context.Context, result proto.Message, childID func() string) error {
	if s.object == nil {
		return nil
	}
	id, previous, _ := strings.Cut(s.object.GetAnnotations()[pendingSettingCreate], "/")
	if id == "" {
		return nil
	}
	if id == unconfirmedWrite {
		return fmt.Errorf("create outcome unknown: verify the setting and its external name before removing the %s annotation", pendingSettingCreate)
	}
	if previous != s.externalName {
		return fmt.Errorf("external name changed during pending create operation %s", id)
	}
	op, err := operations.NewOperationClient(s.sdk).Get(ctx, &operation.GetOperationRequest{OperationId: id})
	if err != nil {
		return err
	}
	if !op.GetDone() {
		return fmt.Errorf("create operation %s is still running", id)
	}
	if op.GetError() != nil {
		return s.finishCreate(ctx, "", "")
	}
	if err := op.GetResponse().UnmarshalTo(result); err != nil {
		return err
	}
	if childID() == "" {
		return fmt.Errorf("create operation %s returned no setting ID", id)
	}
	return nil
}

// Observe cannot rely on LateInitialize to persist annotations, especially
// during deletion. Save the result before the first potentially stale Get
// and start Crossplane's usual post-create grace period.
func (s mdbSetting) finishCreate(ctx context.Context, parent, id string) error {
	if s.kube == nil {
		return fmt.Errorf("missing Kubernetes client for setting creation")
	}
	before := s.object.DeepCopyObject().(client.Object)
	meta.RemoveAnnotations(s.object, pendingSettingCreate)
	if id != "" {
		meta.SetExternalName(s.object, parent+":"+id)
		meta.SetExternalCreateSucceeded(s.object, time.Now())
		s.recordReplacement(parent, id)
	}
	patch := client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{})
	if err := s.kube.Patch(ctx, s.object, patch); err != nil {
		s.object.SetAnnotations(before.GetAnnotations())
		return fmt.Errorf("saving setting creation result: %w", err)
	}
	return nil
}

type freezeResource interface {
	settingResource
	resource.ResourceWithModifyPlan
}

type createFreezeOperation interface {
	Abstract() sdkop.AbstractOperation
	Wait(context.Context, ...grpc.CallOption) (*maintenance.ChangeFreeze, error)
}

type freezeClient[O createFreezeOperation] interface {
	Create(context.Context, *maintenance.CreateChangeFreezeRequest, ...grpc.CallOption) (O, error)
	Get(context.Context, *maintenance.GetChangeFreezeRequest, ...grpc.CallOption) (*maintenance.ChangeFreeze, error)
}

// MDB services expose the same maintenance.v2 state through private Terraform models.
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
	mdbSetting
	client      freezeClient[O]
	observeOnly bool
}

// Match the Terraform provider's internal default for the SDK calls below.
const mdbSettingTimeout = 30 * time.Minute

func (p Provider) newKafkaClusterChangeFreeze() resource.Resource {
	return newClusterFreeze(p, kafkaFreeze.NewResource(), kafka.NewChangeFreezeClient)
}

func (p Provider) newMongoDBClusterChangeFreeze() resource.Resource {
	return newClusterFreeze(p, mongoFreeze.NewResource(), mongodb.NewChangeFreezeClient)
}

func (p Provider) newOpenSearchClusterChangeFreeze() resource.Resource {
	// OpenSearch runs asynchronously and must not mutate the reconciler's object.
	p.setting.object = nil
	return newClusterFreeze(p, freeze.NewResource(), opensearch.NewChangeFreezeClient)
}

func newClusterFreeze[O createFreezeOperation, C freezeClient[O]](p Provider, upstream resource.Resource, newClient func(transport.Connector) C) resource.Resource {
	r := &clusterFreeze[O]{
		freezeResource: upstream.(freezeResource),
		mdbSetting:     p.setting,
		observeOnly:    p.observeOnly,
	}
	if p.SDKConfig != nil {
		r.client = newClient(p.SDKConfig.SDK)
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
	id, parent := m.ID, m.ResourceID
	if ds.HasError() || id.ValueString() == "" {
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
	if !freezeBelongsTo(f, parent.ValueString()) {
		ds.AddError("Change freeze cluster mismatch", "The API must identify the referenced cluster as the owner of the freeze.")
		return nil
	}
	return f
}

func freezeBelongsTo(f *maintenance.ChangeFreeze, parent string) bool {
	resources := f.GetResourcePath()
	return parent != "" && len(resources) > 0 && resources[0].GetId() == parent
}

func (r *clusterFreeze[O]) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m freezeState
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if !r.matches(m.ResourceID, m.ID, m.ChangeFreezeID) {
		resp.Diagnostics.AddError("Change freeze ID mismatch", "The observed freeze does not match the external name.")
		return
	}
	timeout, ds := m.Timeouts.Delete(ctx, mdbSettingTimeout)
	resp.Diagnostics.Append(ds...)
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if r.getFreeze(ctx, m, &resp.Diagnostics) != nil {
		r.freezeResource.Delete(ctx, req, resp)
	} else if !resp.Diagnostics.HasError() && m.Status.ValueString() != maintenance.ChangeFreeze_COMPLETED.String() {
		// A successful Delete stops Upjet from observing this UID. Let the
		// next Observe confirm absence if the two reads disagreed.
		resp.Diagnostics.AddError("Cannot confirm change freeze deletion", "The freeze disappeared during the ownership check. Retry observation before deleting it.")
	}
}

func (r *clusterFreeze[O]) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m freezeState
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var result maintenance.ChangeFreeze
	if err := r.recoverCreate(ctx, &result, result.GetId); err != nil {
		resp.Diagnostics.AddError("Checking change freeze creation", err.Error())
		return
	}
	switch {
	case result.GetId() != "":
		if !freezeBelongsTo(&result, m.ResourceID.ValueString()) {
			resp.Diagnostics.AddError("Change freeze cluster mismatch", "The operation must identify the referenced cluster as the owner of the freeze.")
			return
		}
		if err := r.finishCreate(ctx, m.ResourceID.ValueString(), result.GetId()); err != nil {
			resp.Diagnostics.AddError("Saving change freeze creation", err.Error())
			return
		}
		m.observe(&result)
	case m.ID.ValueString() == "":
		resp.State.RemoveResource(ctx)
		return
	case !r.matches(m.ResourceID, m.ID, m.ChangeFreezeID):
		resp.Diagnostics.AddError("Change freeze ID mismatch", "The observed freeze does not match the external name.")
		return
	}
	timeout, ds := m.Timeouts.Read(ctx, mdbSettingTimeout)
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
			resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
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
	timeout, ds := m.Timeouts.Create(ctx, mdbSettingTimeout)
	resp.Diagnostics.Append(ds...)
	if resp.Diagnostics.HasError() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	// Retrying a lost operation response must not schedule a second interval.
	// A replacement has a new Kubernetes UID, even if the name is reused.
	op, err := r.client.Create(r.createContext(ctx), &maintenance.CreateChangeFreezeRequest{
		ResourceId: m.ResourceID.ValueString(),
		Reason:     m.Reason.ValueString(),
		StartAt:    timestamppb.New(start),
		EndAt:      timestamppb.New(end),
	})
	if err != nil {
		r.remember(nil, err)
		resp.Diagnostics.AddError("Cannot create change freeze", err.Error())
		return
	}
	// The upstream Create loses the new ID if its follow-up Get fails.
	// The operation already returns the freeze, so persist it directly.
	f, err := op.Wait(ctx)
	if err != nil {
		r.remember(op.Abstract(), err)
		resp.Diagnostics.AddError("Cannot wait for change freeze creation", err.Error())
		return
	}
	if f.GetId() == "" {
		r.remember(op.Abstract(), nil)
		resp.Diagnostics.AddError("Missing change freeze ID", "The create operation did not return a change freeze ID.")
		return
	}
	r.recordReplacement(m.ResourceID.ValueString(), f.GetId())
	m.observe(f)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

type backupRetentionPolicy struct {
	settingResource
	mdbSetting
	observeOnly bool
}

func (p Provider) newMongoDBBackupRetentionPolicy() resource.Resource {
	return &backupRetentionPolicy{
		settingResource: mongoPolicy.NewResource().(settingResource),
		mdbSetting:      p.setting,
		observeOnly:     p.observeOnly,
	}
}

func (r *backupRetentionPolicy) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	m := mongoPolicy.NewYandexMdbMongodbBackupRetentionPolicyModel()
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var result mdb.BackupRetentionPolicy
	if err := r.recoverCreate(ctx, &result, result.GetPolicyId); err != nil {
		resp.Diagnostics.AddError("Checking retention policy creation", err.Error())
		return
	}
	switch {
	case result.GetPolicyId() != "":
		if result.GetClusterId() != m.ClusterId.ValueString() {
			resp.Diagnostics.AddError("Backup retention policy cluster mismatch", "The new policy belongs to a different cluster.")
			return
		}
		if err := r.finishCreate(ctx, m.ClusterId.ValueString(), result.GetPolicyId()); err != nil {
			resp.Diagnostics.AddError("Saving retention policy creation", err.Error())
			return
		}
		m.ID = types.StringValue(result.GetPolicyId())
	case m.ID.ValueString() == "":
		resp.State.RemoveResource(ctx)
		return
	case !r.matches(m.ClusterId, m.ID, m.PolicyId):
		resp.Diagnostics.AddError("Backup retention policy ID mismatch", "The observed policy does not match the external name.")
		return
	}
	// Terraform prefers policy_id, which can still refer to the old policy.
	m.PolicyId = m.ID
	resp.Diagnostics.Append(req.State.Set(ctx, &m)...)
	if !resp.Diagnostics.HasError() {
		r.settingResource.Read(ctx, req, resp)
	}
}

func (r *backupRetentionPolicy) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	m := mongoPolicy.NewYandexMdbMongodbBackupRetentionPolicyModel()
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	timeout, ds := m.Timeouts.Create(ctx, mdbSettingTimeout)
	resp.Diagnostics.Append(ds...)
	input := &mongoapi.CreateBackupRetentionPolicyRequest{
		ClusterId: m.ClusterId.ValueString(), PolicyName: m.PolicyName.ValueString(),
		Description: m.Description.ValueString(), RetainForDays: m.RetainForDays.ValueInt64(),
	}
	if !m.Cron.IsNull() && !m.Cron.IsUnknown() {
		cron := mongoPolicy.NewYandexMdbMongodbBackupRetentionPolicyCronModel()
		resp.Diagnostics.Append(m.Cron.As(ctx, &cron, basetypes.ObjectAsOptions{UnhandledUnknownAsEmpty: true})...)
		input.Cron = &mdb.CronTab{
			DayOfMonth: cron.DayOfMonth.ValueString(), DayOfWeek: cron.DayOfWeek.ValueString(),
			Month: cron.Month.ValueString(), Hour: cron.Hour.ValueString(), Minute: cron.Minute.ValueString(),
		}
	}
	if resp.Diagnostics.HasError() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	op, err := mongodb.NewBackupRetentionPolicyClient(r.sdk).Create(r.createContext(ctx), input)
	if err != nil {
		r.remember(nil, err)
		resp.Diagnostics.AddError("Cannot create backup retention policy", err.Error())
		return
	}
	// The operation already contains the policy. A second Get in Terraform
	// Create can fail and leave the controller without an ID for deletion.
	policy, err := op.Wait(ctx)
	if err != nil {
		r.remember(op.Abstract(), err)
		resp.Diagnostics.AddError("Cannot wait for backup retention policy creation", err.Error())
		return
	}
	if policy.GetPolicyId() == "" {
		r.remember(op.Abstract(), nil)
		resp.Diagnostics.AddError("Missing policy ID", "The create operation did not return a backup retention policy ID.")
		return
	}
	r.recordReplacement(m.ClusterId.ValueString(), policy.GetPolicyId())
	m.ID = types.StringValue(policy.GetPolicyId())
	m.PolicyId = m.ID
	m.CreatedAt = types.StringValue(policy.GetCreatedAt().AsTime().Format(time.RFC3339))
	m.Description = types.StringValue(policy.GetDescription())
	m.RetainForDays = types.Int64Value(policy.GetRetainForDays())
	attrs := m.Cron.AttributeTypes(ctx)
	m.Cron = types.ObjectNull(attrs)
	if schedule := policy.GetCron(); schedule != nil {
		cron := mongoPolicy.NewYandexMdbMongodbBackupRetentionPolicyCronModel()
		cron.DayOfMonth = types.StringValue(schedule.GetDayOfMonth())
		cron.DayOfWeek = types.StringValue(schedule.GetDayOfWeek())
		cron.Month = types.StringValue(schedule.GetMonth())
		cron.Hour = types.StringValue(schedule.GetHour())
		cron.Minute = types.StringValue(schedule.GetMinute())
		value, ds := types.ObjectValueFrom(ctx, attrs, cron)
		resp.Diagnostics.Append(ds...)
		m.Cron = value
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *backupRetentionPolicy) ModifyPlan(_ context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if r.observeOnly && !req.State.Raw.IsNull() && !req.Plan.Raw.IsNull() {
		resp.Plan.Raw = req.State.Raw
	}
}

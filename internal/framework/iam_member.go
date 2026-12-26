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

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/yandex-cloud/go-genproto/yandex/cloud/access"
	iam "github.com/yandex-cloud/terraform-provider-yandex/yandex/services/iam/framework/iam_access"
	kubernetes "github.com/yandex-cloud/terraform-provider-yandex/yandex/services/k8s/framework/yandex_kubernetes_cluster_iam_member"
	ydb "github.com/yandex-cloud/terraform-provider-yandex/yandex/services/ydb/framework/yandex_ydb_database_iam_member"
)

type memberResource interface {
	resource.ResourceWithConfigure
	resource.ResourceWithImportState
}

type iamMember struct {
	memberResource
}

func newKubernetesClusterIAMMember() resource.Resource {
	return &iamMember{&kubernetes.IAMMemberUpdater{}}
}

type ydbIAMMember struct {
	iamMember
	pending grantWrite
}

func (p Provider) newYDBDatabaseIAMMember() resource.Resource {
	p.pending.grantTarget = ydbGrants
	return &ydbIAMMember{iamMember: iamMember{&ydb.IAMMemberUpdater{}}, pending: p.pending}
}

func (m *ydbIAMMember) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	if err := m.pending.checkOperation(ctx); err != nil {
		resp.Diagnostics.AddError("Checking YDB IAM operation", err.Error())
		return
	}
	m.memberResource.Read(ctx, req, resp)
	if !resp.Diagnostics.HasError() && !resp.State.Raw.IsNull() {
		m.pending.clear()
	}
}

func (m *ydbIAMMember) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	if m.pending.object == nil {
		m.memberResource.Create(ctx, req, resp)
		return
	}
	var id string
	resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root("database_id"), &id)...)
	grant := iam.GetResourceIamMemberFromState(ctx, req.Plan, &resp.Diagnostics)
	if resp.Diagnostics.HasError() || grant == nil {
		resp.Diagnostics.AddError("Invalid YDB IAM grant", "Specify a database, role and member in type:id format.")
		return
	}
	add := &access.AccessBindingDelta{Action: access.AccessBindingAction_ADD, AccessBinding: grant}
	if err := m.pending.apply(ctx, id, grant.GetRoleId(), []*access.AccessBindingDelta{add}, true); err != nil {
		resp.Diagnostics.AddError("Adding YDB IAM member", err.Error())
		return
	}
	m.pending.clear()
	resp.State = tfsdk.State(req.Plan)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), id+"/"+grant.GetRoleId()+"/"+iam.CanonicalMember(grant))...)
	waitForGrants(ctx, resp)
}

// Terraform requires replacement for every identity field. Its empty Update
// leaves the old sleep_after in state, so Upjet keeps planning the same update.
func (*iamMember) Update(_ context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	resp.State = tfsdk.State(req.Plan)
}

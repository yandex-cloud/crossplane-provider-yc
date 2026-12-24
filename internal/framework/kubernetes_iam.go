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

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	binding "github.com/yandex-cloud/terraform-provider-yandex/yandex/services/k8s/framework/yandex_kubernetes_cluster_iam_binding"
	member "github.com/yandex-cloud/terraform-provider-yandex/yandex/services/k8s/framework/yandex_kubernetes_cluster_iam_member"
)

func newKubernetesClusterIAMBinding() resource.Resource {
	return protectedBinding(&binding.IAMUpdater{}, "cluster_id")
}

func newKubernetesClusterIAMMember() resource.Resource {
	return &kubernetesClusterIAMMember{}
}

type kubernetesClusterIAMMember struct {
	member.IAMMemberUpdater
}

// Terraform requires replacement for every identity field. Its empty Update
// leaves the old sleep_after in state, so Upjet keeps planning the same update.
func (*kubernetesClusterIAMMember) Update(_ context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	resp.State = tfsdk.State(req.Plan)
}

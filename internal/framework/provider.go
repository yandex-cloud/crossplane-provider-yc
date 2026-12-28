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

// Package framework assembles the managed resources that Upjet uses from the
// public service packages. The upstream provider constructor is internal.
package framework

import (
	"context"
	"slices"

	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	xpresource "github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/yandex-cloud/terraform-provider-yandex/yandex"
	configuration "github.com/yandex-cloud/terraform-provider-yandex/yandex/providerconfig/framework"
	"github.com/yandex-cloud/terraform-provider-yandex/yandex/services/certificatemanager/framework/yandex_cm_certificate_iam_member"
	"github.com/yandex-cloud/terraform-provider-yandex/yandex/services/compute/framework/yandex_compute_disk_iam_binding"
	"github.com/yandex-cloud/terraform-provider-yandex/yandex/services/compute/framework/yandex_compute_disk_placement_group"
	"github.com/yandex-cloud/terraform-provider-yandex/yandex/services/compute/framework/yandex_compute_filesystem"
	"github.com/yandex-cloud/terraform-provider-yandex/yandex/services/compute/framework/yandex_compute_gpu_cluster"
	"github.com/yandex-cloud/terraform-provider-yandex/yandex/services/containerregistry/framework/yandex_container_registry"
	"github.com/yandex-cloud/terraform-provider-yandex/yandex/services/containerregistry/framework/yandex_container_repository"
	"github.com/yandex-cloud/terraform-provider-yandex/yandex/services/datatransfer/framework/yandex_datatransfer_endpoint"
	"github.com/yandex-cloud/terraform-provider-yandex/yandex/services/datatransfer/framework/yandex_datatransfer_transfer"
	"github.com/yandex-cloud/terraform-provider-yandex/yandex/services/iam/framework/yandex_iam_service_account"
	"github.com/yandex-cloud/terraform-provider-yandex/yandex/services/iam/framework/yandex_iam_service_account_iam_binding"
	"github.com/yandex-cloud/terraform-provider-yandex/yandex/services/iam/framework/yandex_iam_service_account_iam_member"
	"github.com/yandex-cloud/terraform-provider-yandex/yandex/services/kms/framework/yandex_kms_symmetric_key"
	"github.com/yandex-cloud/terraform-provider-yandex/yandex/services/kms/framework/yandex_kms_symmetric_key_iam_binding"
	"github.com/yandex-cloud/terraform-provider-yandex/yandex/services/loadbalancer/framework/yandex_lb_target_group"
	"github.com/yandex-cloud/terraform-provider-yandex/yandex/services/mdb/mongodb/framework/mdb_mongodb_database"
	"github.com/yandex-cloud/terraform-provider-yandex/yandex/services/mdb/mongodb/framework/mdb_mongodb_user"
	"github.com/yandex-cloud/terraform-provider-yandex/yandex/services/organizationmanager/framework/yandex_organizationmanager_group"
	"github.com/yandex-cloud/terraform-provider-yandex/yandex/services/organizationmanager/framework/yandex_organizationmanager_group_iam_member"
	"github.com/yandex-cloud/terraform-provider-yandex/yandex/services/organizationmanager/framework/yandex_organizationmanager_organization_iam_binding"
	"github.com/yandex-cloud/terraform-provider-yandex/yandex/services/resourcemanager/framework/yandex_resourcemanager_cloud"
	"github.com/yandex-cloud/terraform-provider-yandex/yandex/services/resourcemanager/framework/yandex_resourcemanager_cloud_iam_binding"
	"github.com/yandex-cloud/terraform-provider-yandex/yandex/services/resourcemanager/framework/yandex_resourcemanager_cloud_iam_member"
	"github.com/yandex-cloud/terraform-provider-yandex/yandex/services/resourcemanager/framework/yandex_resourcemanager_folder"
	"github.com/yandex-cloud/terraform-provider-yandex/yandex/services/resourcemanager/framework/yandex_resourcemanager_folder_iam_binding"
	"github.com/yandex-cloud/terraform-provider-yandex/yandex/services/resourcemanager/framework/yandex_resourcemanager_folder_iam_member"
	"github.com/yandex-cloud/terraform-provider-yandex/yandex/services/vpc/framework/vpc_security_group_rule"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const providerName = "yandex"

// Provider uses the SDK client configured for the current reconciliation.
// Generation only requires metadata and resource factories.
type Provider struct {
	SDKConfig   *yandex.Config
	observeOnly bool
	setting     mdbSetting
	pending     grantWrite
}

// NewProvider distinguishes a managed update from an observation before
// import or deletion. Upjet asks Terraform to plan in all three cases.
func NewProvider(sdk *yandex.Config, mg xpresource.Managed, kube client.Writer) Provider {
	policies := mg.GetManagementPolicies()
	readOnly := len(policies) > 0 &&
		!slices.Contains(policies, xpv2.ManagementActionAll) &&
		!slices.Contains(policies, xpv2.ManagementActionCreate) &&
		!slices.Contains(policies, xpv2.ManagementActionUpdate)
	p := Provider{
		SDKConfig:   sdk,
		observeOnly: readOnly || mg.GetDeletionTimestamp() != nil,
		setting: mdbSetting{
			uid:          string(mg.GetUID()),
			externalName: meta.GetExternalName(mg),
			created:      !meta.GetExternalCreateSucceeded(mg).IsZero(),
		},
	}
	// Capture ownership before Observe can populate the external name.
	if sdk != nil {
		p.setting.object, p.setting.sdk, p.setting.kube = mg, sdk.SDK, kube
		p.pending = grantWrite{object: mg, kube: kube, sdk: sdk.SDK, owned: meta.GetExternalName(mg) != ""}
	}
	return p
}

func (Provider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = providerName
}

func (p Provider) Resources(context.Context) []func() resource.Resource {
	return []func() resource.Resource{
		newCertificateIAMBinding,
		yandex_cm_certificate_iam_member.NewResource,
		yandex_compute_disk_iam_binding.NewResource,
		yandex_compute_disk_placement_group.NewResource,
		newDiskPlacementGroupIAMBinding,
		yandex_compute_filesystem.NewResource,
		newFilesystemIAMBinding,
		yandex_compute_gpu_cluster.NewResource,
		newGpuClusterIAMBinding,
		newImageIAMBinding,
		newInstanceIAMBinding,
		newPlacementGroupIAMBinding,
		newSnapshotIAMBinding,
		newSnapshotScheduleIAMBinding,
		yandex_container_registry.NewResource,
		yandex_container_repository.NewResource,
		yandex_datatransfer_endpoint.NewResource,
		yandex_datatransfer_transfer.NewResource,
		newDNSZoneIAMBinding,
		yandex_iam_service_account.NewResource,
		yandex_iam_service_account_iam_binding.NewResource,
		yandex_iam_service_account_iam_member.NewResource,
		newKubernetesClusterIAMBinding,
		newKubernetesClusterIAMMember,
		yandex_kms_symmetric_key.NewResource,
		yandex_kms_symmetric_key_iam_binding.NewResource,
		yandex_lb_target_group.NewResource,
		p.newKafkaClusterIAMBinding,
		p.newKafkaClusterChangeFreeze,
		p.newMongoDBClusterIAMBinding,
		p.newMongoDBClusterChangeFreeze,
		p.newMongoDBBackupRetentionPolicy,
		mdb_mongodb_database.NewResource,
		mdb_mongodb_user.NewResource,
		p.newOpenSearchCluster,
		newOpenSearchClusterIAMBinding,
		p.newOpenSearchClusterChangeFreeze,
		yandex_organizationmanager_group.NewResource,
		yandex_organizationmanager_group_iam_member.NewResource,
		yandex_organizationmanager_organization_iam_binding.NewResource,
		yandex_resourcemanager_cloud.NewResource,
		yandex_resourcemanager_cloud_iam_binding.NewResource,
		yandex_resourcemanager_cloud_iam_member.NewResource,
		yandex_resourcemanager_folder.NewResource,
		yandex_resourcemanager_folder_iam_binding.NewResource,
		yandex_resourcemanager_folder_iam_member.NewResource,
		vpc_security_group_rule.NewResource,
		p.newYDBDatabaseIAMBinding,
		p.newYDBDatabaseIAMMember,
	}
}

func (Provider) DataSources(context.Context) []func() datasource.DataSource {
	return nil
}

// IncludeList derives Upjet's exact matches from the same factories used at runtime.
func IncludeList() []string {
	ctx := context.Background()
	factories := Provider{}.Resources(ctx)
	names := make([]string, 0, len(factories))
	for _, factory := range factories {
		var meta resource.MetadataResponse
		factory().Metadata(ctx, resource.MetadataRequest{ProviderTypeName: providerName}, &meta)
		names = append(names, "^"+meta.TypeName+"$")
	}
	return names
}

// Schema describes the settings passed by TerraformSetupBuilder to Upjet.
func (Provider) Schema(_ context.Context, _ provider.SchemaRequest, resp *provider.SchemaResponse) {
	resp.Schema.Attributes = map[string]schema.Attribute{
		"cloud_id":                 schema.StringAttribute{Optional: true},
		"folder_id":                schema.StringAttribute{Optional: true},
		"endpoint":                 schema.StringAttribute{Optional: true},
		"yq_endpoint":              schema.StringAttribute{Optional: true},
		"storage_endpoint":         schema.StringAttribute{Optional: true},
		"storage_access_key":       schema.StringAttribute{Optional: true},
		"storage_secret_key":       schema.StringAttribute{Optional: true, Sensitive: true},
		"token":                    schema.StringAttribute{Optional: true, Sensitive: true},
		"service_account_key_file": schema.StringAttribute{Optional: true, Sensitive: true},
	}
}

func (p Provider) Configure(_ context.Context, _ provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	// All registered resources use the common SDK client and location defaults.
	// Keep credentials and their lifetime with the SDK that resolved them.
	sdk := p.SDKConfig
	if sdk == nil || sdk.SDK == nil {
		resp.Diagnostics.AddError("Missing Yandex Cloud SDK client", "Configure the Terraform SDK provider before using Framework resources.")
		return
	}
	cfg := &configuration.Config{}
	cfg.SDKv2 = sdk.SDK
	cfg.ProviderState.CloudID = types.StringValue(sdk.CloudID)
	cfg.ProviderState.FolderID = types.StringValue(sdk.FolderID)
	cfg.ProviderState.OrganizationID = types.StringValue(sdk.OrganizationID)
	cfg.ProviderState.Region = types.StringValue(sdk.Region)
	cfg.ProviderState.Zone = types.StringValue(sdk.Zone)
	resp.ResourceData = cfg.CoreConfig()
}

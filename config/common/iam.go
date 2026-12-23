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

package common

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strings"

	"github.com/crossplane/upjet/v2/pkg/config"
)

// IAMExternalName reconstructs an IAM resource's external name from its
// identity fields when the Terraform provider does not return an ID in state.
func IAMExternalName(identityFields ...string) config.ExternalName {
	fields := append([]string(nil), identityFields...)

	return config.ExternalName{
		SetIdentifierArgumentFn: config.NopSetIdentifierArgument,
		GetExternalNameFn: func(tfState map[string]any) (string, error) {
			if id, ok := tfState["id"].(string); ok && id != "" {
				return id, nil
			}

			values := make([]string, 0, len(fields))
			for _, field := range fields {
				value, ok := tfState[field].(string)
				if !ok || value == "" {
					return "", fmt.Errorf("cannot reconstruct IAM external name: field %q is missing or empty in Terraform state", field)
				}
				values = append(values, value)
			}

			id := strings.Join(values, "/")
			// Mirror the provider's cloud and folder IAM member IDs so
			// different conditions on the same role and member stay distinct.
			if expression, _ := tfState["cel_expression"].(string); expression != "" {
				hash := sha256.Sum256([]byte(expression))
				id += fmt.Sprintf("/&%x", hash[:8])
			}
			return id, nil
		},
		GetIDFn:                config.ExternalNameAsID,
		DisableNameInitializer: true,
		IdentifierFields:       fields,
	}
}

// IAMBindingExternalName accepts both the Terraform import key and the state ID.
// Upjet reconstructs Framework state directly, without calling ImportState.
func IAMBindingExternalName(idField string) config.ExternalName {
	name := IAMExternalName(idField, "role")
	name.GetIDFn = func(_ context.Context, external string, params, _ map[string]any) (string, error) {
		if external == "" {
			return "", nil
		}
		target, _ := params[idField].(string)
		role, _ := params["role"].(string)
		id := target + "/" + role
		if target == "" || role == "" || (external != id && external != target+","+role) {
			return "", fmt.Errorf("%s and role must match the binding external name %q", idField, external)
		}
		return id, nil
	}
	name.GetImportIDFn = func(ctx context.Context, external string, params, setup map[string]any) (string, error) {
		id, err := name.GetIDFn(ctx, external, params, setup)
		return strings.Replace(id, "/", ",", 1), err
	}
	return name
}

// ConfigureIAM reuses the service account reference for all IAM grants in this scope.
func ConfigureIAM(p *config.Provider, serviceAccount config.Reference) {
	ConfigureCertificateManager(p, serviceAccount)
	configureComputeIAMBindings(p, serviceAccount)

	// References within the IAM API group use the unqualified type name.
	localMember := serviceAccount
	localMember.Type = ServiceAccountType
	configureServiceAccounts(p, localMember)
	configureResourceManagerIAM(p, localMember)
}

func configureComputeIAMBindings(p *config.Provider, serviceAccount config.Reference) {
	// Disk keeps the original provider's state ID convention.
	p.AddResourceConfigurator("yandex_compute_disk_iam_binding", func(r *config.Resource) {
		r.ExternalName = IAMExternalName("disk_id", "role")
		r.References["disk_id"] = config.Reference{Type: "Disk"}
		r.References["members"] = serviceAccount
	})

	for target, kind := range map[string]string{
		"disk_placement_group": "DiskPlacementGroup",
		"filesystem":           "Filesystem",
		"gpu_cluster":          "GpuCluster",
		"image":                "Image",
		"instance":             "Instance",
		"placement_group":      "PlacementGroup",
		"snapshot":             "Snapshot",
		"snapshot_schedule":    "SnapshotSchedule",
	} {
		p.AddResourceConfigurator("yandex_compute_"+target+"_iam_binding", func(r *config.Resource) {
			idField := target + "_id"
			r.ExternalName = IAMBindingExternalName(idField)
			r.References[idField] = config.Reference{Type: kind}
			r.References["members"] = serviceAccount
		})
	}
}

func configureResourceManagerIAM(p *config.Provider, serviceAccount config.Reference) {
	member := func(name, idField string) {
		p.AddResourceConfigurator(name, func(r *config.Resource) {
			r.ShortGroup = "iam"
			r.ExternalName = IAMExternalName(idField, "role", "member")
			r.References["member"] = serviceAccount
		})
	}
	binding := func(name, idField string, members config.Reference) {
		p.AddResourceConfigurator(name, func(r *config.Resource) {
			r.ShortGroup = "iam"
			r.ExternalName = IAMExternalName(idField, "role")
			r.References["members"] = members
		})
	}

	member("yandex_organizationmanager_group_iam_member", "group_id")
	member("yandex_resourcemanager_cloud_iam_member", "cloud_id")
	member("yandex_resourcemanager_folder_iam_member", "folder_id")
	binding("yandex_organizationmanager_organization_iam_binding", "organization_id", serviceAccount)
	binding("yandex_resourcemanager_cloud_iam_binding", "cloud_id", serviceAccount)

	// Preserve the plural reference fields on the existing folder binding.
	folderMember := serviceAccount
	folderMember.RefFieldName = "ServiceAccountsRef"
	folderMember.SelectorFieldName = "ServiceAccountsSelector"
	binding("yandex_resourcemanager_folder_iam_binding", "folder_id", folderMember)
}

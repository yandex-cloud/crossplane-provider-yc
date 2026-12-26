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
	"fmt"
	"strings"
	"time"

	"github.com/crossplane/upjet/v2/pkg/config"
)

// ConfigureOpenSearch registers the same resources and references in both API scopes.
func ConfigureOpenSearch(p *config.Provider, vpc string, serviceAccount config.Reference, connectionDetails func(map[string]any) map[string][]byte) {
	p.AddResourceConfigurator("yandex_mdb_opensearch_cluster", func(r *config.Resource) {
		// The API always sets cluster_id to id. Import with the external name.
		r.TerraformResource.Schema["cluster_id"].Optional = false
		r.TerraformConfigurationInjector = normalizeOpenSearchRoles
		r.References["network_id"] = config.Reference{Type: vpc + ".Network"}
		r.References["security_group_ids"] = config.Reference{Type: vpc + ".SecurityGroup"}
		for _, group := range []string{"opensearch", "dashboards"} {
			r.References["config."+group+".node_groups.subnet_ids"] = config.Reference{Type: vpc + ".Subnet"}
		}
		// The API returns both disk units. The provider accepts only one as input.
		r.LateInitializer.IgnoredFields = append(r.LateInitializer.IgnoredFields,
			"config.opensearch.node_groups.resources.disk_size", "config.opensearch.node_groups.resources.disk_size_gb",
			"config.dashboards.node_groups.resources.disk_size", "config.dashboards.node_groups.resources.disk_size_gb",
			"config.opensearch.node_groups.disk_size_autoscaling.disk_size_limit", "config.opensearch.node_groups.disk_size_autoscaling.disk_size_gb_limit")
		r.UseAsync = true
		r.Sensitive.AdditionalConnectionDetailsFn = func(attr map[string]any) (map[string][]byte, error) {
			return connectionDetails(attr), nil
		}
	})
	configureClusterSettings(p, serviceAccount, "yandex_mdb_opensearch_cluster", "OpensearchCluster")
}

// ConfigureKafkaSettings attaches IAM bindings and change freezes to an existing Kafka cluster.
func ConfigureKafkaSettings(p *config.Provider, serviceAccount config.Reference) {
	configureClusterSettings(p, serviceAccount, "yandex_mdb_kafka_cluster", "KafkaCluster")
	p.AddResourceConfigurator("yandex_mdb_kafka_cluster_iam_binding", func(r *config.Resource) {
		// Persist the grant or pending operation ID with the result of Create.
		r.UseAsync = false
		r.ExternalName.TFPluginFrameworkOptions.ComputedIdentifierAttributes = []string{"id"}
	})
	p.AddResourceConfigurator("yandex_mdb_kafka_cluster_change_freeze", func(r *config.Resource) {
		// Save the external name before reporting a successful create. The
		// async connector only caches it until the next observation.
		r.UseAsync = false
	})
}

func configureClusterSettings(p *config.Provider, serviceAccount config.Reference, resource, kind string) {
	cluster := config.Reference{Type: kind}
	p.AddResourceConfigurator(resource+"_iam_binding", func(r *config.Resource) {
		r.ExternalName = IAMBindingExternalName("cluster_id")
		r.References["cluster_id"] = cluster
		r.References["members"] = serviceAccount
	})
	p.AddResourceConfigurator(resource+"_change_freeze", func(r *config.Resource) {
		r.ExternalName = freezeExternalName()
		r.TerraformConfigurationInjector = normalizeFreezeTimes
		r.References["resource_id"] = cluster
		// The Terraform reader prefers this field over id. Only expose it in status.
		r.TerraformResource.Schema["change_freeze_id"].Optional = false
		// MongoDB already owns the unqualified Timeouts types in this API version.
		for _, name := range []string{"TimeoutsParameters", "TimeoutsInitParameters", "TimeoutsObservation"} {
			r.OverrideFieldNames[name] = kind + "ChangeFreeze" + name //nolint:staticcheck // PreviousVersions cannot resolve same-version collisions.
		}
	})
}

// The API returns UTC timestamps and the Terraform planner compares strings.
// Validate on Create so a typo cannot block observation or deletion.
func normalizeFreezeTimes(_, params map[string]any) error {
	for _, field := range []string{"start_at", "end_at"} {
		value, _ := params[field].(string)
		if instant, err := time.Parse(time.RFC3339, value); err == nil {
			params[field] = instant.UTC().Format(time.RFC3339Nano)
		}
	}
	return nil
}

// On import there is no prior node group state to preserve the user's
// casing. Match the API's enum names so Upjet does not plan a role change.
func normalizeOpenSearchRoles(_, params map[string]any) error {
	cfg, _ := params["config"].(map[string]any)
	search, _ := cfg["opensearch"].(map[string]any)
	groups, _ := search["node_groups"].([]any)
	for _, entry := range groups {
		group, _ := entry.(map[string]any)
		roles, _ := group["roles"].([]any)
		for i, value := range roles {
			if role, ok := value.(string); ok {
				roles[i] = strings.ToUpper(role)
			}
		}
	}
	return nil
}

// The API looks up freezes by their own ID and does not return the parent.
// Keep the full import key on the CR so a cold read can reconstruct both.
func freezeExternalName() config.ExternalName {
	name := config.IdentifierFromProvider
	name.IdentifierFields = []string{"resource_id"}
	name.SetIdentifierArgumentFn = func(params map[string]any, external string) {
		if parent, _, ok := strings.Cut(external, ":"); ok && params["resource_id"] == nil {
			params["resource_id"] = parent
		}
	}
	name.GetExternalNameFn = func(state map[string]any) (string, error) {
		parent, _ := state["resource_id"].(string)
		id, _ := state["id"].(string)
		if parent == "" || id == "" {
			return "", fmt.Errorf("change freeze requires both resource_id and id in state")
		}
		return parent + ":" + id, nil
	}
	name.GetIDFn = func(_ context.Context, external string, params, _ map[string]any) (string, error) {
		if external == "" {
			return "", nil
		}
		parent, id, ok := strings.Cut(external, ":")
		if !ok || parent == "" || id == "" || strings.Contains(id, ":") || strings.ContainsAny(external, " \n\t\r") {
			return "", fmt.Errorf("expected change freeze external name resource_id:change_freeze_id")
		}
		if params["resource_id"] != parent {
			return "", fmt.Errorf("resourceId must match the cluster in the change freeze external name %q", external)
		}
		return id, nil
	}
	name.GetImportIDFn = func(ctx context.Context, external string, params, setup map[string]any) (string, error) {
		if _, err := name.GetIDFn(ctx, external, params, setup); err != nil {
			return "", err
		}
		return external, nil
	}
	return name
}

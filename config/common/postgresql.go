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
	"strconv"

	"github.com/crossplane/crossplane-runtime/v2/pkg/fieldpath"
	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/managed"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	"github.com/crossplane/upjet/v2/pkg/config"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// ConfigurePostgreSQLCluster applies the same compatibility rules in both API scopes.
func ConfigurePostgreSQLCluster(r *config.Resource) {
	ConfigurePostgreSQLPoolDiscard(r)

	// Older clusters may report CLIENT_TLS_MODE_UNSPECIFIED. Terraform accepts
	// only ALLOW and REQUIRE as inputs, so leave the mode unset unless requested.
	r.LateInitializer.IgnoredFields = append(r.LateInitializer.IgnoredFields, "config.client_tls_mode")

	// The scraped balancer description applies to every field named enabled.
	// Use the schema's per-field descriptions instead.
	if r.MetaResource != nil {
		delete(r.MetaResource.ArgumentDocs, "enabled")
	}
}

// ConfigurePostgreSQLPoolDiscard keeps the v1alpha1 boolean after Terraform
// removed it in favor of a string that also accepts "unspecified".
func ConfigurePostgreSQLPoolDiscard(r *config.Resource) {
	pooler := config.GetSchema(r.TerraformResource, "config.pooler_config").Elem.(*schema.Resource)
	pooler.Schema["pool_discard"] = &schema.Schema{
		Type:        schema.TypeBool,
		Optional:    true,
		Description: "Deprecated. Use poolerPoolDiscard instead.",
	}
	// The two fields represent one setting. Never copy a second spelling
	// from observed state into the user's desired configuration.
	r.LateInitializer.IgnoredFields = append(r.LateInitializer.IgnoredFields,
		"config.pooler_config.pool_discard", "config.pooler_config.pooler_pool_discard")
	r.TerraformConversions = append(r.TerraformConversions, poolDiscardConversion{})
	r.InitializerFns = append(r.InitializerFns, func(client.Client) managed.Initializer {
		return managed.InitializerFn(normalizeInitPoolDiscard)
	})
}

// Upjet computes lifecycle.ignore_changes before TerraformConversions. Normalize
// the keys before it compares initProvider with forProvider so it never emits a
// path to the removed Terraform attribute, even when both blocks set pool options.
func normalizeInitPoolDiscard(_ context.Context, mg resource.Managed) error {
	p, err := fieldpath.PaveObject(mg)
	if err != nil {
		return err
	}
	const path = ".config[0].poolerConfig[0]"
	init, err := p.GetValue("spec.initProvider" + path)
	if fieldpath.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	settings, ok := init.(map[string]any)
	if !ok || (settings["poolDiscard"] == nil && settings["poolerPoolDiscard"] == nil) {
		return nil
	}
	if err := convertPoolDiscard(settings, "poolDiscard", "poolerPoolDiscard"); err != nil {
		return err
	}
	desired, err := p.GetValue("spec.forProvider" + path)
	if err != nil && !fieldpath.IsNotFound(err) {
		return err
	}
	if m, ok := desired.(map[string]any); ok {
		if err := convertPoolDiscard(m, "poolDiscard", "poolerPoolDiscard"); err != nil {
			return err
		}
	}
	return runtime.DefaultUnstructuredConverter.FromUnstructured(p.UnstructuredContent(), mg)
}

type poolDiscardConversion struct{}

func (poolDiscardConversion) Convert(params map[string]any, _ *config.Resource, mode config.Mode) (map[string]any, error) {
	// Both blocks are singleton lists.
	v, err := fieldpath.Pave(params).GetValue("config[0].pooler_config[0]")
	if fieldpath.IsNotFound(err) {
		return params, nil
	}
	if err != nil {
		return nil, err
	}
	pooler, ok := v.(map[string]any)
	if !ok {
		return params, nil
	}
	const legacy, current = "pool_discard", "pooler_pool_discard"
	if mode == config.FromTerraform {
		switch pooler[current] {
		case "true", "false":
			pooler[legacy] = pooler[current] == "true"
		}
		return params, nil
	}

	// Upjet also converts the saved observation before Terraform can refresh
	// it. Only the observation has an ID. Older states may contain both
	// fields, with the unused one set to its zero value by the SDK.
	if _, observed := params["id"]; observed {
		if value, _ := pooler[current].(string); value != "" {
			delete(pooler, legacy)
		} else {
			delete(pooler, current)
		}
	}
	return params, convertPoolDiscard(pooler, legacy, current)
}

func convertPoolDiscard(pooler map[string]any, legacy, current string) error {
	if value, ok := pooler[legacy].(bool); ok {
		s := strconv.FormatBool(value)
		if currentValue := pooler[current]; currentValue != nil && currentValue != s {
			return fmt.Errorf("conflicting PostgreSQL poolDiscard and poolerPoolDiscard values")
		}
		pooler[current] = s
	}
	delete(pooler, legacy)
	return nil
}

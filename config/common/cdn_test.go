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

package common_test

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"

	"github.com/crossplane/crossplane-runtime/v2/pkg/logging"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	xpresource "github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	ujconfig "github.com/crossplane/upjet/v2/pkg/config"
	"github.com/crossplane/upjet/v2/pkg/controller"
	"github.com/crossplane/upjet/v2/pkg/resource"
	ujterraform "github.com/crossplane/upjet/v2/pkg/terraform"
	"github.com/google/go-cmp/cmp"
	"github.com/hashicorp/go-cty/cty"
	"github.com/hashicorp/terraform-plugin-sdk/v2/diag"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
	"github.com/hashicorp/terraform-plugin-sdk/v2/terraform"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	cluster "github.com/yandex-cloud/crossplane-provider-yc/apis/cluster/cdn/v1alpha1"
	namespaced "github.com/yandex-cloud/crossplane-provider-yc/apis/namespaced/cdn/v1alpha1"
	"github.com/yandex-cloud/crossplane-provider-yc/config"
)

func TestCDNOriginGroupID(t *testing.T) {
	// This ID was rounded to 1681353483473774800 when treated as a float.
	const id = "1681353483473774903"
	scheme := runtime.NewScheme()
	if err := cluster.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := namespaced.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}

	group := &cluster.OriginGroup{}
	group.Name = "origin"
	meta.SetExternalName(group, id)
	nsGroup := &namespaced.OriginGroup{}
	nsGroup.Name, nsGroup.Namespace = "origin", "test"
	meta.SetExternalName(nsGroup, id)
	kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(group, nsGroup).Build()

	mr := &cluster.Resource{}
	mr.Spec.ForProvider.OriginGroupIDRef = &xpv2.Reference{Name: group.Name}
	nsMR := &namespaced.Resource{}
	nsMR.Namespace = nsGroup.Namespace
	nsMR.Spec.ForProvider.OriginGroupIDRef = &xpv2.NamespacedReference{Name: nsGroup.Name}

	for _, obj := range []interface {
		resource.Terraformed
		ResolveReferences(context.Context, client.Reader) error
	}{mr, nsMR} {
		imported := obj.DeepCopyObject().(resource.Terraformed)
		if err := obj.ResolveReferences(t.Context(), kube); err != nil {
			t.Fatal(err)
		}
		params, err := obj.GetParameters()
		if err != nil {
			t.Fatal(err)
		}
		if got := params["origin_group_id"]; got != id {
			t.Errorf("%T resolved origin_group_id = %v, want %s", obj, got, id)
		}

		// Keep the full ID in status even when importing by external name.
		// Never pin a previous group or a server timestamp in the spec.
		observed := map[string]any{"origin_group_id": id, "updated_at": "2026-01-01T00:00:00Z"}
		if err := imported.SetObservation(observed); err != nil {
			t.Fatal(err)
		}
		state, err := imported.GetObservation()
		if err != nil {
			t.Fatal(err)
		}
		if got := state["origin_group_id"]; got != id {
			t.Errorf("%T observed origin_group_id = %v, want %s", obj, got, id)
		}
		raw, err := json.Marshal(state)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := imported.LateInitialize(raw); err != nil {
			t.Fatal(err)
		}
		params, err = imported.GetParameters()
		if err != nil {
			t.Fatal(err)
		}
		if params["origin_group_id"] != nil || params["updated_at"] != nil {
			t.Errorf("%T unexpected parameters after import: %v", obj, params)
		}
		if err := imported.SetParameters(map[string]any{"origin_group_name": "new-group"}); err != nil {
			t.Fatal(err)
		}
		if _, err := imported.LateInitialize(raw); err != nil {
			t.Fatal(err)
		}
		params, err = imported.GetParameters()
		if err != nil {
			t.Fatal(err)
		}
		if params["origin_group_name"] != "new-group" || params["origin_group_id"] != nil {
			t.Errorf("%T restored the old ID after switching to a name: %v", obj, params)
		}
		if _, err := obj.LateInitialize([]byte(`{"origin_group_name":"old-group"}`)); err != nil {
			t.Fatal(err)
		}
		params, err = obj.GetParameters()
		if err != nil {
			t.Fatal(err)
		}
		if params["origin_group_id"] != id || params["origin_group_name"] != nil {
			t.Errorf("%T restored the old name after resolving a reference: %v", obj, params)
		}
	}
}

// Match the SDK connector's Observe path, including its sparse RawPlan.
// Observation must succeed even for invalid input because it precedes Delete.
func planCDN(t *testing.T, r *ujconfig.Resource, state *terraform.InstanceState, params map[string]any) *terraform.InstanceDiff {
	t.Helper()
	tf := r.TerraformResource
	block := tf.CoreConfigSchema()
	raw, err := schema.JSONMapToStateValue(params, block)
	if err != nil {
		t.Fatal(err)
	}
	state.RawConfig = raw
	state.RawPlan, err = state.AttrsAsObjectValue(block.ImpliedType())
	if err != nil {
		t.Fatal(err)
	}
	cfg := terraform.NewResourceConfigRaw(params)
	diff, err := schema.InternalMap(tf.Schema).Diff(t.Context(), state, cfg, tf.CustomizeDiff, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	diff, err = r.TerraformCustomDiff(diff, state, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if diff.Empty() {
		t.Fatal("expected a pending change")
	}
	diff.RawConfig = raw
	diff.RawPlan, err = diff.ApplyToValue(cty.EmptyObjectVal, block)
	if err != nil {
		t.Fatal(err)
	}
	return diff
}

func TestCDNWrites(t *testing.T) {
	for name, provider := range map[string]*ujconfig.Provider{
		"Cluster":    config.GetProvider(),
		"Namespaced": config.GetProviderNamespaced(),
	} {
		r := provider.Resources["yandex_cdn_resource"]
		if r.UseAsync {
			t.Errorf("%s: CDN create must record the external name before the next reconciliation", name)
		}
		t.Run(name+"/Validation", func(t *testing.T) {
			const id = "1681353483473774903"
			state := &terraform.InstanceState{ID: "test", Attributes: map[string]string{
				"cname": "cdn.example.com", "origin_group_id": id,
			}}
			// A resolved ID in state is harmless. A stale ID left in spec
			// after replacing a reference with a name would compete with it.
			byName := map[string]any{"cname": "cdn.example.com", "origin_group_name": "new-group"}
			diff := planCDN(t, r, state, byName)
			if result, err := r.UpdateLoopPrevention.UpdateLoopPreventionFunc(diff, nil); result != nil || err != nil {
				t.Fatalf("switching to a name with an observed ID: %v, %v", result, err)
			}

			checkRejectedUpdate := func(params map[string]any) {
				t.Helper()
				diff := planCDN(t, r, state, params)
				if _, err := r.UpdateLoopPrevention.UpdateLoopPreventionFunc(diff, nil); err == nil {
					t.Errorf("expected update to reject %v", params)
				}
				// Upjet sets Destroy on the same diff. RequiresNew must stay
				// false, or SDK Apply would call Create after Delete.
				diff.Destroy = true
				if diff.RequiresNew() {
					t.Errorf("deletion would recreate the resource for %v", params)
				}
			}
			checkRejectedUpdate(map[string]any{"cname": "replacement.example.com", "origin_group_id": "42"})

			for _, params := range []map[string]any{
				{"cname": "cdn.example.com", "origin_group_id": id, "origin_group_name": "new-group"},
				{"cname": "cdn.example.com", "options": []any{map[string]any{"ignore_cookie": true}, map[string]any{"ignore_query_params": true}}},
			} {
				checkRejectedUpdate(params)
				empty := &terraform.InstanceState{}
				create := planCDN(t, r, empty, params)
				_, diags := r.TerraformResource.Apply(t.Context(), empty, create, nil)
				if !diags.HasError() {
					t.Errorf("expected create to reject %v", params)
				}
			}
		})

		t.Run(name+"/Options", func(t *testing.T) {
			for _, tc := range []struct {
				host, next string
				forward    bool
			}{
				{"", "", true},
				{"", "", false},
				{"origin.example.com", "origin.example.com", false},
				{"old.example.com", "new.example.com", false},
			} {
				opts := map[string]any{"ignore_query_params": true}
				if tc.next == "" {
					opts["forward_host_header"] = tc.forward
				} else {
					opts["custom_host_header"] = tc.next
				}
				state := &terraform.InstanceState{ID: "test", Attributes: map[string]string{
					"cname": "cdn.example.com", "options.#": "1", "options.0.ignore_query_params": "false",
					"options.0.custom_host_header": tc.host, "options.0.forward_host_header": strconv.FormatBool(tc.forward),
				}}
				diff := planCDN(t, r, state, map[string]any{"cname": "cdn.example.com", "options": []any{opts}})
				if result, err := r.UpdateLoopPrevention.UpdateLoopPreventionFunc(diff, nil); result != nil || err != nil {
					t.Fatalf("update blocked: %v, %v", result, err)
				}
				plan := diff.RawPlan.GetAttr("options").AsValueSlice()[0]
				if !plan.GetAttr("custom_host_header").RawEquals(cty.StringVal(tc.next)) ||
					!plan.GetAttr("forward_host_header").RawEquals(cty.BoolVal(tc.forward)) ||
					!plan.GetAttr("ignore_query_params").RawEquals(cty.True) {
					t.Errorf("unexpected Host or query parameters after update for %+v", tc)
				}
			}
		})
	}
}

func TestCDNManagedChoicesOverrideInitialValues(t *testing.T) {
	const byID = `{"cname":"cdn.example.com","originGroupId":"42","options":[{
		"ignoreQueryParams":false,"forwardHostHeader":true,"edgeCacheSettings":31,
		"fetchedCompressed":true,"redirectHttpToHttps":true,"ignoreCookie":true,"browserCacheSettings":60}]}`
	const byName = `{"cname":"cdn.example.com","originGroupName":"other","options":[{
		"queryParamsWhitelist":["abc","def"],"customHostHeader":"origin.example.com",
		"edgeCacheSettingsCodes":[{"value":15}],"gzipOn":true,"redirectHttpsToHttp":true,"ignoreCookie":false}]}`
	for _, scope := range []struct {
		provider *ujconfig.Provider
		mr       resource.Terraformed
	}{
		{config.GetProvider(), &cluster.Resource{}},
		{config.GetProviderNamespaced(), &namespaced.Resource{}},
	} {
		for _, tc := range []struct {
			initial, desired string
			want             map[string]any
		}{
			{byID, byName, map[string]any{
				"origin_group_name": "other", "options.0.query_params_whitelist.#": 2,
				"options.0.custom_host_header": "origin.example.com", "options.0.forward_host_header": false,
				"options.0.edge_cache_settings_codes.#": 1, "options.0.ignore_cookie": false,
				"options.0.browser_cache_settings": 120,
				"options.0.gzip_on":                true, "options.0.fetched_compressed": false,
				"options.0.redirect_https_to_http": true, "options.0.redirect_http_to_https": false,
			}},
			{byName, byID, map[string]any{
				"origin_group_id": "42", "origin_group_name": "", "options.0.query_params_whitelist.#": 0,
				"options.0.ignore_query_params": false, "options.0.forward_host_header": true,
				"options.0.custom_host_header": "", "options.0.edge_cache_settings_codes.#": 0,
				"options.0.browser_cache_settings": 60,
				"options.0.edge_cache_settings":    31, "options.0.fetched_compressed": true, "options.0.gzip_on": false,
				"options.0.redirect_http_to_https": true, "options.0.redirect_https_to_http": false,
			}},
			{
				`{"cname":"cdn.example.com","options":[{"edgeCacheSettingsCodes":[{"value":60,"customValues":{"404":60}}]}]}`,
				`{"cname":"cdn.example.com","options":[{"edgeCacheSettingsCodes":[{"value":0,"customValues":{"403":120}}]}]}`,
				map[string]any{
					"options.0.edge_cache_settings_codes.0.value":         0,
					"options.0.edge_cache_settings_codes.0.custom_values": map[string]any{"403": 120},
				},
			},
			{
				`{"cname":"cdn.example.com","options":[{"queryParamsWhitelist":["abc","def"],"browserCacheSettings":60}]}`,
				`{"cname":"cdn.example.com","options":[{"queryParamsWhitelist":["version"],"browserCacheSettings":0}]}`,
				map[string]any{
					"options.0.query_params_whitelist": []any{"version"},
					"options.0.browser_cache_settings": 0,
				},
			},
		} {
			mr := scope.mr.DeepCopyObject().(resource.Terraformed)
			manifest := `{"spec":{"managementPolicies":["Observe","Update"],"initProvider":` + tc.initial + `,"forProvider":` + tc.desired + `}}`
			if err := json.Unmarshal([]byte(manifest), mr); err != nil {
				t.Fatal(err)
			}
			meta.SetExternalName(mr, "resource")
			state, err := mr.GetInitParameters()
			if err != nil {
				t.Fatal(err)
			}
			state["id"] = "resource"
			// A drifted init-only setting must survive a change of mode.
			state["options"].([]any)[0].(map[string]any)["browser_cache_settings"] = float64(120)
			if err := mr.SetObservation(state); err != nil {
				t.Fatal(err)
			}
			initial, err := mr.GetInitParameters()
			if err != nil {
				t.Fatal(err)
			}
			checkCDNUpdate(t, scope.provider.Resources["yandex_cdn_resource"], mr, tc.want)
			after, err := mr.GetInitParameters()
			if err != nil {
				t.Fatal(err)
			}
			if diff := cmp.Diff(initial, after); diff != "" {
				t.Errorf("changed %T initProvider (-want +got): %s", mr, diff)
			}
		}
	}
}

// Exercise Upjet's merge, init-only diff filter and SDK Apply together.
// Only reads and writes to the external CDN service are replaced.
func checkCDNUpdate(t *testing.T, cfg *ujconfig.Resource, mr resource.Terraformed, want map[string]any) {
	t.Helper()
	r := *cfg
	got := make(map[string]any)
	r.TerraformResource = &schema.Resource{
		Schema:        cfg.TerraformResource.Schema,
		CustomizeDiff: cfg.TerraformResource.CustomizeDiff,
		ReadContext:   func(context.Context, *schema.ResourceData, any) diag.Diagnostics { return nil },
		UpdateContext: func(_ context.Context, d *schema.ResourceData, _ any) diag.Diagnostics {
			for key := range want {
				got[key] = d.Get(key)
			}
			return nil
		},
	}
	log := logging.NewNopLogger()
	setup := func(context.Context, client.Client, xpresource.Managed) (ujterraform.Setup, error) {
		return ujterraform.Setup{}, nil
	}
	connector := controller.NewTerraformPluginSDKConnector(nil, setup, &r, controller.NewOperationStore(log),
		controller.WithTerraformPluginSDKLogger(log), controller.WithTerraformPluginSDKManagementPolicies(true))
	external, err := connector.Connect(t.Context(), mr)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := external.Observe(t.Context(), mr); err != nil {
		t.Fatal(err)
	}
	if _, err := external.Update(t.Context(), mr); err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("%T SDK update (-want +got): %s", mr, diff)
	}
}

func TestCDNQueryParams(t *testing.T) {
	r := config.GetProvider().Resources["yandex_cdn_resource"].TerraformResource
	block := r.CoreConfigSchema()
	t.Run("NoOptions", func(t *testing.T) {
		params := map[string]any{"cname": "cdn.example.com"}
		raw, err := schema.JSONMapToStateValue(params, block)
		if err != nil {
			t.Fatal(err)
		}
		cfg := terraform.NewResourceConfigRaw(params)
		if _, err := schema.InternalMap(r.Schema).Diff(t.Context(), &terraform.InstanceState{RawConfig: raw}, cfg, r.CustomizeDiff, nil, false); err != nil {
			t.Fatal(err)
		}
	})

	unknownList := cty.ListVal([]cty.Value{cty.StringVal("version"), cty.UnknownVal(cty.String)})
	for _, tc := range []struct {
		name, field string
		value       cty.Value
		key, want   string
		computed    bool
	}{
		{"UnknownIgnore", "ignore_query_params", cty.UnknownVal(cty.Bool), "ignore_query_params", "", true},
		{"UnknownAllow", "query_params_whitelist", unknownList, "query_params_whitelist.#", "", true},
		{"UnknownDeny", "query_params_blacklist", unknownList, "query_params_blacklist.#", "", true},
		{"Default", "ignore_cookie", cty.True, "ignore_query_params", "true", false},
		{"ExplicitFalse", "ignore_query_params", cty.False, "ignore_query_params", "false", false},
		{"KnownAllow", "query_params_whitelist", cty.ListVal([]cty.Value{cty.StringVal("v")}), "query_params_whitelist.0", "v", false},
		{"KnownDeny", "query_params_blacklist", cty.ListVal([]cty.Value{cty.StringVal("v")}), "query_params_blacklist.0", "v", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := block.CoerceValue(cty.ObjectVal(map[string]cty.Value{
				"cname":   cty.StringVal("cdn.example.com"),
				"options": cty.ListVal([]cty.Value{cty.ObjectVal(map[string]cty.Value{tc.field: tc.value})}),
			}))
			if err != nil {
				t.Fatal(err)
			}
			cfg := terraform.NewResourceConfigShimmed(raw, block)
			diff, err := schema.InternalMap(r.Schema).Diff(t.Context(), &terraform.InstanceState{RawConfig: raw}, cfg, r.CustomizeDiff, nil, false)
			if err != nil {
				t.Fatal(err)
			}
			got := diff.Attributes["options.0."+tc.key]
			if got == nil || got.NewComputed != tc.computed || (!tc.computed && got.New != tc.want) {
				t.Errorf("%s diff = %+v, want computed=%t, value=%q", tc.key, got, tc.computed, tc.want)
			}
		})
	}
}

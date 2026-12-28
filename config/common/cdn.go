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
	"errors"
	"fmt"
	"slices"

	xpresource "github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	"github.com/crossplane/upjet/v2/pkg/config"
	"github.com/crossplane/upjet/v2/pkg/types/name"
	"github.com/hashicorp/go-cty/cty"
	"github.com/hashicorp/terraform-plugin-sdk/v2/diag"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
	"github.com/hashicorp/terraform-plugin-sdk/v2/terraform"
)

// ConfigureCDNResource configures the CDN resource for both scopes.
func ConfigureCDNResource(r *config.Resource) {
	// A concurrent reconnect can overwrite the async create result with
	// empty state. Record the CDN resource ID before returning from Create.
	r.UseAsync = false
	r.References["origin_group_id"] = config.Reference{Type: "OriginGroup"}
	// ID and name select the same group. Late-initializing either one while
	// switching to the other would put the previous group back into spec.
	r.LateInitializer.IgnoredFields = append(r.LateInitializer.IgnoredFields, "origin_group_id", "origin_group_name")
	r.TerraformResource.Schema["origin_group_id"].Computed = true
	r.TerraformResource.ReadContext = readCDNResource(r.TerraformResource.ReadContext)
	create := r.TerraformResource.CreateContext
	r.TerraformResource.CreateContext = func(ctx context.Context, d *schema.ResourceData, meta any) diag.Diagnostics {
		if err := validateCDNWrite(d.GetRawConfig()); err != nil {
			return diag.FromErr(err)
		}
		return create(ctx, d, meta)
	}
	r.TerraformCustomDiff = prepareCDNDiff
	r.TerraformConversions = append(r.TerraformConversions, cdnChoices{})
	r.TerraformConfigurationInjector = configureCDNModes
	r.UpdateLoopPrevention = cdnUpdatePlan{}

	// The API updates this timestamp asynchronously. Feeding it back into
	// the desired configuration causes a new update on every reconciliation.
	r.TerraformResource.Schema["updated_at"].Optional = false

	// Keep the URL signing key out of the managed resource's spec and status.
	config.GetSchema(r.TerraformResource, "options.secure_key").Sensitive = true

	// The SDK rewrites the entire options block. Until MDB-52032 is fixed,
	// it panics on an unknown ignore_query_params and drops unknown list entries.
	customize := r.TerraformResource.CustomizeDiff
	r.TerraformResource.CustomizeDiff = func(ctx context.Context, d *schema.ResourceDiff, meta any) error {
		raw := d.GetRawConfig()
		if raw.IsNull() || !raw.IsKnown() {
			return nil
		}
		options := raw.GetAttr("options")
		if options.IsNull() || !options.IsWhollyKnown() || options.LengthInt() != 1 || options.AsValueSlice()[0].IsNull() {
			return nil
		}
		return customize(ctx, d, meta)
	}
}

const cdnImmutable = "cdn.immutable."

// Each group is one CDN setting represented by several Terraform fields.
type cdnChoice []string

var (
	cdnOrigin  = cdnChoice{"origin_group_id", "origin_group_name"}
	cdnOptions = []cdnChoice{
		{"ignore_query_params", "query_params_whitelist", "query_params_blacklist"},
		{"custom_host_header", "forward_host_header"},
		{"edge_cache_settings", "edge_cache_settings_codes"},
		{"redirect_http_to_https", "redirect_https_to_http"},
		{"fetched_compressed", "gzip_on"},
	}
)

func cdnOption(params map[string]any) map[string]any {
	options, _ := params["options"].([]any)
	if len(options) != 1 {
		return nil
	}
	opt, _ := options[0].(map[string]any)
	return opt
}

func (c cdnChoice) selected(m map[string]any) bool {
	return slices.ContainsFunc(c, func(k string) bool { return m[k] != nil })
}

// Upjet filters init-only changes by comparing the keys of the two converted
// maps. Selecting one alternative must also allow clearing its siblings.
type cdnChoices struct{}

// The SDK connector descends into []any item by item. Keep a choice list
// atomic during that comparison, otherwise removing the old list is ignored.
type cdnChoiceList []any

func (cdnChoices) Convert(params map[string]any, _ *config.Resource, mode config.Mode) (map[string]any, error) {
	if mode == config.ToTerraform {
		cdnOrigin.claim(params)
		opts := cdnOption(params)
		for _, choice := range cdnOptions {
			choice.claim(opts)
		}
	}
	return params, nil
}

func (c cdnChoice) claim(m map[string]any) {
	if !c.selected(m) {
		return
	}
	for _, k := range c {
		v := m[k]
		if list, ok := v.([]any); ok {
			v = cdnChoiceList(list)
		}
		m[k] = v // Include absent alternatives with a nil value.
	}
}

// Managed lists replace their initial contents as a unit. Rebuild them
// from the original spec because the deep merge can retain old status codes
// and replace an explicit zero TTL. Use Terraform's JSON number type.
func cdnChoiceValue(v any) any {
	switch value := v.(type) {
	case int64:
		return float64(value)
	case []any:
		items := make([]any, len(value))
		for i, item := range value {
			items[i] = cdnChoiceValue(item)
		}
		return items
	case map[string]any:
		fields := make(map[string]any, len(value))
		for key, item := range value {
			if key == "customValues" {
				key = "custom_values"
			}
			fields[key] = cdnChoiceValue(item)
		}
		return fields
	default:
		return v
	}
}

// The injector sees the original forProvider and the merged Terraform map.
// Keep explicit conflicts for validation, dropping only inherited alternatives.
func applyCDNChoices(spec, params map[string]any, choices ...cdnChoice) {
	managed := make(map[string]any, len(spec))
	for field, v := range spec {
		k := name.NewFromCamel(field).Snake
		managed[k] = v
		// Restore explicit scalar zero values outside the choice groups too.
		if _, ok := params[k]; ok {
			switch v {
			case false, "", int64(0), float64(0):
				params[k] = cdnChoiceValue(v)
			}
		}
	}
	for _, choice := range choices {
		selected := choice.selected(managed)
		for _, k := range choice {
			if selected {
				params[k] = cdnChoiceValue(managed[k])
			} else if list, ok := params[k].(cdnChoiceList); ok {
				params[k] = []any(list)
			}
			if params[k] == nil {
				delete(params, k)
			}
		}
	}
}

func configureCDNModes(spec, params map[string]any) error {
	applyCDNChoices(spec, params, cdnOrigin)
	want, opts := cdnOption(spec), cdnOption(params)
	if opts == nil {
		return nil
	}
	applyCDNChoices(want, opts, cdnOptions...)
	// The SDK retains the previous Optional+Computed flag unless explicitly disabled.
	for field, opposite := range map[string]string{
		"redirectHttpToHttps": "redirect_https_to_http",
		"redirectHttpsToHttp": "redirect_http_to_https",
		"fetchedCompressed":   "gzip_on",
		"gzipOn":              "fetched_compressed",
	} {
		if want[field] == true && opts[opposite] == nil {
			opts[opposite] = false
		}
	}
	return nil
}

func prepareCDNDiff(diff *terraform.InstanceDiff, state *terraform.InstanceState, _ *terraform.ResourceConfig) (*terraform.InstanceDiff, error) {
	if diff == nil || state == nil || state.ID == "" {
		return diff, nil
	}
	// Upjet stores the just-refreshed state in RawPlan during Observe.
	diff.RawState = state.RawPlan
	// Upjet reuses this diff for Delete. Destroy plus RequiresNew tells
	// the SDK to recreate the resource after deleting it. Keep the guard
	// for Update only, after Upjet filters initProvider fields.
	for key, attr := range diff.Attributes {
		if !attr.RequiresNew {
			continue
		}
		if diff.Meta == nil {
			diff.Meta = make(map[string]any)
		}
		diff.Meta[cdnImmutable+key] = true
		attr.RequiresNew = false
	}
	return diff, nil
}

// Upjet computes a diff even during deletion. Validate desired settings
// only before a write so invalid input cannot strand a resource's finalizer.
func validateCDNWrite(raw cty.Value) error {
	if raw.IsNull() || !raw.IsKnown() {
		return nil
	}
	// Removing a reference from a manifest can leave its resolved ID
	// in spec. Check desired values only, excluding the observed ID.
	specified := func(key string) bool {
		v := raw.GetAttr(key)
		return v.IsKnown() && !v.IsNull() && v.AsString() != ""
	}
	if specified("origin_group_id") && specified("origin_group_name") {
		return errors.New("originGroupId and originGroupName are mutually exclusive. Clear the resolved originGroupId to select a group by name")
	}
	// Upjet calls Diff without SDK validation. The SDK would silently
	// use only the first entry of each singleton block.
	if cert := raw.GetAttr("ssl_certificate"); !cert.IsNull() && cert.IsKnown() && cert.LengthInt() > 1 {
		return errors.New("sslCertificate accepts at most one entry")
	}
	return validateCDNOptions(raw.GetAttr("options"))
}

func validateCDNOptions(options cty.Value) error {
	if options.IsNull() || !options.IsWhollyKnown() || options.LengthInt() == 0 {
		return nil
	}
	if options.LengthInt() > 1 {
		return errors.New("options accepts at most one entry")
	}
	opt := options.AsValueSlice()[0]
	if opt.IsNull() {
		return errors.New("options must contain an object")
	}
	if opt.GetAttr("redirect_http_to_https").RawEquals(cty.True) && opt.GetAttr("redirect_https_to_http").RawEquals(cty.True) {
		return errors.New("only one redirect direction can be enabled")
	}
	if opt.GetAttr("fetched_compressed").RawEquals(cty.True) && opt.GetAttr("gzip_on").RawEquals(cty.True) {
		return errors.New("only one compression mode can be enabled")
	}
	if codes := opt.GetAttr("edge_cache_settings_codes"); !codes.IsNull() && codes.LengthInt() > 1 {
		return errors.New("edgeCacheSettingsCodes accepts at most one entry")
	}
	if acl := opt.GetAttr("ip_address_acl"); !acl.IsNull() && acl.LengthInt() > 1 {
		return errors.New("ipAddressAcl accepts at most one entry")
	}
	return nil
}

// Upjet builds RawPlan from changes alone. The CDN SDK reads both Host
// settings from that plan even on a query-only update and panics on null.
// Complete the plan in the pre-update hook, after Upjet filters initProvider
// fields, so unchanged settings never count as a reason to update.
type cdnUpdatePlan struct{}

func (cdnUpdatePlan) UpdateLoopPreventionFunc(diff *terraform.InstanceDiff, _ xpresource.Managed) (*config.UpdateLoopPreventResult, error) {
	if err := validateCDNWrite(diff.RawConfig); err != nil {
		return nil, err
	}
	for key := range diff.Attributes {
		if diff.Meta[cdnImmutable+key] == true {
			return nil, fmt.Errorf("cannot change immutable CDN field %q", key)
		}
	}
	plan := diff.RawPlan.AsValueMap()
	options := plan["options"]
	if options.IsNull() || !options.IsKnown() || options.LengthInt() == 0 {
		return nil, nil
	}
	opt := options.AsValueSlice()[0].AsValueMap()
	var old map[string]cty.Value
	if !diff.RawState.IsNull() {
		if previous := diff.RawState.GetAttr("options"); !previous.IsNull() && previous.LengthInt() > 0 {
			old = previous.AsValueSlice()[0].AsValueMap()
		}
	}
	for key, fallback := range map[string]cty.Value{"custom_host_header": cty.StringVal(""), "forward_host_header": cty.False} {
		if opt[key].IsNull() {
			if !old[key].IsNull() {
				fallback = old[key]
			}
			opt[key] = fallback
		}
	}
	plan["options"] = cty.ListVal([]cty.Value{cty.ObjectVal(opt)})
	diff.RawPlan = cty.ObjectVal(plan)
	return nil, nil
}

// The SDK drops origin_group_id from the response unless it was already set
// (terraform-provider-yandex#367). On import by external name, select the ID
// representation in the read data only. The API lookup uses the resource ID.
func readCDNResource(read schema.ReadContextFunc) schema.ReadContextFunc {
	return func(ctx context.Context, d *schema.ResourceData, meta any) diag.Diagnostics {
		if d.Get("origin_group_id") != "" || d.Get("origin_group_name") != "" {
			return read(ctx, d, meta)
		}

		const unset = "0"
		if err := d.Set("origin_group_id", unset); err != nil {
			return diag.FromErr(err)
		}
		diags := read(ctx, d, meta)
		if !diags.HasError() && d.Id() != "" && d.Get("origin_group_id") == unset {
			return diag.Errorf("CDN resource %q returned no origin group ID", d.Id())
		}
		return diags
	}
}

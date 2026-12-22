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
	"crypto/tls"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/crossplane/upjet/v2/pkg/config"
	"github.com/hashicorp/go-cty/cty"
	"github.com/hashicorp/terraform-plugin-sdk/v2/diag"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
	"github.com/hashicorp/terraform-plugin-sdk/v2/terraform"
	cm "github.com/yandex-cloud/go-genproto/yandex/cloud/certificatemanager/v1"
	cmsdk "github.com/yandex-cloud/go-sdk/v2/services/certificatemanager/v1"
	"github.com/yandex-cloud/terraform-provider-yandex/yandex/providerconfig"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ConfigureCertificateManager configures certificates and their grants for both scopes.
func ConfigureCertificateManager(p *config.Provider, serviceAccount config.Reference) {
	p.AddResourceConfigurator("yandex_cm_certificate", func(r *config.Resource) {
		r.TerraformResource.ReadContext = readCertificate(r.TerraformResource.ReadContext)
		r.TerraformCustomDiff = prepareCertificateDiff
		update := r.TerraformResource.UpdateContext
		r.TerraformResource.UpdateContext = func(ctx context.Context, d *schema.ResourceData, meta any) diag.Diagnostics {
			if (d.Get("type") == "MANAGED" && d.Get("self_managed.#") != 0) ||
				(d.Get("type") == "IMPORTED" && d.Get("managed.#") != 0) {
				return diag.Errorf("certificate type is %s, switching between managed and selfManaged requires a new certificate", d.Get("type"))
			}
			if d.HasChange("domains") {
				return diag.Errorf("changing certificate domains requires a new certificate")
			}
			if d.HasChange("folder_id") {
				return diag.Errorf("changing certificate folderId requires a new certificate")
			}
			// RequestNew fixes the validation method. Update only changes
			// which of the two DNS records the Terraform reader returns.
			before, after := d.GetChange("managed.0.challenge_type")
			if before != "" && after == "" {
				return diag.Errorf("cannot remove managed validation from an existing certificate")
			}
			if before != "" && (before == "HTTP") != (after == "HTTP") {
				return diag.Errorf("switching between DNS and HTTP validation requires a new certificate")
			}
			return update(ctx, d, meta)
		}
	})
	certificate := config.Reference{Type: "Certificate"}
	p.AddResourceConfigurator("yandex_cm_certificate_iam_binding", func(r *config.Resource) {
		r.ExternalName = certificateBindingExternalName()
		r.References["certificate_id"] = certificate
		r.References["members"] = serviceAccount
	})
	p.AddResourceConfigurator("yandex_cm_certificate_iam_member", func(r *config.Resource) {
		r.ExternalName = IAMExternalName("certificate_id", "role", "member")
		r.References["certificate_id"] = certificate
		r.References["member"] = serviceAccount
	})
}

// Upjet reuses the plan for Delete. A RequiresNew flag would cause the SDK
// to recreate the certificate on deletion. Enforce immutability on Update.
func prepareCertificateDiff(diff *terraform.InstanceDiff, state *terraform.InstanceState, _ *terraform.ResourceConfig) (*terraform.InstanceDiff, error) {
	if diff == nil || state == nil || state.ID == "" {
		return diff, nil
	}
	// During Observe, Upjet puts the refreshed API state in RawPlan.
	domainsMatch := slices.Equal(certificateDomains(state.RawPlan), certificateDomains(state.RawConfig))
	for key, attr := range diff.Attributes {
		if strings.HasPrefix(key, "domains.") {
			if domainsMatch {
				delete(diff.Attributes, key)
				continue
			}
			attr.RequiresNew = false
		}
		if key == "folder_id" {
			attr.RequiresNew = false
		}
	}
	return diff, nil
}

func certificateDomains(raw cty.Value) []string {
	if raw.IsNull() || !raw.IsKnown() {
		return nil
	}
	values := raw.GetAttr("domains")
	if values.IsNull() || !values.IsWhollyKnown() {
		return nil
	}
	var domains []string
	for _, v := range values.AsValueSlice() {
		if v.IsNull() {
			continue
		}
		domains = append(domains, strings.ToLower(strings.TrimSuffix(v.AsString(), ".")))
	}
	slices.Sort(domains)
	return domains
}

func readCertificate(read schema.ReadContextFunc) schema.ReadContextFunc {
	return func(ctx context.Context, d *schema.ResourceData, meta any) diag.Diagnostics {
		previous := certificateMetadata(d)
		diags := read(ctx, d, meta)
		if diags.HasError() {
			return recoverCertificateRead(ctx, d, meta, diags)
		}
		if d.Get("type") == "MANAGED" {
			cert, err := getCertificate(ctx, d, meta)
			if status.Code(err) == codes.NotFound {
				d.SetId("")
				return nil
			}
			if err != nil {
				return diag.FromErr(err)
			}
			return append(diags, restoreManagedCertificate(d, cert)...)
		}
		if d.Get("type") != "IMPORTED" {
			return diags
		}
		if err := clearManagedFields(d); err != nil {
			return diag.FromErr(err)
		}
		// Certificate.Get never returns the PEM. Invalidate the cached chain
		// when the certificate was rotated outside Crossplane.
		if d.Get("self_managed.0.certificate") != "" {
			if previous == certificateMetadata(d) {
				return diags
			}
			if err := d.Set("self_managed", nil); err != nil {
				return diag.FromErr(err)
			}
			return diags
		}
		// On cold import Upjet reconstructs self_managed from the Secret
		// without the chain. Restore only a matching key pair.
		key, ok := d.GetOk("self_managed.0.private_key")
		if !ok {
			return diags
		}
		chain, errs := d.GetRawConfigAt(cty.GetAttrPath("self_managed").IndexInt(0).GetAttr("certificate"))
		if errs.HasError() || chain.IsNull() || !chain.IsKnown() {
			return diags
		}
		if !matchesCertificate(d, chain.AsString(), key.(string)) {
			return diags
		}
		if err := d.Set("self_managed", []any{map[string]any{"certificate": chain.AsString(), "private_key": key}}); err != nil {
			return diag.FromErr(err)
		}
		return diags
	}
}

func matchesCertificate(d *schema.ResourceData, chain, key string) bool {
	pair, err := tls.X509KeyPair([]byte(chain), []byte(key))
	if err != nil || pair.Leaf == nil {
		return false
	}
	leaf := pair.Leaf
	return leaf.Issuer.String() == d.Get("issuer") && leaf.Subject.String() == d.Get("subject") &&
		leaf.NotBefore.UTC().Format(time.RFC3339) == d.Get("not_before") &&
		leaf.NotAfter.UTC().Format(time.RFC3339) == d.Get("not_after") &&
		strings.EqualFold(leaf.SerialNumber.Text(16), strings.TrimLeft(d.Get("serial").(string), "0"))
}

// Compare the public fields returned by Certificate.Get. The separate content
// API would also download the private key and require additional permissions.
func certificateMetadata(d *schema.ResourceData) [6]any {
	return [...]any{d.Get("issuer"), d.Get("serial"), d.Get("subject"), d.Get("not_before"), d.Get("not_after"), d.Get("issued_at")}
}

func clearManagedFields(d *schema.ResourceData) error {
	if err := d.Set("managed", nil); err != nil {
		return err
	}
	return d.Set("domains", nil)
}

// The SDK omits domains during refresh, leaving the manifest in state on import.
func restoreManagedCertificate(d *schema.ResourceData, cert *cm.Certificate) diag.Diagnostics {
	if err := d.Set("self_managed", nil); err != nil {
		return diag.FromErr(err)
	}
	self, errs := d.GetRawConfigAt(cty.GetAttrPath("self_managed"))
	if !errs.HasError() && !self.IsNull() && self.IsKnown() && self.LengthInt() != 0 {
		// Avoid late-initializing managed fields into a self-managed spec.
		return diag.FromErr(clearManagedFields(d))
	}
	if err := d.Set("domains", cert.GetDomains()); err != nil {
		return diag.FromErr(err)
	}
	if d.Get("challenges.#") != 0 {
		return nil
	}
	// Issued certificates can omit challenges. Record an explicit empty
	// list so the SDK does not keep planning a computed value.
	if err := d.Set("challenges", nil); err != nil {
		return diag.FromErr(err)
	}
	// If the SDK filtered out every challenge, recover the actual method.
	method := d.Get("managed.0.challenge_type")
	for _, challenge := range cert.GetChallenges() {
		var actual string
		switch {
		case challenge.GetType() == cm.ChallengeType_DNS:
			if method == "DNS_CNAME" || method == "DNS_TXT" {
				return nil
			}
			actual = "DNS_CNAME"
		case challenge.GetType() == cm.ChallengeType_HTTP:
			actual = "HTTP"
		default:
			continue
		}
		if err := d.Set("managed", []any{map[string]any{"challenge_type": actual}}); err != nil {
			return diag.FromErr(err)
		}
		break
	}
	return nil
}

func getCertificate(ctx context.Context, d *schema.ResourceData, meta any) (*cm.Certificate, error) {
	client := cmsdk.NewCertificateClient(meta.(*providerconfig.Config).SDK)
	return client.Get(ctx, &cm.GetCertificateRequest{CertificateId: d.Id(), View: cm.CertificateView_FULL})
}

// The SDK reader returns a text diagnostic both for a missing certificate and
// for INVALID. Recheck the typed response only on errors. Crossplane must
// observe absence to release its finalizer, and an invalid certificate still
// exists and can be deleted.
func recoverCertificateRead(ctx context.Context, d *schema.ResourceData, meta any, diags diag.Diagnostics) diag.Diagnostics {
	cert, err := getCertificate(ctx, d, meta)
	if status.Code(err) == codes.NotFound {
		d.SetId("")
		return nil
	}
	if err != nil || cert.GetStatus() != cm.Certificate_INVALID {
		return diags
	}
	// The SDK returns before copying any fields for INVALID. Read the actual
	// settings so that, in particular, protection can be disabled before deletion.
	for field, value := range map[string]any{
		"status":              cert.GetStatus().String(),
		"type":                cert.GetType().String(),
		"challenges":          nil,
		"folder_id":           cert.GetFolderId(),
		"name":                cert.GetName(),
		"description":         cert.GetDescription(),
		"labels":              cert.GetLabels(),
		"deletion_protection": cert.GetDeletionProtection(),
	} {
		if err := d.Set(field, value); err != nil {
			return diag.FromErr(err)
		}
	}
	if cert.GetType() == cm.CertificateType_MANAGED {
		return restoreManagedCertificate(d, cert)
	}
	if cert.GetType() == cm.CertificateType_IMPORTED {
		return diag.FromErr(clearManagedFields(d))
	}
	return nil
}

// The Framework connector reconstructs state directly, without calling ImportState.
// Accept Terraform's comma-separated import key as well as the persisted state ID.
func certificateBindingExternalName() config.ExternalName {
	name := IAMExternalName("certificate_id", "role")
	name.GetIDFn = func(_ context.Context, external string, params, _ map[string]any) (string, error) {
		if external == "" {
			return "", nil
		}
		certificate, _ := params["certificate_id"].(string)
		role, _ := params["role"].(string)
		id := certificate + "/" + role
		if certificate == "" || role == "" || (external != id && external != certificate+","+role) {
			return "", fmt.Errorf("certificateId and role must match the binding external name %q", external)
		}
		return id, nil
	}
	name.GetImportIDFn = func(ctx context.Context, external string, params, setup map[string]any) (string, error) {
		id, err := name.GetIDFn(ctx, external, params, setup)
		return strings.Replace(id, "/", ",", 1), err
	}
	return name
}

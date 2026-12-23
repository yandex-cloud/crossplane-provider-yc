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

package framework_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/crossplane/crossplane-runtime/v2/pkg/logging"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/managed"
	xpresource "github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	ujconfig "github.com/crossplane/upjet/v2/pkg/config"
	"github.com/crossplane/upjet/v2/pkg/controller"
	"github.com/crossplane/upjet/v2/pkg/resource"
	"github.com/crossplane/upjet/v2/pkg/terraform"
	"github.com/yandex-cloud/go-genproto/yandex/cloud/access"
	"github.com/yandex-cloud/go-genproto/yandex/cloud/operation"
	ycsdk "github.com/yandex-cloud/go-sdk/v2"
	"github.com/yandex-cloud/go-sdk/v2/credentials"
	"github.com/yandex-cloud/go-sdk/v2/pkg/endpoints"
	"github.com/yandex-cloud/go-sdk/v2/pkg/options"
	"github.com/yandex-cloud/terraform-provider-yandex/yandex/providerconfig"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/emptypb"
	"sigs.k8s.io/controller-runtime/pkg/client"

	cluster "github.com/yandex-cloud/crossplane-provider-yc/apis/cluster/dns/v1alpha1"
	namespaced "github.com/yandex-cloud/crossplane-provider-yc/apis/namespaced/dns/v1alpha1"
	"github.com/yandex-cloud/crossplane-provider-yc/config"
	"github.com/yandex-cloud/crossplane-provider-yc/internal/framework"
)

func TestDNSZoneIAMBinding(t *testing.T) {
	for _, tc := range []struct {
		scope string
		mr    resource.Terraformed
		p     *ujconfig.Provider
	}{
		{"cluster", &cluster.ZoneIAMBinding{}, config.GetProvider()},
		{"namespaced", &namespaced.ZoneIAMBinding{}, config.GetProviderNamespaced()},
	} {
		t.Run(tc.scope, func(t *testing.T) {
			cfg := tc.p.Resources["yandex_dns_zone_iam_binding"]
			params := map[string]any{"dns_zone_id": "zone", "role": "dns.viewer", "members": []any{"serviceAccount:desired"}}
			name := cfg.ExternalName
			for _, external := range []string{"zone,dns.viewer", "zone/dns.viewer"} {
				if id, err := name.GetIDFn(t.Context(), external, params, nil); err != nil || id != "zone/dns.viewer" {
					t.Fatalf("state ID for %q = %q, %v", external, id, err)
				}
				if id, err := name.GetImportIDFn(t.Context(), external, params, nil); err != nil || id != "zone,dns.viewer" {
					t.Fatalf("import key for %q = %q, %v", external, id, err)
				}
			}
			for _, bad := range []string{"zone", "zone,", ",dns.viewer", "other,dns.viewer", "zone/dns.editor", "zone,dns.viewer,other"} {
				if _, err := name.GetIDFn(t.Context(), bad, params, nil); err == nil {
					t.Fatalf("accepted mismatched or invalid external name %q", bad)
				}
			}
			tc.mr.SetManagementPolicies([]xpv2.ManagementAction{xpv2.ManagementActionAll})
			if err := tc.mr.SetParameters(params); err != nil {
				t.Fatal(err)
			}
			testBindingLifecycle(t, tc.mr, cfg, "dns.v1.DnsZoneService", "zone", "dns.viewer")
		})
	}
}

func testBindingLifecycle(t *testing.T, mr resource.Terraformed, cfg *ujconfig.Resource, service, id, role string) {
	t.Helper()
	other := &access.AccessBinding{RoleId: "editor", Subject: &access.Subject{Type: "serviceAccount", Id: "desired"}}
	want := &access.AccessBinding{RoleId: role, Subject: other.GetSubject()}
	extra := &access.AccessBinding{RoleId: role, Subject: &access.Subject{Type: "serviceAccount", Id: "extra"}}
	target := &bindingTarget{service: service, id: id, grants: []*access.AccessBinding{other}}
	setup := target.setup(t)
	log := logging.NewNopLogger()
	observe := func(exists, upToDate bool) managed.ExternalClient {
		t.Helper()
		// Start with an empty state cache to exercise import and controller restarts.
		connector := controller.NewTerraformPluginFrameworkConnector(nil, setup, cfg,
			controller.NewOperationStore(log), controller.WithTerraformPluginFrameworkLogger(log))
		external, err := connector.Connect(t.Context(), mr)
		if err != nil {
			t.Fatal(err)
		}
		obs, err := external.Observe(t.Context(), mr)
		if err != nil || obs.ResourceExists != exists || (exists && obs.ResourceUpToDate != upToDate) {
			t.Fatalf("want exists=%t, up to date=%t, got %+v, %v", exists, upToDate, obs, err)
		}
		return external
	}

	imported := mr.DeepCopyObject().(resource.Terraformed)
	if _, err := observe(false, false).Create(t.Context(), mr); err != nil || mr.GetID() != id+"/"+role {
		t.Fatalf("create returned ID %q, error %v", mr.GetID(), err)
	}
	target.checkWrite(t, access.AccessBindingAction_ADD, want)
	target.grants = append(target.grants, want)

	mr = imported
	meta.SetExternalName(mr, id+","+role)
	observe(true, true)
	if mr.GetID() != id+"/"+role || meta.GetExternalName(mr) != mr.GetID() {
		t.Fatalf("import returned ID %q and external name %q", mr.GetID(), meta.GetExternalName(mr))
	}
	// Add a member, then remove it through a second update.
	params, err := mr.GetParameters()
	if err != nil {
		t.Fatal(err)
	}
	params["members"] = []any{"serviceAccount:desired", "serviceAccount:extra"}
	if err := mr.SetParameters(params); err != nil {
		t.Fatal(err)
	}
	if _, err := observe(true, false).Update(t.Context(), mr); err != nil {
		t.Fatal(err)
	}
	target.checkWrite(t, access.AccessBindingAction_ADD, extra)
	target.grants = append(target.grants, extra)
	observe(true, true)
	params["members"] = []any{"serviceAccount:desired"}
	if err := mr.SetParameters(params); err != nil {
		t.Fatal(err)
	}
	if _, err := observe(true, false).Update(t.Context(), mr); err != nil {
		t.Fatal(err)
	}
	target.checkWrite(t, access.AccessBindingAction_REMOVE, extra)
	target.grants = []*access.AccessBinding{other, want}
	observe(true, true)
	// A member granted outside Terraform must be observed after a restart.
	target.grants = append(target.grants, extra)
	if _, err := observe(true, false).Update(t.Context(), mr); err != nil {
		t.Fatal(err)
	}
	target.checkWrite(t, access.AccessBindingAction_REMOVE, extra)
	target.grants = []*access.AccessBinding{other, want}
	observe(true, true)
	external := observe(true, true)
	if len(target.writes) != 0 {
		t.Fatalf("unexpected writes during repeated observation: %v", target.writes)
	}
	if _, err := external.Delete(t.Context(), mr); err != nil {
		t.Fatal(err)
	}
	target.checkWrite(t, access.AccessBindingAction_REMOVE, want)
	target.grants = []*access.AccessBinding{other}
	observe(false, false)
}

// Intercept only the target service. Upjet and the Terraform resource run normally.
type bindingTarget struct {
	service string
	id      string
	grants  []*access.AccessBinding
	writes  []*access.UpdateAccessBindingsRequest
}

func (b *bindingTarget) checkWrite(t *testing.T, action access.AccessBindingAction, grant *access.AccessBinding) {
	t.Helper()
	want := &access.UpdateAccessBindingsRequest{
		ResourceId:          b.id,
		AccessBindingDeltas: []*access.AccessBindingDelta{{Action: action, AccessBinding: grant}},
	}
	if len(b.writes) != 1 || !proto.Equal(b.writes[0], want) {
		t.Fatalf("expected only %v, got %v", want, b.writes)
	}
	b.writes = nil
}

func (b *bindingTarget) setup(t *testing.T) terraform.SetupFn {
	t.Helper()
	var result proto.Message = &access.AccessBindingsOperationResult{}
	if b.service == "dns.v1.DnsZoneService" {
		result = &emptypb.Empty{}
	}
	response, err := anypb.New(result)
	if err != nil {
		t.Fatal(err)
	}
	sdk, err := ycsdk.Build(t.Context(),
		options.WithCredentials(&credentials.NoCredentials{}),
		options.WithEndpointsResolver(endpoints.NewPrefixEndpointsResolver(endpoints.PrefixToEndpoint{
			"yandex.cloud": endpoints.NewEndpointParams("localhost:0"),
		})),
		options.WithCustomDialOptions(grpc.WithUnaryInterceptor(func(_ context.Context, method string, req, reply any, _ *grpc.ClientConn, _ grpc.UnaryInvoker, _ ...grpc.CallOption) error {
			if !strings.HasPrefix(method, "/yandex.cloud."+b.service+"/") {
				return fmt.Errorf("unexpected service: %s", method)
			}
			switch r := req.(type) {
			case *access.ListAccessBindingsRequest:
				if r.GetResourceId() != b.id {
					return fmt.Errorf("unexpected target: %s", r.GetResourceId())
				}
				reply.(*access.ListAccessBindingsResponse).AccessBindings = b.grants
			case *access.UpdateAccessBindingsRequest:
				b.writes = append(b.writes, r)
				op := reply.(*operation.Operation)
				op.Done = true
				op.Result = &operation.Operation_Response{Response: response}
			default:
				return fmt.Errorf("unexpected call: %s", method)
			}
			return nil
		})),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sdk.Shutdown(context.Background()) })
	return func(context.Context, client.Client, xpresource.Managed) (terraform.Setup, error) {
		cfg := &providerconfig.Config{SDK: sdk}
		return terraform.Setup{Meta: cfg, FrameworkProvider: framework.Provider{SDKConfig: cfg}}, nil
	}
}

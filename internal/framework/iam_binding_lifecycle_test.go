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
	"slices"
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
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/emptypb"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	cluster "github.com/yandex-cloud/crossplane-provider-yc/apis/cluster/dns/v1alpha1"
	clustermdb "github.com/yandex-cloud/crossplane-provider-yc/apis/cluster/mdb/v1alpha1"
	clusterydb "github.com/yandex-cloud/crossplane-provider-yc/apis/cluster/ydb/v1alpha1"
	namespaced "github.com/yandex-cloud/crossplane-provider-yc/apis/namespaced/dns/v1alpha1"
	namespacedmdb "github.com/yandex-cloud/crossplane-provider-yc/apis/namespaced/mdb/v1alpha1"
	namespacedydb "github.com/yandex-cloud/crossplane-provider-yc/apis/namespaced/ydb/v1alpha1"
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
			target := &bindingTarget{service: "dns.v1.DnsZoneService", id: "zone"}
			target.testBindingLifecycle(t, tc.mr, cfg, "dns.viewer")
		})
	}
}

func observeGrant(t *testing.T, connector managed.ExternalConnector, mr resource.Terraformed, exists, upToDate bool) managed.ExternalClient {
	t.Helper()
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

func (target *bindingTarget) testGrantLifecycle(t *testing.T, p *ujconfig.Provider, bindingMR, memberMR resource.Terraformed, memberRole string) {
	t.Helper()
	peer := &access.AccessBinding{RoleId: memberRole, Subject: &access.Subject{Type: "serviceAccount", Id: "peer"}}
	want := &access.AccessBinding{RoleId: memberRole, Subject: &access.Subject{Type: "serviceAccount", Id: "desired"}}
	target.grants = append(target.grants, peer)
	connect := target.connectorFactory(t, p.Resources[memberMR.GetTerraformResourceType()])
	id := target.id + "/" + memberRole + "/serviceAccount:desired"
	imported := memberMR.DeepCopyObject().(resource.Terraformed)
	external := observeGrant(t, connect(), memberMR, false, false)
	if _, err := external.Create(t.Context(), memberMR); err != nil || memberMR.GetID() != id || meta.GetExternalName(memberMR) != id {
		t.Fatalf("create returned ID %q, external name %q, error %v", memberMR.GetID(), meta.GetExternalName(memberMR), err)
	}
	target.checkWrite(t, access.AccessBindingAction_ADD, want)
	// A grant can already exist when a member is first reconciled.
	observeGrant(t, connect(), imported.DeepCopyObject().(resource.Terraformed), true, true)

	// Manage a different role on the same resource while both members exist.
	target.testBindingLifecycle(t, bindingMR, p.Resources[bindingMR.GetTerraformResourceType()], "viewer")
	meta.SetExternalName(imported, target.id+","+memberRole+",serviceAccount:desired")
	connector := connect()
	observeGrant(t, connector, imported, true, true)
	if imported.GetID() != id || meta.GetExternalName(imported) != id {
		t.Fatalf("import returned ID %q and external name %q", imported.GetID(), meta.GetExternalName(imported))
	}

	// Only sleep_after is mutable. Its update must converge without writing IAM.
	params, err := imported.GetParameters()
	if err != nil {
		t.Fatal(err)
	}
	params["sleep_after"] = 1
	if err := imported.SetParameters(params); err != nil {
		t.Fatal(err)
	}
	if _, err := observeGrant(t, connector, imported, true, false).Update(t.Context(), imported); err != nil {
		t.Fatal(err)
	}
	observeGrant(t, connector, imported, true, true)
	external = observeGrant(t, connect(), imported, true, true)
	if len(target.writes) != 0 {
		t.Fatalf("unexpected writes during member import or update: %v", target.writes)
	}
	if _, err := external.Delete(t.Context(), imported); err != nil {
		t.Fatal(err)
	}
	target.checkWrite(t, access.AccessBindingAction_REMOVE, want)
	observeGrant(t, connect(), imported, false, false)
	if !slices.Contains(target.grants, peer) {
		t.Fatal("member deletion also revoked the other subject's grant")
	}
}

func (target *bindingTarget) testBindingLifecycle(t *testing.T, mr resource.Terraformed, cfg *ujconfig.Resource, role string) {
	t.Helper()
	id := target.id
	other := &access.AccessBinding{RoleId: "editor", Subject: &access.Subject{Type: "serviceAccount", Id: "desired"}}
	want := &access.AccessBinding{RoleId: role, Subject: other.GetSubject()}
	extra := &access.AccessBinding{RoleId: role, Subject: &access.Subject{Type: "serviceAccount", Id: "extra"}}
	target.grants = append(target.grants, other)
	connect := target.connectorFactory(t, cfg)
	observe := func(exists, upToDate bool) managed.ExternalClient {
		t.Helper()
		// Start with an empty state cache to exercise import and controller restarts.
		return observeGrant(t, connect(), mr, exists, upToDate)
	}

	imported := mr.DeepCopyObject().(resource.Terraformed)
	if _, err := observe(false, false).Create(t.Context(), mr); err != nil || mr.GetID() != id+"/"+role || meta.GetExternalName(mr) != mr.GetID() {
		t.Fatalf("create returned ID %q, external name %q, error %v", mr.GetID(), meta.GetExternalName(mr), err)
	}
	target.checkWrite(t, access.AccessBindingAction_ADD, want)
	observe(true, true)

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
	observe(true, true)
	params["members"] = []any{"serviceAccount:desired"}
	if err := mr.SetParameters(params); err != nil {
		t.Fatal(err)
	}
	if _, err := observe(true, false).Update(t.Context(), mr); err != nil {
		t.Fatal(err)
	}
	target.checkWrite(t, access.AccessBindingAction_REMOVE, extra)
	observe(true, true)
	// A member granted outside Terraform must be observed after a restart.
	target.grants = append(target.grants, extra)
	if _, err := observe(true, false).Update(t.Context(), mr); err != nil {
		t.Fatal(err)
	}
	target.checkWrite(t, access.AccessBindingAction_REMOVE, extra)
	observe(true, true)
	external := observe(true, true)
	if len(target.writes) != 0 {
		t.Fatalf("unexpected writes during repeated observation: %v", target.writes)
	}
	if _, err := external.Delete(t.Context(), mr); err != nil {
		t.Fatal(err)
	}
	target.checkWrite(t, access.AccessBindingAction_REMOVE, want)
	observe(false, false)
}

// Intercept only the target service. Upjet and the Terraform resource run normally.
type bindingTarget struct {
	kube        client.Client
	accept      func()
	service     string
	id          string
	grants      []*access.AccessBinding
	writes      []*access.UpdateAccessBindingsRequest
	listErr     error
	updateErr   error
	operationID string
	pollErr     error
	done        bool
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

func (b *bindingTarget) connectorFactory(t *testing.T, cfg *ujconfig.Resource) func() managed.ExternalConnector {
	t.Helper()
	setup := b.setup(t)
	log := logging.NewNopLogger()
	return func() managed.ExternalConnector {
		return controller.NewTerraformPluginFrameworkConnector(b.kube, setup, cfg,
			controller.NewOperationStore(log), controller.WithTerraformPluginFrameworkLogger(log),
			controller.WithTerraformPluginFrameworkManagementPolicies(true))
	}
}

func (b *bindingTarget) setup(t *testing.T) terraform.SetupFn {
	t.Helper()
	var result proto.Message = &access.AccessBindingsOperationResult{}
	if b.service == "dns.v1.DnsZoneService" || b.service == "ydb.v1.DatabaseService" {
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
			if get, ok := req.(*operation.GetOperationRequest); ok {
				if b.operationID == "" || get.GetOperationId() != b.operationID {
					return fmt.Errorf("unexpected operation: %v", get)
				}
				if b.pollErr != nil {
					return b.pollErr
				}
				op := reply.(*operation.Operation)
				op.Id = b.operationID
				op.Done = b.done
				return nil
			}
			if !strings.HasPrefix(method, "/yandex.cloud."+b.service+"/") {
				return fmt.Errorf("unexpected service: %s", method)
			}
			switch r := req.(type) {
			case *access.ListAccessBindingsRequest:
				if r.GetResourceId() != b.id {
					return fmt.Errorf("unexpected target: %s", r.GetResourceId())
				}
				if b.listErr != nil {
					return b.listErr
				}
				reply.(*access.ListAccessBindingsResponse).AccessBindings = b.grants
			case *access.UpdateAccessBindingsRequest:
				if b.updateErr != nil {
					return b.updateErr
				}
				b.writes = append(b.writes, r)
				if b.accept != nil {
					b.accept()
				}
				if b.operationID != "" && !b.done {
					reply.(*operation.Operation).Id = b.operationID
					return nil
				}
				// Apply the deltas only when the operation has completed.
				for _, delta := range r.GetAccessBindingDeltas() {
					grant := delta.GetAccessBinding()
					switch delta.GetAction() {
					case access.AccessBindingAction_ADD:
						b.grants = append(b.grants, grant)
					case access.AccessBindingAction_REMOVE:
						b.grants = slices.DeleteFunc(b.grants, func(g *access.AccessBinding) bool {
							return proto.Equal(g, grant)
						})
					case access.AccessBindingAction_ACCESS_BINDING_ACTION_UNSPECIFIED:
						return fmt.Errorf("unexpected IAM delta: %s", delta)
					}
				}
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
	return func(_ context.Context, kube client.Client, mg xpresource.Managed) (terraform.Setup, error) {
		if (b.service == ydbService || b.service == "mdb.kafka.v1.ClusterService" || b.service == "mdb.mongodb.v1.ClusterService") && kube == nil {
			kube = newGrantTestClient(t, mg)
		}
		cfg := &providerconfig.Config{SDK: sdk}
		return terraform.Setup{Meta: cfg, FrameworkProvider: framework.NewProvider(cfg, mg, kube)}, nil
	}
}

func testPendingOperation(t *testing.T, mr resource.Terraformed, cfg *ujconfig.Resource, service string) {
	t.Helper()
	target := &bindingTarget{service: service, id: "target-id", operationID: "op-1", pollErr: status.Error(codes.Internal, "poll failed")}
	connect := target.connectorFactory(t, cfg)
	// If the first RPC times out, the service may have accepted the write without
	// returning an operation ID. An empty role is not proof of rejection.
	target.updateErr = status.Error(codes.DeadlineExceeded, "no response")
	unconfirmed := mr.DeepCopyObject().(resource.Terraformed)
	if _, err := observeGrant(t, connect(), unconfirmed, false, false).Create(t.Context(), unconfirmed); err == nil {
		t.Fatal("expected an IAM dispatch timeout")
	}
	target.updateErr = nil
	deleting := unconfirmed.DeepCopyObject().(resource.Terraformed)
	now := metav1.Now()
	deleting.SetDeletionTimestamp(&now)
	checkUnconfirmed(t, target, cfg, deleting)

	external := observeGrant(t, connect(), mr, false, false)
	if _, err := external.Create(t.Context(), mr); err == nil || !strings.Contains(err.Error(), "poll failed") {
		t.Fatalf("expected the IAM polling error, got %v", err)
	}
	grant := target.writes[0].GetAccessBindingDeltas()[0].GetAccessBinding()
	target.checkWrite(t, access.AccessBindingAction_ADD, grant)

	// The operation was accepted but no grant is visible yet. Reconstruct
	// from annotations after a restart, first on retry and then on deletion.
	target.pollErr = nil
	for _, deleting := range []bool{false, true} {
		if deleting {
			now := metav1.Now()
			mr.SetDeletionTimestamp(&now)
		}
		external, err := connect().Connect(t.Context(), mr)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := external.Observe(t.Context(), mr); err == nil || !strings.Contains(err.Error(), "op-1 is still running") {
			t.Fatalf("treated in-flight operation as absent (deleting=%v): %v", deleting, err)
		}
	}
	target.done = true
	target.grants = []*access.AccessBinding{grant}
	if _, err := observeGrant(t, connect(), mr, true, true).Delete(t.Context(), mr); err != nil {
		t.Fatal(err)
	}
	target.checkWrite(t, access.AccessBindingAction_REMOVE, grant)
}

func checkUnconfirmed(t *testing.T, target *bindingTarget, cfg *ujconfig.Resource, mr resource.Terraformed) {
	t.Helper()
	external, err := target.connectorFactory(t, cfg)().Connect(t.Context(), mr)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := external.Observe(t.Context(), mr); err == nil || !strings.Contains(err.Error(), "write outcome unknown") {
		t.Fatalf("unconfirmed IAM write did not block reconciliation: %v", err)
	}
}

func newGrantTestClient(t *testing.T, mr client.Object) client.Client {
	t.Helper()
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{
		clusterydb.AddToScheme, namespacedydb.AddToScheme,
		clustermdb.AddToScheme, namespacedmdb.AddToScheme,
	} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(mr).Build()
}

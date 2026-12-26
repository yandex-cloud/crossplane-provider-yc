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
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/crossplane/crossplane-runtime/v2/pkg/logging"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/managed"
	xpresource "github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	ujconfig "github.com/crossplane/upjet/v2/pkg/config"
	"github.com/crossplane/upjet/v2/pkg/controller"
	"github.com/crossplane/upjet/v2/pkg/resource"
	"github.com/crossplane/upjet/v2/pkg/terraform"
	maint "github.com/yandex-cloud/go-genproto/yandex/cloud/maintenance/v2"
	os "github.com/yandex-cloud/go-genproto/yandex/cloud/mdb/opensearch/v1"
	mdb "github.com/yandex-cloud/go-genproto/yandex/cloud/mdb/v1"
	"github.com/yandex-cloud/go-genproto/yandex/cloud/operation"
	ycsdk "github.com/yandex-cloud/go-sdk/v2"
	"github.com/yandex-cloud/go-sdk/v2/credentials"
	"github.com/yandex-cloud/go-sdk/v2/pkg/endpoints"
	"github.com/yandex-cloud/go-sdk/v2/pkg/options"
	"github.com/yandex-cloud/terraform-provider-yandex/yandex/providerconfig"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/timestamppb"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	clusteriam "github.com/yandex-cloud/crossplane-provider-yc/apis/cluster/iam/v1alpha1"
	cluster "github.com/yandex-cloud/crossplane-provider-yc/apis/cluster/mdb/v1alpha1"
	namespacediam "github.com/yandex-cloud/crossplane-provider-yc/apis/namespaced/iam/v1alpha1"
	namespaced "github.com/yandex-cloud/crossplane-provider-yc/apis/namespaced/mdb/v1alpha1"
	"github.com/yandex-cloud/crossplane-provider-yc/config"
	"github.com/yandex-cloud/crossplane-provider-yc/internal/framework"
)

const mdbClusterID = "target-id"

type mdbScope struct {
	namespace                         string
	provider                          *ujconfig.Provider
	cluster, account, binding, freeze resource.Terraformed
}

func TestKafka(t *testing.T) {
	testMDB(t, "kafka", []mdbScope{
		{"", config.GetProvider(), &cluster.KafkaCluster{}, &clusteriam.ServiceAccount{}, &cluster.KafkaClusterIAMBinding{}, &cluster.KafkaClusterChangeFreeze{}},
		{"default", config.GetProviderNamespaced(), &namespaced.KafkaCluster{}, &namespacediam.ServiceAccount{}, &namespaced.KafkaClusterIAMBinding{}, &namespaced.KafkaClusterChangeFreeze{}},
	})
}

func TestOpenSearch(t *testing.T) {
	testMDB(t, "opensearch", []mdbScope{
		{"", config.GetProvider(), &cluster.OpensearchCluster{}, &clusteriam.ServiceAccount{}, &cluster.OpensearchClusterIAMBinding{}, &cluster.OpensearchClusterChangeFreeze{}},
		{"default", config.GetProviderNamespaced(), &namespaced.OpensearchCluster{}, &namespacediam.ServiceAccount{}, &namespaced.OpensearchClusterIAMBinding{}, &namespaced.OpensearchClusterChangeFreeze{}},
	})
}

func testMDB(t *testing.T, service string, scopes []mdbScope) {
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{cluster.AddToScheme, namespaced.AddToScheme, clusteriam.AddToScheme, namespacediam.AddToScheme, v1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range scopes {
		for name, mr := range map[string]resource.Terraformed{"target": tc.cluster, "account": tc.account, "binding": tc.binding, "freeze": tc.freeze} {
			mr.SetNamespace(tc.namespace)
			mr.SetName(name)
			mr.SetLabels(map[string]string{"name": name})
			mr.SetManagementPolicies(xpv2.ManagementPolicies{xpv2.ManagementActionAll})
		}
		meta.SetExternalName(tc.cluster, mdbClusterID)
		meta.SetExternalName(tc.account, "desired")
		secret := &v1.Secret{Data: map[string][]byte{"password": []byte("example-password")}}
		secret.SetName("credentials")
		secret.SetNamespace("default")
		kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(tc.cluster, tc.account, secret).Build()
		meta.SetExternalName(tc.cluster, "")
		test := mdbReconciler{service: service, provider: tc.provider, kube: kube}
		scope := "cluster"
		if tc.namespace != "" {
			scope = "namespaced"
		}
		t.Run(scope+"/iam", func(t *testing.T) {
			params := map[string]any{"cluster_id": mdbClusterID, "role": "viewer", "members": []any{"serviceAccount:desired"}}
			testBindingReferences(t, kube, tc.binding, "clusterId", params)
			if err := tc.binding.SetParameters(params); err != nil {
				t.Fatal(err)
			}
			cfg := tc.provider.Resources[tc.binding.GetTerraformResourceType()]
			clusterService := "mdb." + service + ".v1.ClusterService"
			if service == "kafka" {
				if cfg.UseAsync {
					t.Fatal("Kafka bindings must persist pending IAM operations during Create")
				}
				pending := tc.binding.DeepCopyObject().(resource.Terraformed)
				pending.SetFinalizers([]string{"test.example.org/finalizer"})
				testPendingOperation(t, pending, cfg, clusterService)
			}
			testExistingGrants(t, tc.binding, cfg, clusterService)
			target := &bindingTarget{service: clusterService, id: mdbClusterID}
			target.testBindingLifecycle(t, tc.binding, cfg, "viewer")
		})
		if service == "opensearch" {
			t.Run(scope+"/topology", func(t *testing.T) { testClusterTopology(t, test, tc.cluster) })
		}
		t.Run(scope+"/freeze", func(t *testing.T) { testFreeze(t, test, tc.freeze) })
	}
}

type mdbReconciler struct {
	service  string
	provider *ujconfig.Provider
	kube     client.Client
	setup    terraform.SetupFn
}

func (r *mdbReconciler) serve(t *testing.T, rpc func(req, reply any) error) {
	t.Helper()
	sdk, err := ycsdk.Build(t.Context(), options.WithCredentials(&credentials.NoCredentials{}),
		options.WithEndpointsResolver(endpoints.NewSingleEndpointResolver("passthrough:///offline")),
		options.WithCustomDialOptions(grpc.WithUnaryInterceptor(func(ctx context.Context, method string, req, reply any, _ *grpc.ClientConn, _ grpc.UnaryInvoker, _ ...grpc.CallOption) error {
			if !strings.HasPrefix(method, "/yandex.cloud.mdb."+r.service+".v1.") {
				return fmt.Errorf("unexpected service: %s", method)
			}
			if q, ok := req.(*maint.CreateChangeFreezeRequest); ok {
				md, _ := metadata.FromOutgoingContext(ctx)
				if key := md.Get("idempotency-key"); len(key) != 1 || key[0] != q.GetStartAt().AsTime().Format(time.RFC3339Nano) {
					return fmt.Errorf("expected managed resource UID as freeze idempotency key, got %v", key)
				}
			}
			return rpc(req, reply)
		})))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sdk.Shutdown(context.Background()) })
	r.setup = func(_ context.Context, kube client.Client, mg xpresource.Managed) (terraform.Setup, error) {
		cfg := &providerconfig.Config{SDK: sdk}
		return terraform.Setup{Meta: cfg, FrameworkProvider: framework.NewProvider(cfg, mg, kube)}, nil
	}
}

// Use an empty operation store on every reconcile, including after import.
func (r *mdbReconciler) connect(t *testing.T, mr resource.Terraformed) managed.ExternalClient {
	t.Helper()
	log := logging.NewNopLogger()
	cfg := r.provider.Resources[mr.GetTerraformResourceType()]
	connector := controller.NewTerraformPluginFrameworkConnector(r.kube, r.setup, cfg, controller.NewOperationStore(log), controller.WithTerraformPluginFrameworkLogger(log))
	c, err := connector.Connect(t.Context(), mr)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func (r *mdbReconciler) observe(t *testing.T, mr resource.Terraformed, exists, upToDate bool) managed.ExternalClient {
	t.Helper()
	c := r.connect(t, mr)
	obs, err := c.Observe(t.Context(), mr)
	if err != nil || obs.ResourceExists != exists || (exists && obs.ResourceUpToDate != upToDate) {
		t.Fatalf("want exists=%t, up to date=%t, got %t, %t, %v", exists, upToDate, obs.ResourceExists, obs.ResourceUpToDate, err)
	}
	return c
}

func mdbOperation(reply any, metadata, result proto.Message) error {
	op := reply.(*operation.Operation)
	op.Id = "operation"
	op.Done = true
	var err error
	if op.Metadata, err = anypb.New(metadata); err != nil {
		return err
	}
	response, err := anypb.New(result)
	op.Result = &operation.Operation_Response{Response: response}
	return err
}

func testClusterTopology(t *testing.T, r mdbReconciler, mr resource.Terraformed) {
	const subnet = "e9b00000000000000000"
	group := &os.OpenSearch_NodeGroup{Name: "group0", HostsCount: 1, ZoneIds: []string{"ru-central1-a"}, SubnetIds: []string{subnet},
		Roles:     []os.OpenSearch_GroupRole{os.OpenSearch_DATA, os.OpenSearch_MANAGER},
		Resources: &os.Resources{ResourcePresetId: "s2.micro", DiskSize: 10737418240, DiskTypeId: "network-ssd"}}
	remote := &os.Cluster{Id: mdbClusterID, Name: "example", FolderId: "b1g00000000000000000", NetworkId: "enp00000000000000000",
		CreatedAt: timestamppb.Now(), Environment: os.Cluster_PRESTABLE, Status: os.Cluster_RUNNING, Health: os.Cluster_ALIVE,
		MaintenanceWindows: &mdb.MaintenanceWindows{Policy: &mdb.MaintenanceWindows_Anytime{Anytime: &mdb.AnytimeMaintenanceWindow{}}},
		Config:             &os.ClusterConfig{Version: "2.19", Opensearch: &os.OpenSearch{NodeGroups: []*os.OpenSearch_NodeGroup{group}}}}
	exists, allowDelete := false, false
	r.serve(t, func(req, reply any) error {
		switch q := req.(type) {
		case *os.CreateClusterRequest:
			if exists || q.GetConfigSpec().GetAdminPassword() != "example-password" {
				return fmt.Errorf("duplicate create or missing password")
			}
			exists = true
			return mdbOperation(reply, &os.CreateClusterMetadata{ClusterId: mdbClusterID}, remote)
		case *os.GetClusterRequest:
			if q.GetClusterId() != mdbClusterID {
				return fmt.Errorf("unexpected cluster ID %q", q.GetClusterId())
			}
			if !exists {
				return status.Error(codes.NotFound, "missing cluster")
			}
			proto.Merge(reply.(*os.Cluster), remote)
		case *os.GetAuthSettingsRequest, *os.ListClusterHostsRequest:
		case *os.UpdateOpenSearchNodeGroupRequest:
			if q.GetClusterId() != mdbClusterID || q.GetName() != group.GetName() {
				return fmt.Errorf("wrong update target")
			}
			for _, field := range q.GetUpdateMask().GetPaths() {
				switch field {
				case "hosts_count":
					group.HostsCount = q.GetNodeGroupSpec().GetHostsCount()
				case "roles":
					group.Roles = q.GetNodeGroupSpec().GetRoles()
				default:
					return fmt.Errorf("unexpected change to %s", field)
				}
			}
			return mdbOperation(reply, &os.UpdateNodeGroupMetadata{ClusterId: mdbClusterID}, &emptypb.Empty{})
		case *os.AddOpenSearchNodeGroupRequest:
			g := q.GetNodeGroupSpec()
			if q.GetClusterId() != mdbClusterID || g.GetName() != "managers" {
				return fmt.Errorf("wrong group")
			}
			remote.GetConfig().GetOpensearch().NodeGroups = append(remote.GetConfig().GetOpensearch().GetNodeGroups(), &os.OpenSearch_NodeGroup{
				Name: g.GetName(), HostsCount: g.GetHostsCount(), Roles: g.GetRoles(), Resources: g.GetResources(), ZoneIds: g.GetZoneIds(), SubnetIds: g.GetSubnetIds()})
			return mdbOperation(reply, &os.AddNodeGroupMetadata{ClusterId: mdbClusterID}, &emptypb.Empty{})
		case *os.DeleteClusterRequest:
			if !allowDelete || q.GetClusterId() != mdbClusterID {
				return fmt.Errorf("unexpected cluster deletion")
			}
			exists = false
			return mdbOperation(reply, &os.DeleteClusterMetadata{ClusterId: mdbClusterID}, &emptypb.Empty{})
		default:
			return fmt.Errorf("unexpected RPC %T", req)
		}
		return nil
	})
	node := func(name string, count int, roles ...string) map[string]any {
		return map[string]any{"name": name, "hosts_count": count, "roles": roles, "zone_ids": group.GetZoneIds(), "subnet_ids": group.GetSubnetIds(),
			"assign_public_ip": false, "resources": map[string]any{"resource_preset_id": "s2.micro", "disk_size_gb": 10, "disk_type_id": "network-ssd"}}
	}
	configure := func(nodes ...map[string]any) {
		t.Helper()
		params := map[string]any{"name": remote.GetName(), "network_id": remote.GetNetworkId(), "environment": "PRESTABLE", "folder_id": remote.GetFolderId(),
			"config": map[string]any{"opensearch": map[string]any{"node_groups": nodes}}, "maintenance_window": map[string]any{"type": "ANYTIME"}}
		if err := mr.SetParameters(params); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(`{"spec":{"forProvider":{"config":{"adminPasswordSecretRef":{"name":"credentials","namespace":"default","key":"password"}}}}}`), mr); err != nil {
			t.Fatal(err)
		}
	}
	observer := mr.DeepCopyObject().(resource.Terraformed)
	observer.SetManagementPolicies(xpv2.ManagementPolicies{xpv2.ManagementActionObserve})
	meta.SetExternalName(observer, mdbClusterID)
	configure(node("group0", 1, "data", "manager"))
	imported := mr.DeepCopyObject().(resource.Terraformed)
	c := r.observe(t, mr, false, false)
	if _, err := c.Create(t.Context(), mr); err != nil {
		t.Fatal(err)
	}
	r.observe(t, mr, true, true)
	if meta.GetExternalName(mr) != mdbClusterID {
		t.Fatal("missing cluster external name")
	}
	r.observe(t, observer, true, true)
	// A partial import must not become a request to drop every group
	// when a user enables Update without LateInitialize.
	for _, spec := range []map[string]any{{}, {"node_groups": []any{}}} {
		partial := observer.DeepCopyObject().(resource.Terraformed)
		if err := partial.SetParameters(map[string]any{"name": "example", "config": map[string]any{"opensearch": spec}}); err != nil {
			t.Fatal(err)
		}
		r.observe(t, partial, true, true)
		partial.SetManagementPolicies(xpv2.ManagementPolicies{xpv2.ManagementActionObserve, xpv2.ManagementActionUpdate})
		if _, err := r.connect(t, partial).Observe(t.Context(), partial); err == nil || !strings.Contains(err.Error(), "Missing OpenSearch topology") {
			t.Fatalf("expected rejection of empty topology, got %v", err)
		}
	}
	meta.SetExternalName(imported, mdbClusterID)
	mr = imported
	r.observe(t, mr, true, true)
	update := func() {
		t.Helper()
		c = r.observe(t, mr, true, false)
		if _, err := c.Update(t.Context(), mr); err != nil {
			t.Fatal(err)
		}
		r.observe(t, mr, true, true)
		if mr.GetID() != mdbClusterID || !exists {
			t.Fatal("lost original cluster")
		}
	}
	configure(node("group0", 3, "data", "manager"))
	update()
	configure(node("group0", 3, "data"), node("managers", 3, "manager"))
	update()
	if group.GetHostsCount() != 3 || len(group.GetRoles()) != 1 || len(remote.GetConfig().GetOpensearch().GetNodeGroups()) != 2 {
		t.Fatal("topology was not updated")
	}
	allowDelete = true
	c = r.observe(t, mr, true, true)
	if _, err := c.Delete(t.Context(), mr); err != nil {
		t.Fatal(err)
	}
	r.observe(t, mr, false, false)
}

func testFreeze(t *testing.T, r mdbReconciler, base resource.Terraformed) {
	var current *maint.ChangeFreeze
	var readErr error
	var created, terminated int
	// Only the maintenance API may be called, including during rescheduling.
	r.serve(t, func(req, reply any) error {
		switch q := req.(type) {
		case *maint.GetChangeFreezeRequest:
			if readErr != nil {
				return readErr
			}
			if current == nil {
				return status.Error(codes.NotFound, "missing interval")
			}
			if q.GetChangeFreezeId() != current.GetId() {
				return fmt.Errorf("wrong freeze ID %q", q.GetChangeFreezeId())
			}
			proto.Merge(reply.(*maint.ChangeFreeze), current)
			return nil
		case *maint.CreateChangeFreezeRequest:
			if q.GetResourceId() != mdbClusterID || current != nil {
				return fmt.Errorf("unexpected freeze create")
			}
			created++
			current = &maint.ChangeFreeze{Id: fmt.Sprintf("freeze-%d", created), Status: maint.ChangeFreeze_SCHEDULED, StartAt: q.GetStartAt(), EndAt: q.GetEndAt(), Reason: q.GetReason(),
				ResourcePath: []*maint.Resource{{Id: q.GetResourceId(), Type: "managed-" + r.service + ".cluster"}, {Id: "folder", Type: "resource-manager.folder"}}}
			return mdbOperation(reply, &maint.CreateChangeFreezeMetadata{ResourceId: q.GetResourceId()}, current)
		case *maint.TerminateChangeFreezeRequest:
			if current == nil || q.GetChangeFreezeId() != current.GetId() {
				return fmt.Errorf("unexpected freeze termination")
			}
			terminated++
			current = nil
			return mdbOperation(reply, &maint.TerminateChangeFreezeMetadata{ChangeFreezeId: q.GetChangeFreezeId()}, &maint.TerminateChangeFreezeResponse{})
		default:
			return fmt.Errorf("unexpected RPC %T", req)
		}
	})
	interval := func(start time.Time, external string) resource.Terraformed {
		t.Helper()
		mr := base.DeepCopyObject().(referenceBinding)
		params := map[string]any{"start_at": start.Format(time.RFC3339Nano), "end_at": start.Add(time.Hour).Format(time.RFC3339Nano), "reason": "example"}
		if err := mr.SetParameters(params); err != nil {
			t.Fatal(err)
		}
		if external != "" {
			meta.SetExternalName(mr, external)
			return mr
		}
		if err := json.Unmarshal([]byte(`{"spec":{"forProvider":{"resourceIdRef":{"name":"target"}}}}`), mr); err != nil {
			t.Fatal(err)
		}
		if err := mr.ResolveReferences(t.Context(), r.kube); err != nil {
			t.Fatal(err)
		}
		return mr
	}
	create := func(start time.Time) resource.Terraformed {
		t.Helper()
		mr := interval(start, "")
		mr.SetUID(types.UID(start.Format(time.RFC3339Nano)))
		c := r.observe(t, mr, false, false)
		// The operation can succeed while the next Get is unavailable. Save
		// the ID from the operation before attempting any subsequent reads.
		readErr = status.Error(codes.Unavailable, "temporary read failure")
		if _, err := c.Create(t.Context(), mr); err != nil {
			t.Fatal(err)
		}
		if current == nil || meta.GetExternalName(mr) != mdbClusterID+":"+current.GetId() {
			t.Fatal("missing composite external name")
		}
		if _, err := r.connect(t, mr).Observe(t.Context(), mr); err == nil || !strings.Contains(err.Error(), "temporary read failure") {
			t.Fatalf("expected a retryable read failure, got %v", err)
		}
		readErr = nil
		r.observe(t, mr, true, true)
		if !current.GetStartAt().AsTime().Equal(start) || !current.GetEndAt().AsTime().Equal(start.Add(time.Hour)) {
			t.Fatal("changed the requested freeze boundaries")
		}
		return mr
	}
	start := time.Now().UTC().Truncate(time.Second).Add(24*time.Hour + 900*time.Millisecond)
	now := metav1.Now()
	// Malformed immutable dates must fail creation without blocking deletion.
	for _, field := range []string{"start_at", "end_at"} {
		for _, invalid := range []string{"", "tomorrow"} {
			broken := interval(start, "")
			if err := broken.SetParameters(map[string]any{field: invalid}); err != nil {
				t.Fatal(err)
			}
			c := r.observe(t, broken, false, false)
			if _, err := c.Create(t.Context(), broken); err == nil || !strings.Contains(err.Error(), "Invalid change freeze time") || created != 0 {
				t.Fatalf("expected rejection of %s %q, got %v", field, invalid, err)
			}
			broken.SetDeletionTimestamp(&now)
			r.observe(t, broken, false, false)
		}
	}
	mr := create(start)
	key := meta.GetExternalName(mr)
	imported := interval(start, key)
	r.observe(t, imported, true, true)
	state, err := imported.GetObservation()
	if err != nil || state["resource_id"] != mdbClusterID || state["change_freeze_id"] != current.GetId() || imported.GetID() != current.GetId() {
		t.Fatalf("incomplete imported state: %v, %v", state, err)
	}
	name := r.provider.Resources[mr.GetTerraformResourceType()].ExternalName
	if r.provider.Resources[mr.GetTerraformResourceType()].UseAsync != (r.service == "opensearch") {
		t.Fatal("Kafka freezes must persist their external name synchronously and OpenSearch must keep its async timeouts")
	}
	for _, bad := range []string{"freeze-1", "other:freeze-1", ":freeze-1", mdbClusterID + ":", key + ":extra"} {
		if _, err := name.GetIDFn(t.Context(), bad, map[string]any{"resource_id": mdbClusterID}, nil); err == nil {
			t.Errorf("accepted invalid import %s", bad)
		}
	}
	changed := start.Add(48 * time.Hour)
	wrong := interval(start, "other:"+current.GetId())
	if _, err := r.connect(t, wrong).Observe(t.Context(), wrong); err == nil || !strings.Contains(err.Error(), "Change freeze cluster mismatch") {
		t.Fatalf("expected owner check on import, got %v", err)
	}
	// Changing either boundary alone must require replacement.
	editBoundary := func(field string) resource.Terraformed {
		t.Helper()
		edit := interval(start, key)
		if err := edit.SetParameters(map[string]any{field: start.Add(30 * time.Minute).Format(time.RFC3339Nano)}); err != nil {
			t.Fatal(err)
		}
		return edit
	}
	for _, field := range []string{"start_at", "end_at"} {
		edit := editBoundary(field)
		c := r.observe(t, edit, true, false)
		if _, err := c.Update(t.Context(), edit); err == nil || !strings.Contains(err.Error(), "require resource replacement") {
			t.Fatalf("expected replacement refusal for %s, got %v", field, err)
		}
	}
	current.Status = maint.ChangeFreeze_ACTIVE
	r.observe(t, interval(start.In(time.FixedZone("UTC+3", 3*60*60)), key), true, true)
	observer := base.DeepCopyObject().(resource.Terraformed)
	observer.SetManagementPolicies(xpv2.ManagementPolicies{xpv2.ManagementActionObserve})
	meta.SetExternalName(observer, key)
	r.observe(t, observer, true, true)
	if err := observer.SetParameters(map[string]any{"end_at": "tomorrow"}); err != nil {
		t.Fatal(err)
	}
	r.observe(t, observer, true, true)
	for _, field := range []string{"start_at", "end_at"} {
		edit := editBoundary(field)
		if _, err := r.connect(t, edit).Observe(t.Context(), edit); err == nil || !strings.Contains(err.Error(), "Cannot replace an active change freeze") {
			t.Fatalf("expected active interval protection for %s, got %v", field, err)
		}
	}
	if created != 1 || terminated != 0 {
		t.Fatal("modified the existing interval")
	}
	// Explicit deletion must still work when the active interval differs
	// from the spec. Verify its owner again before terminating it.
	edit := interval(changed, key)
	edit.SetDeletionTimestamp(&now)
	c := r.observe(t, edit, true, true)
	current.ResourcePath[0].Id = "other"
	if _, err := c.Delete(t.Context(), edit); err == nil || !strings.Contains(err.Error(), "Change freeze cluster mismatch") || terminated != 0 {
		t.Fatalf("expected owner check before termination, got %v", err)
	}
	current.ResourcePath[0].Id = mdbClusterID
	c = r.observe(t, edit, true, true)
	if _, err := c.Delete(t.Context(), edit); err != nil {
		t.Fatal(err)
	}
	replacement := create(changed)
	if created != 2 || terminated != 1 || meta.GetExternalName(replacement) == key {
		t.Fatal("did not replace only the requested freeze")
	}
	// The API eventually stops returning completed intervals.
	past := start.Add(-48 * time.Hour)
	current.StartAt = timestamppb.New(past)
	current.EndAt = timestamppb.New(past.Add(time.Hour))
	// A restart can span the last status transition and the end of API retention.
	history := current
	for _, last := range []maint.ChangeFreeze_Status{maint.ChangeFreeze_SCHEDULED, maint.ChangeFreeze_ACTIVE, maint.ChangeFreeze_COMPLETED} {
		current = history
		current.Status = last
		seen := interval(past, meta.GetExternalName(replacement))
		r.observe(t, seen, true, true)
		stored, err := json.Marshal(seen)
		if err != nil {
			t.Fatal(err)
		}
		completed := base.DeepCopyObject().(resource.Terraformed)
		if err := json.Unmarshal(stored, completed); err != nil {
			t.Fatal(err)
		}
		current = nil
		r.observe(t, completed, true, true)
		r.observe(t, completed, true, true)
		state, err := completed.GetObservation()
		if err != nil || state["status"] != "COMPLETED" || completed.GetID() != history.GetId() {
			t.Fatalf("lost expired interval after %s: %v, %v", last, state, err)
		}
		completed.SetDeletionTimestamp(&now)
		c = r.observe(t, completed, true, true)
		if _, err := c.Delete(t.Context(), completed); err != nil {
			t.Fatal(err)
		}
	}
	// Crossplane stores the external name and creation result before status.
	// A restart between those writes must not lose a confirmed interval.
	confirmed := interval(past, meta.GetExternalName(replacement))
	meta.SetExternalCreateSucceeded(confirmed, past.Add(-time.Hour))
	r.observe(t, confirmed, true, true)
	r.observe(t, confirmed, true, true)
	state, err = confirmed.GetObservation()
	if err != nil || state["status"] != "COMPLETED" || state["change_freeze_id"] != history.GetId() || confirmed.GetID() != history.GetId() {
		t.Fatalf("lost confirmed interval before the first status update: %v, %v", state, err)
	}
	// An unverified import has the same spec, but no confirmed creation.
	missed := interval(past, meta.GetExternalName(replacement))
	c = r.observe(t, missed, false, false)
	if _, err := c.Create(t.Context(), missed); err == nil || !strings.Contains(err.Error(), "Change freeze has ended") {
		t.Fatalf("expected expired interval refusal, got %v", err)
	}
	if created != 2 || terminated != 1 {
		t.Fatal("modified an expired interval")
	}
}

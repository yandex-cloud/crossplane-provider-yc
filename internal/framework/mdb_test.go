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
	"github.com/yandex-cloud/go-genproto/yandex/cloud/access"
	maint "github.com/yandex-cloud/go-genproto/yandex/cloud/maintenance/v2"
	mongodb "github.com/yandex-cloud/go-genproto/yandex/cloud/mdb/mongodb/v1"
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
	namespace                                 string
	provider                                  *ujconfig.Provider
	cluster, account, binding, freeze, policy resource.Terraformed
}

func TestKafka(t *testing.T) {
	testMDB(t, "kafka", []mdbScope{
		{"", config.GetProvider(), &cluster.KafkaCluster{}, &clusteriam.ServiceAccount{}, &cluster.KafkaClusterIAMBinding{}, &cluster.KafkaClusterChangeFreeze{}, nil},
		{"default", config.GetProviderNamespaced(), &namespaced.KafkaCluster{}, &namespacediam.ServiceAccount{}, &namespaced.KafkaClusterIAMBinding{}, &namespaced.KafkaClusterChangeFreeze{}, nil},
	})
}

func TestMongoDB(t *testing.T) {
	testMDB(t, "mongodb", []mdbScope{
		{"", config.GetProvider(), &cluster.MongodbCluster{}, &clusteriam.ServiceAccount{}, &cluster.MongodbClusterIAMBinding{}, &cluster.MongodbClusterChangeFreeze{}, &cluster.MongodbBackupRetentionPolicy{}},
		{"default", config.GetProviderNamespaced(), &namespaced.MongodbCluster{}, &namespacediam.ServiceAccount{}, &namespaced.MongodbClusterIAMBinding{}, &namespaced.MongodbClusterChangeFreeze{}, &namespaced.MongodbBackupRetentionPolicy{}},
	})
}

func TestOpenSearch(t *testing.T) {
	testMDB(t, "opensearch", []mdbScope{
		{"", config.GetProvider(), &cluster.OpensearchCluster{}, &clusteriam.ServiceAccount{}, &cluster.OpensearchClusterIAMBinding{}, &cluster.OpensearchClusterChangeFreeze{}, nil},
		{"default", config.GetProviderNamespaced(), &namespaced.OpensearchCluster{}, &namespacediam.ServiceAccount{}, &namespaced.OpensearchClusterIAMBinding{}, &namespaced.OpensearchClusterChangeFreeze{}, nil},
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
			binding := tc.binding.DeepCopyObject().(resource.Terraformed)
			params := map[string]any{"cluster_id": mdbClusterID, "role": "viewer", "members": []any{"serviceAccount:desired"}}
			testBindingReferences(t, kube, binding, "clusterId", params)
			if err := binding.SetParameters(params); err != nil {
				t.Fatal(err)
			}
			cfg := tc.provider.Resources[binding.GetTerraformResourceType()]
			clusterService := "mdb." + service + ".v1.ClusterService"
			if service == "kafka" || service == "mongodb" {
				if cfg.UseAsync {
					t.Fatal("bindings must persist pending IAM operations during Create")
				}
				pending := binding.DeepCopyObject().(resource.Terraformed)
				pending.SetFinalizers([]string{"test.example.org/finalizer"})
				testPendingOperation(t, pending, cfg, clusterService)
			}
			testExistingGrants(t, binding, cfg, clusterService)
			target := &bindingTarget{service: clusterService, id: mdbClusterID}
			target.testBindingLifecycle(t, binding, cfg, "viewer")
		})
		if service == "opensearch" {
			t.Run(scope+"/topology", func(t *testing.T) { testClusterTopology(t, test, tc.cluster) })
		}
		t.Run(scope+"/freeze", func(t *testing.T) { testFreeze(t, test, tc.freeze) })
		if tc.policy != nil {
			t.Run(scope+"/retention", func(t *testing.T) { testRetentionPolicy(t, test, tc) })
			t.Run(scope+"/interruptedCreate", func(t *testing.T) { testInterruptedCreate(t, test, tc) })
		}
	}
}

type mdbReconciler struct {
	service  string
	provider *ujconfig.Provider
	kube     client.Client
	setup    terraform.SetupFn
	store    *controller.OperationTrackerStore
}

func (r *mdbReconciler) serve(t *testing.T, rpc func(req, reply any) error) {
	t.Helper()
	sdk, err := ycsdk.Build(t.Context(), options.WithCredentials(&credentials.NoCredentials{}),
		options.WithEndpointsResolver(endpoints.NewSingleEndpointResolver("passthrough:///offline")),
		options.WithCustomDialOptions(grpc.WithUnaryInterceptor(func(ctx context.Context, method string, req, reply any, _ *grpc.ClientConn, _ grpc.UnaryInvoker, _ ...grpc.CallOption) error {
			if method != operation.OperationService_Get_FullMethodName && !strings.HasPrefix(method, "/yandex.cloud.mdb."+r.service+".v1.") {
				return fmt.Errorf("unexpected service: %s", method)
			}
			if q, ok := req.(*maint.CreateChangeFreezeRequest); ok {
				md, _ := metadata.FromOutgoingContext(ctx)
				if key := md.Get("idempotency-key"); len(key) != 1 || key[0] != q.GetStartAt().AsTime().Format(time.RFC3339Nano) {
					return fmt.Errorf("expected managed resource UID as freeze idempotency key, got %v", key)
				}
			}
			if q, ok := req.(*mongodb.CreateBackupRetentionPolicyRequest); ok {
				md, _ := metadata.FromOutgoingContext(ctx)
				if key := md.Get("idempotency-key"); len(key) != 1 || key[0] != fmt.Sprintf("retention-%d", q.GetRetainForDays()) {
					return fmt.Errorf("expected managed resource UID as policy idempotency key, got %v", key)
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

// Simulate restarts by default. Some tests also reconnect with cached state.
func (r *mdbReconciler) connect(t *testing.T, mr resource.Terraformed) managed.ExternalClient {
	t.Helper()
	log := logging.NewNopLogger()
	cfg := r.provider.Resources[mr.GetTerraformResourceType()]
	store := r.store
	if store == nil {
		store = controller.NewOperationStore(log)
	}
	connector := controller.NewTerraformPluginFrameworkConnector(r.kube, r.setup, cfg, store, controller.WithTerraformPluginFrameworkLogger(log))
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
		t.Fatalf("%s: want exists=%t, up to date=%t, got %t, %t, %v", mr.GetTerraformResourceType(), exists, upToDate, obs.ResourceExists, obs.ResourceUpToDate, err)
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

// A changed external name must not let deletion target either the old
// setting from the operation cache or a new ID with the old status.
func testSettingIdentity(t *testing.T, r mdbReconciler, imported resource.Terraformed) {
	t.Helper()
	for _, store := range []*controller.OperationTrackerStore{nil, controller.NewOperationStore(logging.NewNopLogger())} {
		r.store = store
		mr := imported.DeepCopyObject().(resource.Terraformed)
		r.observe(t, mr, true, true)
		meta.SetExternalName(mr, mdbClusterID+":different")
		now := metav1.Now()
		mr.SetDeletionTimestamp(&now)
		if _, err := r.connect(t, mr).Observe(t.Context(), mr); err == nil || !strings.Contains(err.Error(), "ID mismatch") {
			t.Fatalf("expected stale ID rejection with cache=%t, got %v", store != nil, err)
		}
	}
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
	testSettingIdentity(t, r, imported)
	name := r.provider.Resources[mr.GetTerraformResourceType()].ExternalName
	if r.provider.Resources[mr.GetTerraformResourceType()].UseAsync != (r.service == "opensearch") {
		t.Fatal("Kafka and MongoDB freezes must persist their external name synchronously and OpenSearch must keep its async timeouts")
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

func testRetentionPolicy(t *testing.T, r mdbReconciler, tc mdbScope) {
	var policy *mdb.BackupRetentionPolicy
	var readErr error
	var created, deleted int
	active := &maint.ChangeFreeze{
		Id: "active", Status: maint.ChangeFreeze_ACTIVE, ResourcePath: []*maint.Resource{{Id: mdbClusterID}},
		StartAt: timestamppb.New(time.Now().Add(-time.Hour)), EndAt: timestamppb.New(time.Now().Add(time.Hour)),
	}
	// Only the retention policy may be written. In particular, reject any
	// cluster update, IAM mutation or attempt to terminate the active freeze.
	r.serve(t, func(req, reply any) error {
		switch q := req.(type) {
		case *access.ListAccessBindingsRequest:
			if q.GetResourceId() != mdbClusterID {
				return fmt.Errorf("wrong IAM target %s", q.GetResourceId())
			}
			reply.(*access.ListAccessBindingsResponse).AccessBindings = []*access.AccessBinding{
				{RoleId: "viewer", Subject: &access.Subject{Type: "serviceAccount", Id: "desired"}},
				{RoleId: "editor", Subject: &access.Subject{Type: "serviceAccount", Id: "other"}},
			}
		case *maint.GetChangeFreezeRequest:
			if q.GetChangeFreezeId() != active.GetId() {
				return fmt.Errorf("wrong freeze %s", q.GetChangeFreezeId())
			}
			proto.Merge(reply.(*maint.ChangeFreeze), active)
		case *mongodb.GetBackupRetentionPolicyRequest:
			if readErr != nil {
				return readErr
			}
			if q.GetClusterId() != mdbClusterID || q.GetPolicyId() == "" {
				return fmt.Errorf("invalid policy lookup %v", q)
			}
			if policy == nil || q.GetPolicyId() != policy.GetPolicyId() {
				return status.Error(codes.NotFound, "missing policy")
			}
			proto.Merge(reply.(*mdb.BackupRetentionPolicy), policy)
		case *mongodb.CreateBackupRetentionPolicyRequest:
			if policy != nil || q.GetClusterId() != mdbClusterID {
				return fmt.Errorf("unexpected policy create %v", q)
			}
			created++
			policy = &mdb.BackupRetentionPolicy{
				ClusterId: q.GetClusterId(), PolicyId: fmt.Sprintf("policy-%d", created), CreatedAt: timestamppb.Now(),
				PolicyName: q.GetPolicyName(), Description: q.GetDescription(), Cron: q.GetCron(), RetainForDays: q.GetRetainForDays(),
			}
			return mdbOperation(reply, &mdb.CreateBackupRetentionPolicyMetadata{ClusterId: mdbClusterID, PolicyId: policy.GetPolicyId()}, policy)
		case *mongodb.DeleteBackupRetentionPolicyRequest:
			if policy == nil || q.GetClusterId() != mdbClusterID || q.GetPolicyId() != policy.GetPolicyId() {
				return fmt.Errorf("unexpected policy delete %v", q)
			}
			policy = nil
			deleted++
			return mdbOperation(reply, &mdb.DeleteBackupRetentionPolicyMetadata{ClusterId: mdbClusterID, PolicyId: q.GetPolicyId()}, &emptypb.Empty{})
		default:
			return fmt.Errorf("unexpected RPC %T", req)
		}
		return nil
	})
	checkCluster := func() {
		t.Helper()
		parent := tc.cluster.DeepCopyObject().(resource.Terraformed)
		if err := r.kube.Get(t.Context(), client.ObjectKeyFromObject(parent), parent); err != nil || meta.GetExternalName(parent) != mdbClusterID {
			t.Fatalf("lost parent cluster: %v", err)
		}
		for role, member := range map[string]string{"viewer": "desired", "editor": "other"} {
			binding := tc.binding.DeepCopyObject().(resource.Terraformed)
			if err := binding.SetParameters(map[string]any{"cluster_id": mdbClusterID, "role": role, "members": []any{"serviceAccount:" + member}}); err != nil {
				t.Fatal(err)
			}
			meta.SetExternalName(binding, mdbClusterID+","+role)
			r.observe(t, binding, true, true)
		}
		freeze := tc.freeze.DeepCopyObject().(resource.Terraformed)
		freeze.SetManagementPolicies(xpv2.ManagementPolicies{xpv2.ManagementActionObserve})
		meta.SetExternalName(freeze, mdbClusterID+":"+active.GetId())
		r.observe(t, freeze, true, true)
		if state, err := freeze.GetObservation(); err != nil || state["status"] != "ACTIVE" || freeze.GetID() != active.GetId() {
			t.Fatalf("lost active freeze: %v, %v", state, err)
		}
	}
	base := tc.policy
	base.SetNamespace(tc.namespace)
	base.SetName("weekly")
	base.SetManagementPolicies(xpv2.ManagementPolicies{xpv2.ManagementActionAll})
	configured := base.DeepCopyObject().(referenceBinding)
	if err := json.Unmarshal([]byte(`{"spec":{"forProvider":{"clusterIdRef":{"name":"target"},"policyName":"weekly","description":"weekly backups",
		"retainForDays":30,"cron":{"dayOfWeek":"1","dayOfMonth":"*","month":"*","hour":"3","minute":"15"}}}}`), configured); err != nil {
		t.Fatal(err)
	}
	if err := configured.ResolveReferences(t.Context(), r.kube); err != nil {
		t.Fatal(err)
	}
	create := func(mr resource.Terraformed, days int64) {
		t.Helper()
		mr.SetUID(types.UID(fmt.Sprintf("retention-%d", days)))
		readErr = status.Error(codes.PermissionDenied, "policy read denied")
		if _, err := r.observe(t, mr, false, false).Create(t.Context(), mr); err != nil {
			t.Fatal(err)
		}
		if meta.GetExternalName(mr) != mdbClusterID+":"+policy.GetPolicyId() {
			t.Fatal("lost the policy ID before the first successful read")
		}
		if _, err := r.connect(t, mr).Observe(t.Context(), mr); err == nil || !strings.Contains(err.Error(), "policy read denied") {
			t.Fatalf("expected a retryable policy read error, got %v", err)
		}
		readErr = nil
		r.observe(t, mr, true, true)
		r.observe(t, mr, true, true)
		want := &mdb.CronTab{DayOfWeek: "1", DayOfMonth: "*", Month: "*", Hour: "3", Minute: "15"}
		if meta.GetExternalName(mr) != mdbClusterID+":"+policy.GetPolicyId() || policy.GetRetainForDays() != days ||
			policy.GetPolicyName() != "weekly" || policy.GetDescription() != "weekly backups" || !proto.Equal(want, policy.GetCron()) {
			t.Fatalf("wrong policy or schedule: %v, external name %q", policy, meta.GetExternalName(mr))
		}
	}
	remove := func(mr resource.Terraformed) {
		t.Helper()
		now := metav1.Now()
		mr.SetDeletionTimestamp(&now)
		if _, err := r.observe(t, mr, true, true).Delete(t.Context(), mr); err != nil {
			t.Fatal(err)
		}
		r.observe(t, mr, false, false)
	}
	checkCluster()
	create(configured, 30)
	key := meta.GetExternalName(configured)
	name := tc.provider.Resources[base.GetTerraformResourceType()].ExternalName
	for _, invalid := range []string{"policy-1", ":policy-1", "other:policy-1", mdbClusterID + ":", key + ":extra"} {
		if _, err := name.GetImportIDFn(t.Context(), invalid, map[string]any{"cluster_id": mdbClusterID}, nil); err == nil {
			t.Errorf("accepted policy import %q", invalid)
		}
	}
	imported := base.DeepCopyObject().(resource.Terraformed)
	imported.SetManagementPolicies(xpv2.ManagementPolicies{xpv2.ManagementActionObserve})
	meta.SetExternalName(imported, key)
	r.observe(t, imported, true, true)
	state, err := imported.GetObservation()
	if err != nil || state["cluster_id"] != mdbClusterID || state["policy_id"] != policy.GetPolicyId() || imported.GetID() != policy.GetPolicyId() {
		t.Fatalf("incomplete imported policy: %v, %v", state, err)
	}
	testSettingIdentity(t, r, imported)
	// Retain the imported schedule when changing only the duration.
	imported.SetManagementPolicies(xpv2.ManagementPolicies{xpv2.ManagementActionAll})
	if err := imported.SetParameters(map[string]any{
		"policy_name": state["policy_name"], "description": state["description"], "cron": state["cron"], "retain_for_days": 60,
	}); err != nil {
		t.Fatal(err)
	}
	c := r.observe(t, imported, true, false)
	if _, err := c.Update(t.Context(), imported); err == nil || !strings.Contains(err.Error(), "require resource replacement") || !strings.Contains(err.Error(), "retain_for_days") {
		t.Fatalf("expected replacement refusal for retain_for_days, got %v", err)
	}
	if created != 1 || deleted != 0 || policy.GetRetainForDays() != 30 {
		t.Fatal("changed the original policy in place")
	}
	params, err := imported.GetParameters()
	if err != nil {
		t.Fatal(err)
	}
	remove(imported)
	replacement := base.DeepCopyObject().(resource.Terraformed)
	params["cluster_id"] = mdbClusterID
	if err := replacement.SetParameters(params); err != nil {
		t.Fatal(err)
	}
	create(replacement, 60)
	if meta.GetExternalName(replacement) == key || created != 2 || deleted != 1 {
		t.Fatal("expected a new retention policy")
	}
	checkCluster()
	remove(replacement)
	checkCluster()
}

// A failed poll can be followed by a controller restart and immediate CR
// deletion. The finalizer must wait for the pending setting and remove it.
func testInterruptedCreate(t *testing.T, r mdbReconciler, tc mdbScope) {
	start := time.Now().UTC().Truncate(time.Second).Add(time.Hour)
	freeze := &maint.ChangeFreeze{
		Id: "freeze", ResourcePath: []*maint.Resource{{Id: mdbClusterID}}, Status: maint.ChangeFreeze_SCHEDULED,
		StartAt: timestamppb.New(start), EndAt: timestamppb.New(start.Add(time.Hour)),
	}
	policy := &mdb.BackupRetentionPolicy{ClusterId: mdbClusterID, PolicyId: "policy", PolicyName: "weekly", RetainForDays: 30}
	for _, setting := range []struct {
		base             resource.Terraformed
		uid              string
		params           map[string]any
		metadata, result proto.Message
	}{
		{tc.freeze, start.Format(time.RFC3339), map[string]any{
			"resource_id": mdbClusterID, "start_at": start.Format(time.RFC3339), "end_at": start.Add(time.Hour).Format(time.RFC3339),
		}, &maint.CreateChangeFreezeMetadata{ResourceId: mdbClusterID}, freeze},
		{tc.policy, "retention-30", map[string]any{
			"cluster_id": mdbClusterID, "policy_name": "weekly", "retain_for_days": 30,
		}, &mdb.CreateBackupRetentionPolicyMetadata{ClusterId: mdbClusterID, PolicyId: policy.GetPolicyId()}, policy},
	} {
		var pollingFailed, done, deleted, unavailable bool
		var createErr error
		r.serve(t, func(req, reply any) error {
			switch q := req.(type) {
			case *maint.CreateChangeFreezeRequest, *mongodb.CreateBackupRetentionPolicyRequest:
				if createErr != nil {
					return createErr
				}
				if done {
					return mdbOperation(reply, setting.metadata, setting.result)
				}
				reply.(*operation.Operation).Id = "operation"
			case *operation.GetOperationRequest:
				if q.GetOperationId() != "operation" {
					return fmt.Errorf("wrong operation %q", q.GetOperationId())
				}
				if !pollingFailed {
					pollingFailed = true
					return status.Error(codes.PermissionDenied, "poll failed")
				}
				if done {
					return mdbOperation(reply, setting.metadata, setting.result)
				}
			case *maint.GetChangeFreezeRequest:
				if unavailable || q.GetChangeFreezeId() == "gone" {
					return status.Error(codes.NotFound, "previous freeze deleted")
				}
				if q.GetChangeFreezeId() != freeze.GetId() {
					return fmt.Errorf("wrong freeze ID")
				}
				proto.Merge(reply.(*maint.ChangeFreeze), freeze)
			case *mongodb.GetBackupRetentionPolicyRequest:
				if unavailable || q.GetPolicyId() == "gone" {
					return status.Error(codes.NotFound, "previous policy deleted")
				}
				if q.GetClusterId() != mdbClusterID || q.GetPolicyId() != policy.GetPolicyId() {
					return fmt.Errorf("wrong policy ID")
				}
				proto.Merge(reply.(*mdb.BackupRetentionPolicy), policy)
			case *maint.TerminateChangeFreezeRequest:
				deleted = q.GetChangeFreezeId() == freeze.GetId()
				return mdbOperation(reply, &maint.TerminateChangeFreezeMetadata{}, &maint.TerminateChangeFreezeResponse{})
			case *mongodb.DeleteBackupRetentionPolicyRequest:
				deleted = q.GetClusterId() == mdbClusterID && q.GetPolicyId() == policy.GetPolicyId()
				return mdbOperation(reply, &mdb.DeleteBackupRetentionPolicyMetadata{}, &emptypb.Empty{})
			default:
				return fmt.Errorf("unexpected RPC %T", req)
			}
			return nil
		})
		mr := setting.base.DeepCopyObject().(resource.Terraformed)
		mr.SetUID(types.UID(setting.uid))
		if err := mr.SetParameters(setting.params); err != nil {
			t.Fatal(err)
		}
		base := mr
		base.SetNamespace(tc.namespace)
		base.SetManagementPolicies(xpv2.ManagementPolicies{xpv2.ManagementActionObserve, xpv2.ManagementActionCreate, xpv2.ManagementActionDelete})
		currentKey := mdbClusterID + ":" + policy.GetPolicyId()
		previous := map[string]any{"id": "gone", "cluster_id": mdbClusterID, "policy_id": "gone"}
		if setting.result == freeze {
			currentKey = mdbClusterID + ":" + freeze.GetId()
			previous = map[string]any{"id": "gone", "resource_id": mdbClusterID, "change_freeze_id": "gone"}
		}
		for _, test := range []struct{ name, external string }{{"new", ""}, {"missing", mdbClusterID + ":gone"}} {
			t.Run(setting.base.GetTerraformResourceType()+"/"+test.name, func(t *testing.T) {
				pollingFailed, done, deleted = false, false, false
				mr := base.DeepCopyObject().(resource.Terraformed)
				meta.SetExternalName(mr, test.external)
				if _, err := r.observe(t, mr, false, false).Create(t.Context(), mr); err == nil || !strings.Contains(err.Error(), "poll failed") {
					t.Fatalf("expected a polling error, got %v", err)
				}
				// Persist the annotations as the managed reconciler does after Create.
				mr.SetName("interrupted-" + test.name)
				mr.SetFinalizers([]string{"test.example.org/finalizer"})
				if err := r.kube.Create(t.Context(), mr); err != nil {
					t.Fatal(err)
				}
				if test.external == "" {
					if err := r.kube.Delete(t.Context(), mr); err != nil {
						t.Fatal(err)
					}
					if err := r.kube.Get(t.Context(), client.ObjectKeyFromObject(mr), mr); err != nil {
						t.Fatal(err)
					}
				}
				if _, err := r.connect(t, mr).Observe(t.Context(), mr); err == nil || !strings.Contains(err.Error(), "still running") {
					t.Fatalf("expected to block deletion while creation is pending, got %v", err)
				}
				// The operation finished before the setting became visible. The
				// runtime checks this timestamp before releasing the finalizer.
				done, unavailable = true, true
				r.observe(t, mr, false, false)
				unavailable = false
				fresh := base.DeepCopyObject().(resource.Terraformed)
				if err := r.kube.Get(t.Context(), client.ObjectKeyFromObject(mr), fresh); err != nil {
					t.Fatal(err)
				}
				if !meta.ExternalCreateSucceededDuring(fresh, 30*time.Second) || meta.GetExternalName(fresh) != currentKey ||
					fresh.GetAnnotations()["mdb.yandex-cloud.jet.crossplane.io/pending-create"] != "" {
					t.Fatalf("recovery did not persist the new identity and grace period: %v", fresh.GetAnnotations())
				}
				now := metav1.Now()
				fresh.SetDeletionTimestamp(&now)
				cached := r
				cached.store = controller.NewOperationStore(logging.NewNopLogger())
				if setting.result == freeze {
					// Observe succeeded, but the owner lookup just before termination
					// hits a stale replica. Upjet must not cache a successful Delete.
					c := cached.observe(t, fresh, true, true)
					unavailable = true
					_, err := c.Delete(t.Context(), fresh)
					unavailable = false
					if err == nil || deleted {
						t.Fatalf("expected a retry after the second Get missed the freeze, got %v", err)
					}
				}
				if _, err := cached.observe(t, fresh, true, true).Delete(t.Context(), fresh); err != nil || !deleted {
					t.Fatalf("failed to delete recovered %s: %v", mr.GetTerraformResourceType(), err)
				}
			})
		}
		t.Run(setting.base.GetTerraformResourceType()+"/recreated", func(t *testing.T) {
			// Simulate a restart after Crossplane saves the new annotations
			// but before it writes the new ID to status.
			done, deleted = true, false
			mr := base.DeepCopyObject().(resource.Terraformed)
			meta.SetExternalName(mr, mdbClusterID+":gone")
			if err := mr.SetObservation(previous); err != nil {
				t.Fatal(err)
			}
			restarted := mr.DeepCopyObject().(resource.Terraformed)
			if _, err := r.observe(t, mr, false, false).Create(t.Context(), mr); err != nil {
				t.Fatal(err)
			}
			restarted.SetAnnotations(mr.GetAnnotations())
			now := metav1.Now()
			restarted.SetDeletionTimestamp(&now)
			if _, err := r.observe(t, restarted, true, true).Delete(t.Context(), restarted); err != nil || !deleted {
				t.Fatalf("failed to delete recreated setting after restart: %v", err)
			}
		})
		t.Run(setting.base.GetTerraformResourceType()+"/lostResponse", func(t *testing.T) {
			createErr = status.Error(codes.Unknown, "lost response")
			deleted = false
			mr := base.DeepCopyObject().(resource.Terraformed)
			meta.SetExternalName(mr, mdbClusterID+":gone")
			if err := mr.SetObservation(previous); err != nil {
				t.Fatal(err)
			}
			if _, err := r.observe(t, mr, false, false).Create(t.Context(), mr); err == nil || !strings.Contains(err.Error(), "lost response") {
				t.Fatalf("expected a transport failure, got %v", err)
			}
			now := metav1.Now()
			mr.SetDeletionTimestamp(&now)
			if _, err := r.connect(t, mr).Observe(t.Context(), mr); err == nil || !strings.Contains(err.Error(), "outcome unknown") {
				t.Fatalf("must block deletion with an unknown outcome, got %v", err)
			}
			// Follow the documented manual confirmation after checking the cluster.
			meta.SetExternalName(mr, currentKey)
			meta.AddAnnotations(mr, map[string]string{"mdb.yandex-cloud.jet.crossplane.io/recreated-setting": currentKey})
			meta.RemoveAnnotations(mr, "mdb.yandex-cloud.jet.crossplane.io/pending-create")
			if _, err := r.observe(t, mr, true, true).Delete(t.Context(), mr); err != nil || !deleted {
				t.Fatalf("failed to delete manually confirmed setting: %v", err)
			}
		})
		t.Run(setting.base.GetTerraformResourceType()+"/rejected", func(t *testing.T) {
			createErr = status.Error(codes.PermissionDenied, "create denied")
			mr := base.DeepCopyObject().(resource.Terraformed)
			if _, err := r.observe(t, mr, false, false).Create(t.Context(), mr); err == nil || !strings.Contains(err.Error(), "create denied") {
				t.Fatalf("expected a rejected request, got %v", err)
			}
			now := metav1.Now()
			mr.SetDeletionTimestamp(&now)
			r.observe(t, mr, false, false)
		})
	}
}

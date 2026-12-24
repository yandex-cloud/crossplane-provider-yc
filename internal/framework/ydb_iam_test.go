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
	"strings"
	"testing"

	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	ujconfig "github.com/crossplane/upjet/v2/pkg/config"
	"github.com/crossplane/upjet/v2/pkg/resource"
	"github.com/yandex-cloud/go-genproto/yandex/cloud/access"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	cluster "github.com/yandex-cloud/crossplane-provider-yc/apis/cluster/ydb/v1alpha1"
	namespaced "github.com/yandex-cloud/crossplane-provider-yc/apis/namespaced/ydb/v1alpha1"
	"github.com/yandex-cloud/crossplane-provider-yc/config"
)

const ydbService = "ydb.v1.DatabaseService"

func TestYDBDatabaseIAM(t *testing.T) {
	for _, tc := range []struct {
		provider        *ujconfig.Provider
		binding, member resource.Terraformed
	}{
		{config.GetProvider(), &cluster.DatabaseIAMBinding{}, &cluster.DatabaseIAMMember{}},
		{config.GetProviderNamespaced(), &namespaced.DatabaseIAMBinding{}, &namespaced.DatabaseIAMMember{}},
	} {
		t.Run(tc.provider.RootGroup, func(t *testing.T) {
			for mr, params := range map[resource.Terraformed]map[string]any{
				tc.binding: {"database_id": "target-id", "role": "viewer", "members": []any{"serviceAccount:desired"}},
				tc.member:  {"database_id": "target-id", "role": "ydb.viewer", "member": "serviceAccount:desired"},
			} {
				mr.SetName("grant")
				mr.SetFinalizers([]string{"test.example.org/finalizer"})
				mr.SetManagementPolicies([]xpv2.ManagementAction{xpv2.ManagementActionAll})
				if err := mr.SetParameters(params); err != nil {
					t.Fatal(err)
				}
				name := tc.provider.Resources[mr.GetTerraformResourceType()].ExternalName
				id, err := name.GetExternalNameFn(params)
				if err != nil {
					t.Fatal(err)
				}
				if key, err := name.GetImportIDFn(t.Context(), id, params, nil); err != nil || key != strings.ReplaceAll(id, "/", ",") {
					t.Fatalf("import key for %q = %q, %v", id, key, err)
				}
				if _, err := name.GetIDFn(t.Context(), "other"+id, params, nil); err == nil {
					t.Fatalf("accepted a different database for %q", id)
				}
			}
			binding := tc.provider.Resources["yandex_ydb_database_iam_binding"]
			member := tc.provider.Resources["yandex_ydb_database_iam_member"]
			if binding.UseAsync || member.UseAsync {
				t.Fatal("YDB grants must persist the creation result and operation ID together")
			}
			testPendingOperation(t, tc.binding.DeepCopyObject().(resource.Terraformed), binding)
			testPendingOperation(t, tc.member.DeepCopyObject().(resource.Terraformed), member)
			for _, cancel := range []bool{false, true} {
				testPendingBindingUpdate(t, tc.binding.DeepCopyObject().(resource.Terraformed), binding, cancel)
			}
			testExistingGrants(t, tc.binding, binding, ydbService)
			testYDBBindingRecovery(t, tc.binding, binding)
			testYDBInternalError(t, tc.binding.DeepCopyObject().(resource.Terraformed), binding)
			target := &bindingTarget{service: ydbService, id: "target-id"}
			target.testGrantLifecycle(t, tc.provider, tc.binding, tc.member, "ydb.viewer")
		})
	}
}

func testPendingOperation(t *testing.T, mr resource.Terraformed, cfg *ujconfig.Resource) {
	t.Helper()
	target := &bindingTarget{service: ydbService, id: "target-id", operationID: "op-1", pollErr: status.Error(codes.Internal, "poll failed")}
	connect := target.connectorFactory(t, cfg)
	// If the first RPC times out, YDB may have accepted the write without
	// returning an operation ID. An empty role is not proof of rejection.
	target.updateErr = status.Error(codes.DeadlineExceeded, "no response")
	unconfirmed := mr.DeepCopyObject().(resource.Terraformed)
	if _, err := observeGrant(t, connect(), unconfirmed, false, false).Create(t.Context(), unconfirmed); err == nil {
		t.Fatal("expected a YDB dispatch timeout")
	}
	target.updateErr = nil
	deleting := unconfirmed.DeepCopyObject().(resource.Terraformed)
	now := metav1.Now()
	deleting.SetDeletionTimestamp(&now)
	checkUnconfirmed(t, target, cfg, deleting)

	external := observeGrant(t, connect(), mr, false, false)
	if _, err := external.Create(t.Context(), mr); err == nil || !strings.Contains(err.Error(), "poll failed") {
		t.Fatalf("expected the YDB polling error, got %v", err)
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
		t.Fatalf("unconfirmed YDB write did not block reconciliation: %v", err)
	}
}

func newYDBTestClient(t *testing.T, mr client.Object) client.Client {
	t.Helper()
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{cluster.AddToScheme, namespaced.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(mr).Build()
}

func testPendingBindingUpdate(t *testing.T, mr resource.Terraformed, cfg *ujconfig.Resource, expire bool) {
	t.Helper()
	mr.SetName("binding")
	if _, ok := mr.(*namespaced.DatabaseIAMBinding); ok {
		mr.SetNamespace("default")
	}
	meta.SetExternalName(mr, "target-id/viewer")
	params := map[string]any{"database_id": "target-id", "role": "viewer", "members": []any{"serviceAccount:old", "serviceAccount:new"}}
	if err := mr.SetParameters(params); err != nil {
		t.Fatal(err)
	}
	kube := newYDBTestClient(t, mr)
	target := &bindingTarget{
		kube: kube, service: ydbService, id: "target-id", operationID: "op-2", pollErr: status.Error(codes.Internal, "poll failed"),
		grants: []*access.AccessBinding{{RoleId: "viewer", Subject: &access.Subject{Type: "serviceAccount", Id: "old"}}},
	}
	connect := target.connectorFactory(t, cfg)
	external := observeGrant(t, connect(), mr, true, false)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	target.accept = func() {
		// Immediately after acceptance, even a new controller without the
		// operation ID must not consider deletion safe.
		saved := mr.DeepCopyObject().(resource.Terraformed)
		saved.SetAnnotations(nil)
		if err := kube.Get(t.Context(), client.ObjectKeyFromObject(mr), saved); err != nil {
			t.Fatal(err)
		}
		checkUnconfirmed(t, target, cfg, saved)
		if expire {
			cancel()
		}
	}
	if _, err := external.Update(ctx, mr); err == nil || !expire && !strings.Contains(err.Error(), "poll failed") {
		t.Fatalf("expected the YDB polling error, got %v", err)
	}
	target.accept = nil
	grant := &access.AccessBinding{RoleId: "viewer", Subject: &access.Subject{Type: "serviceAccount", Id: "new"}}
	target.checkWrite(t, access.AccessBindingAction_ADD, grant)

	// Discard all local changes. Crossplane doesn't save metadata after
	// Update errors, so only the operation ID patched to Kubernetes survives.
	if err := kube.Delete(t.Context(), mr); err != nil {
		t.Fatal(err)
	}
	deleting := mr.DeepCopyObject().(resource.Terraformed)
	deleting.SetAnnotations(nil)
	if err := kube.Get(t.Context(), client.ObjectKeyFromObject(mr), deleting); err != nil {
		t.Fatal(err)
	}
	target.pollErr = nil
	external, err := connect().Connect(t.Context(), deleting)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := external.Observe(t.Context(), deleting); err == nil || !strings.Contains(err.Error(), "op-2 is still running") {
		t.Fatalf("lost pending update after restart: %v", err)
	}
	target.done = true
	target.grants = append(target.grants, grant)
	if _, err := observeGrant(t, connect(), deleting, true, true).Delete(t.Context(), deleting); err != nil {
		t.Fatal(err)
	}
	if len(target.grants) != 0 {
		t.Fatalf("pending update leaked grants: %v", target.grants)
	}
}

func testYDBBindingRecovery(t *testing.T, mr resource.Terraformed, cfg *ujconfig.Resource) {
	t.Helper()
	grant := &access.AccessBinding{RoleId: "viewer", Subject: &access.Subject{Type: "serviceAccount", Id: "desired"}}
	peer := &access.AccessBinding{RoleId: "viewer", Subject: &access.Subject{Type: "serviceAccount", Id: "peer"}}
	target := &bindingTarget{service: ydbService, id: "target-id", grants: []*access.AccessBinding{peer}}
	connect := target.connectorFactory(t, cfg)
	fresh := mr.DeepCopyObject().(resource.Terraformed)
	fresh.SetManagementPolicies([]xpv2.ManagementAction{xpv2.ManagementActionObserve, xpv2.ManagementActionCreate, xpv2.ManagementActionDelete})
	external := observeGrant(t, connect(), fresh, false, false)
	if _, err := external.Create(t.Context(), fresh); err == nil || meta.GetExternalName(fresh) != "" {
		t.Fatalf("claimed an existing role without import: %q, %v", meta.GetExternalName(fresh), err)
	}

	// With Update disabled, a role containing only a subset of the desired
	// members must still go through Create to grant the missing member.
	params := map[string]any{"database_id": target.id, "role": "viewer", "members": []any{"serviceAccount:peer", "serviceAccount:desired"}}
	if err := fresh.SetParameters(params); err != nil {
		t.Fatal(err)
	}
	external = observeGrant(t, connect(), fresh, false, false)
	target.updateErr = status.Error(codes.Internal, "lost response")
	if _, err := external.Create(t.Context(), fresh); err == nil || !strings.Contains(err.Error(), "lost response") {
		t.Fatalf("expected the YDB write error, got %v", err)
	}
	if meta.GetExternalName(fresh) != "" {
		t.Fatalf("claimed an existing role after a failed write: %q", meta.GetExternalName(fresh))
	}

	// An Internal error doesn't establish whether the write took effect.
	// Simulate an operator verifying the outcome and resuming reconciliation.
	target.updateErr = nil
	checkUnconfirmed(t, target, cfg, fresh)
	meta.RemoveAnnotations(fresh, "ydb.yandex-cloud.jet.crossplane.io/pending-operation")
	deleting := fresh.DeepCopyObject().(resource.Terraformed)
	params["members"] = []any{"serviceAccount:changed"}
	if err := deleting.SetParameters(params); err != nil {
		t.Fatal(err)
	}
	now := metav1.Now()
	deleting.SetDeletionTimestamp(&now)
	observeGrant(t, connect(), deleting, false, false)

	// If the write took effect but the reply was lost, only the attempted
	// additions need cleanup, even after a spec change and a restart.
	target.grants = append(target.grants, grant)
	attempt := deleting.DeepCopyObject().(resource.Terraformed)
	if _, err := observeGrant(t, connect(), attempt, true, false).Delete(t.Context(), attempt); err != nil {
		t.Fatal(err)
	}
	target.checkWrite(t, access.AccessBindingAction_REMOVE, grant)
	observeGrant(t, connect(), deleting, false, false)

	// If a retry replaces the partially granted subject, only that subject
	// may be removed. Existing members are still protected before import.
	target.grants = append(target.grants, grant)
	changed := fresh.DeepCopyObject().(resource.Terraformed)
	changed.SetManagementPolicies([]xpv2.ManagementAction{xpv2.ManagementActionAll})
	if err := changed.SetParameters(params); err != nil {
		t.Fatal(err)
	}
	if _, err := observeGrant(t, connect(), changed, false, false).Create(t.Context(), changed); err == nil {
		t.Fatal("revoked an unrelated member while retrying creation")
	}
	params["members"] = []any{"serviceAccount:peer", "serviceAccount:changed"}
	if err := changed.SetParameters(params); err != nil {
		t.Fatal(err)
	}
	if _, err := observeGrant(t, connect(), changed, false, false).Create(t.Context(), changed); err != nil {
		t.Fatal(err)
	}
	observeGrant(t, connect(), changed, true, true)
	if len(target.writes) != 1 || len(target.grants) != 2 || target.grants[0] != peer || target.grants[1].GetSubject().GetId() != "changed" {
		t.Fatalf("unexpected grants after retry: %v, writes: %v", target.grants, target.writes)
	}
	target.grants = []*access.AccessBinding{peer}
	target.writes = nil

	// A retry after a rejected write still goes through Create. Once the
	// role is owned, deletion must revoke the whole role.
	if _, err := observeGrant(t, connect(), fresh, false, false).Create(t.Context(), fresh); err != nil {
		t.Fatal(err)
	}
	target.checkWrite(t, access.AccessBindingAction_ADD, grant)
	if meta.GetExternalName(fresh) != "target-id/viewer" {
		t.Fatalf("lost binding identity after retry: %q", meta.GetExternalName(fresh))
	}
	deleting = mr.DeepCopyObject().(resource.Terraformed)
	deleting.SetAnnotations(fresh.GetAnnotations())
	deleting.SetDeletionTimestamp(&now)
	if _, err := observeGrant(t, connect(), deleting, true, false).Delete(t.Context(), deleting); err != nil {
		t.Fatal(err)
	}
	if len(target.grants) != 0 {
		t.Fatalf("binding cleanup left grants %v", target.grants)
	}
}

func testYDBInternalError(t *testing.T, mr resource.Terraformed, cfg *ujconfig.Resource) {
	t.Helper()
	grant := &access.AccessBinding{RoleId: "viewer", Subject: &access.Subject{Type: "serviceAccount", Id: "desired"}}
	target := &bindingTarget{service: ydbService, id: "target-id", grants: []*access.AccessBinding{grant}}
	connect := target.connectorFactory(t, cfg)
	meta.SetExternalName(mr, "target-id,viewer")
	external, err := connect().Connect(t.Context(), mr)
	if err != nil {
		t.Fatal(err)
	}
	// A temporary read failure must not look like a missing role.
	target.listErr = status.Error(codes.Internal, "YDB read failed")
	if _, err := external.Observe(t.Context(), mr); err == nil || !strings.Contains(err.Error(), "YDB read failed") {
		t.Fatalf("expected the YDB read error, got %v", err)
	}
	target.listErr = nil
	external = observeGrant(t, connect(), mr, true, true)
	target.updateErr = status.Error(codes.Internal, "YDB write failed")
	if _, err := external.Delete(t.Context(), mr); err == nil || !strings.Contains(err.Error(), "YDB write failed") {
		t.Fatalf("expected the YDB write error, got %v", err)
	}
	target.updateErr = nil
	if _, err := observeGrant(t, connect(), mr, true, true).Delete(t.Context(), mr); err != nil {
		t.Fatal(err)
	}
	target.checkWrite(t, access.AccessBindingAction_REMOVE, grant)
}

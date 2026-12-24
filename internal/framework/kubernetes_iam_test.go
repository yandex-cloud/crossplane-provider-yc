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
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	ujconfig "github.com/crossplane/upjet/v2/pkg/config"
	"github.com/crossplane/upjet/v2/pkg/resource"
	"github.com/yandex-cloud/go-genproto/yandex/cloud/access"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	clusteriam "github.com/yandex-cloud/crossplane-provider-yc/apis/cluster/iam/v1alpha1"
	cluster "github.com/yandex-cloud/crossplane-provider-yc/apis/cluster/kubernetes/v1alpha1"
	namespacediam "github.com/yandex-cloud/crossplane-provider-yc/apis/namespaced/iam/v1alpha1"
	namespaced "github.com/yandex-cloud/crossplane-provider-yc/apis/namespaced/kubernetes/v1alpha1"
	"github.com/yandex-cloud/crossplane-provider-yc/config"
)

func TestKubernetesClusterIAM(t *testing.T) {
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{
		cluster.AddToScheme, clusteriam.AddToScheme, namespaced.AddToScheme, namespacediam.AddToScheme,
	} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		namespace        string
		cluster, account client.Object
		binding, member  resource.Terraformed
		provider         *ujconfig.Provider
	}{
		{"", &cluster.Cluster{}, &clusteriam.ServiceAccount{}, &cluster.ClusterIAMBinding{}, &cluster.ClusterIAMMember{}, config.GetProvider()},
		{"test", &namespaced.Cluster{}, &namespacediam.ServiceAccount{}, &namespaced.ClusterIAMBinding{}, &namespaced.ClusterIAMMember{}, config.GetProviderNamespaced()},
	} {
		t.Run(tc.provider.RootGroup, func(t *testing.T) {
			tc.cluster.SetName("target")
			meta.SetExternalName(tc.cluster, "target-id")
			tc.account.SetName("account")
			meta.SetExternalName(tc.account, "desired")
			for _, obj := range []client.Object{tc.cluster, tc.account, tc.binding, tc.member} {
				obj.SetNamespace(tc.namespace)
				obj.SetLabels(map[string]string{"name": obj.GetName()})
			}
			reader := fake.NewClientBuilder().WithScheme(scheme).WithObjects(tc.cluster, tc.account).Build()
			for mr, params := range map[resource.Terraformed]map[string]any{
				tc.binding: {"cluster_id": "target-id", "role": "viewer", "members": []any{"serviceAccount:desired"}},
				tc.member:  {"cluster_id": "target-id", "role": "k8s.viewer", "member": "serviceAccount:desired"},
			} {
				testBindingReferences(t, reader, mr, "clusterId", params)
				// Reconciliation must also work without LateInitialize.
				mr.SetManagementPolicies([]xpv2.ManagementAction{
					xpv2.ManagementActionObserve, xpv2.ManagementActionCreate,
					xpv2.ManagementActionUpdate, xpv2.ManagementActionDelete,
				})
				if err := mr.SetParameters(params); err != nil {
					t.Fatal(err)
				}
			}

			binding := tc.provider.Resources["yandex_kubernetes_cluster_iam_binding"]
			member := tc.provider.Resources["yandex_kubernetes_cluster_iam_member"]
			if !binding.UseAsync || !member.UseAsync {
				t.Fatal("IAM operations must outlive the controller's three-minute timeout")
			}
			const service = "k8s.v1.ClusterService"
			testExistingGrants(t, tc.binding, binding, service)
			// Expiring the provider deadline during sleep_after must leave
			// the applied binding identifiable, even across a restart.
			synctest.Test(t, func(t *testing.T) {
				mr := tc.binding.DeepCopyObject().(resource.Terraformed)
				params, err := mr.GetParameters()
				if err != nil {
					t.Fatal(err)
				}
				params["sleep_after"] = 181
				if err := mr.SetParameters(params); err != nil {
					t.Fatal(err)
				}
				target := &bindingTarget{service: service, id: "target-id"}
				connect := target.connectorFactory(t, binding)
				connector := connect()
				ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
				defer cancel()
				external := observeGrant(t, connector, mr, false, false)
				if _, err := external.Create(ctx, mr); err != nil || meta.GetExternalName(mr) != "target-id/viewer" {
					t.Fatalf("grant lost during post-create wait: name %q, error %v", meta.GetExternalName(mr), err)
				}
				// Simulate a status update that persisted without the annotation.
				meta.SetExternalName(mr, "")
				observeGrant(t, connector, mr, true, true)
				meta.SetExternalName(mr, "")
				if _, err := observeGrant(t, connect(), mr, true, true).Delete(t.Context(), mr); err != nil {
					t.Fatal(err)
				}
				if len(target.grants) != 0 || len(target.writes) != 2 {
					t.Fatalf("unexpected grants %v, writes %v", target.grants, target.writes)
				}
			})

			peer := &access.AccessBinding{RoleId: "k8s.viewer", Subject: &access.Subject{Type: "serviceAccount", Id: "peer"}}
			want := &access.AccessBinding{RoleId: "k8s.viewer", Subject: &access.Subject{Type: "serviceAccount", Id: "desired"}}
			target := &bindingTarget{service: service, id: "target-id", grants: []*access.AccessBinding{peer}}
			connect := target.connectorFactory(t, member)
			const id = "target-id/k8s.viewer/serviceAccount:desired"
			imported := tc.member.DeepCopyObject().(resource.Terraformed)
			external := observeGrant(t, connect(), tc.member, false, false)
			if _, err := external.Create(t.Context(), tc.member); err != nil || tc.member.GetID() != id || meta.GetExternalName(tc.member) != id {
				t.Fatalf("create returned ID %q, external name %q, error %v", tc.member.GetID(), meta.GetExternalName(tc.member), err)
			}
			target.checkWrite(t, access.AccessBindingAction_ADD, want)
			// A grant can already exist when a member is first reconciled.
			observeGrant(t, connect(), imported.DeepCopyObject().(resource.Terraformed), true, true)

			// Manage a different role on the same cluster while both members exist.
			target.testBindingLifecycle(t, tc.binding, binding, "viewer")
			meta.SetExternalName(imported, "target-id,k8s.viewer,serviceAccount:desired")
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
		})
	}
}

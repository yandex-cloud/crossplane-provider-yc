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

	"github.com/crossplane/crossplane-runtime/v2/pkg/logging"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	ujconfig "github.com/crossplane/upjet/v2/pkg/config"
	"github.com/crossplane/upjet/v2/pkg/controller"
	"github.com/crossplane/upjet/v2/pkg/resource"
	"github.com/google/go-cmp/cmp"
	"github.com/yandex-cloud/go-genproto/yandex/cloud/access"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	cluster "github.com/yandex-cloud/crossplane-provider-yc/apis/cluster/compute/v1alpha1"
	clusteriam "github.com/yandex-cloud/crossplane-provider-yc/apis/cluster/iam/v1alpha1"
	namespaced "github.com/yandex-cloud/crossplane-provider-yc/apis/namespaced/compute/v1alpha1"
	namespacediam "github.com/yandex-cloud/crossplane-provider-yc/apis/namespaced/iam/v1alpha1"
	"github.com/yandex-cloud/crossplane-provider-yc/config"
)

func TestComputeIAMBindings(t *testing.T) {
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{
		cluster.AddToScheme, clusteriam.AddToScheme, namespaced.AddToScheme, namespacediam.AddToScheme,
	} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	for _, scope := range []struct {
		compute, iam schema.GroupVersion
		namespace    string
		provider     *ujconfig.Provider
	}{
		{cluster.CRDGroupVersion, clusteriam.CRDGroupVersion, "", config.GetProvider()},
		{namespaced.CRDGroupVersion, namespacediam.CRDGroupVersion, "test", config.GetProviderNamespaced()},
	} {
		for target, kind := range map[string]string{
			"disk_placement_group": "DiskPlacementGroup",
			"filesystem":           "Filesystem",
			"gpu_cluster":          "GpuCluster",
			"image":                "Image",
			"instance":             "Instance",
			"placement_group":      "PlacementGroup",
			"snapshot":             "Snapshot",
			"snapshot_schedule":    "SnapshotSchedule",
		} {
			t.Run(scope.compute.Group+"/"+kind, func(t *testing.T) {
				newObject := func(gvk schema.GroupVersionKind, name, id string) resource.Terraformed {
					t.Helper()
					obj, err := scheme.New(gvk)
					if err != nil {
						t.Fatal(err)
					}
					mr := obj.(resource.Terraformed)
					mr.SetName(name)
					mr.SetNamespace(scope.namespace)
					mr.SetLabels(map[string]string{"name": name})
					meta.SetExternalName(mr, id)
					return mr
				}
				targetObject := newObject(scope.compute.WithKind(kind), "target", "target-id")
				account := newObject(scope.iam.WithKind("ServiceAccount"), "account", "desired")
				reader := fake.NewClientBuilder().WithScheme(scheme).WithObjects(targetObject, account).Build()
				mr := newObject(scope.compute.WithKind(kind+"IAMBinding"), "binding", "")
				field := strings.ToLower(kind[:1]) + kind[1:] + "Id"
				params := map[string]any{target + "_id": "target-id", "role": "viewer", "members": []any{"serviceAccount:desired"}}
				testBindingReferences(t, reader, mr, field, params)

				tfName := "yandex_compute_" + target + "_iam_binding"
				cfg := scope.provider.Resources[tfName]
				if cfg == nil || mr.GetTerraformResourceType() != tfName {
					t.Fatalf("expected registration for %s", tfName)
				}
				for _, external := range []string{"target-id,viewer", "target-id/viewer"} {
					if id, err := cfg.ExternalName.GetImportIDFn(t.Context(), external, params, nil); err != nil || id != "target-id,viewer" {
						t.Fatalf("import key for %q = %q, %v", external, id, err)
					}
				}
				for _, external := range []string{"other,viewer", "target-id/editor"} {
					if _, err := cfg.ExternalName.GetIDFn(t.Context(), external, params, nil); err == nil {
						t.Fatalf("accepted mismatched binding %q", external)
					}
				}
				mr.SetManagementPolicies([]xpv2.ManagementAction{xpv2.ManagementActionAll})
				if err := mr.SetParameters(params); err != nil {
					t.Fatal(err)
				}
				service := "compute.v1." + kind + "Service"
				testExistingComputeGrants(t, mr, cfg, service)
				testBindingLifecycle(t, mr, cfg, service, "target-id", "viewer")
			})
		}
	}
}

func testExistingComputeGrants(t *testing.T, mr resource.Terraformed, cfg *ujconfig.Resource, service string) {
	t.Helper()
	existing := &access.AccessBinding{RoleId: "viewer", Subject: &access.Subject{Type: "serviceAccount", Id: "existing"}}
	target := &bindingTarget{service: service, id: "target-id", grants: []*access.AccessBinding{existing}}
	setup := target.setup(t)
	log := logging.NewNopLogger()
	for _, id := range []string{"existing", "desired"} {
		existing.Subject.Id = id
		fresh := mr.DeepCopyObject().(resource.Terraformed)
		connector := controller.NewTerraformPluginFrameworkConnector(nil, setup, cfg,
			controller.NewOperationStore(log), controller.WithTerraformPluginFrameworkLogger(log))
		external, err := connector.Connect(t.Context(), fresh)
		if err != nil {
			t.Fatal(err)
		}
		if obs, err := external.Observe(t.Context(), fresh); err != nil || obs.ResourceExists || meta.GetExternalName(fresh) != "" {
			t.Fatalf("unexpected adoption: %+v, %v", obs, err)
		}
		_, err = external.Create(t.Context(), fresh)
		if id == "existing" {
			if err == nil || !strings.Contains(err.Error(), "target-id,viewer") {
				t.Fatalf("expected import instructions, got %v", err)
			}
		} else if err != nil || fresh.GetID() != "target-id/viewer" {
			t.Fatalf("recover matching role: ID %q, error %v", fresh.GetID(), err)
		}
		if len(target.writes) != 0 {
			t.Fatalf("unexpected changes to existing grants: %v", target.writes)
		}
	}
}

type referenceBinding interface {
	resource.Terraformed
	ResolveReferences(context.Context, client.Reader) error
}

func testBindingReferences(t *testing.T, reader client.Reader, mr resource.Terraformed, field string, want map[string]any) {
	t.Helper()
	for _, fields := range []string{
		`"%sRef":{"name":"target"},"serviceAccountRef":[{"name":"account"}]`,
		`"%sSelector":{"matchLabels":{"name":"target"}},"serviceAccountSelector":{"matchLabels":{"name":"account"}}`,
	} {
		binding := mr.DeepCopyObject().(referenceBinding)
		body := fmt.Sprintf(`{"spec":{"forProvider":{"role":"viewer",`+fields+`}}}`, field)
		if err := json.Unmarshal([]byte(body), binding); err != nil {
			t.Fatal(err)
		}
		if err := binding.ResolveReferences(t.Context(), reader); err != nil {
			t.Fatal(err)
		}
		got, err := binding.GetParameters()
		if err != nil {
			t.Fatal(err)
		}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("resolving %s (-want +got):\n%s", body, diff)
		}
	}
}

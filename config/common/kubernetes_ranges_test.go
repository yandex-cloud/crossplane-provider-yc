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
	"testing"

	"github.com/crossplane/upjet/v2/pkg/resource"
	"github.com/google/go-cmp/cmp"

	cluster "github.com/yandex-cloud/crossplane-provider-yc/apis/cluster/kubernetes/v1alpha1"
	namespaced "github.com/yandex-cloud/crossplane-provider-yc/apis/namespaced/kubernetes/v1alpha1"
)

func TestKubernetesClusterLateInitializeRanges(t *testing.T) {
	// Terraform reports both forms even though only one may be configured.
	const state = `{
		"cluster_ipv4_range":"10.113.0.0/16", "cluster_ipv4_ranges":["10.113.0.0/16"],
		"cluster_ipv6_range":"fd00::/64", "cluster_ipv6_ranges":["fd00::/64"]
	}`
	for name, want := range map[string]map[string]any{
		"single": {"cluster_ipv4_range": "10.113.0.0/16", "cluster_ipv6_range": "fd00::/64"},
		"list":   {"cluster_ipv4_ranges": []any{"10.113.0.0/16"}, "cluster_ipv6_ranges": []any{"fd00::/64"}},
		"unset":  {},
	} {
		t.Run(name, func(t *testing.T) {
			for _, tr := range []resource.Terraformed{&cluster.Cluster{}, &namespaced.Cluster{}} {
				if err := tr.SetParameters(want); err != nil {
					t.Fatal(err)
				}
				if _, err := tr.LateInitialize([]byte(state)); err != nil {
					t.Fatal(err)
				}
				got, err := tr.GetParameters()
				if err != nil {
					t.Fatal(err)
				}
				if diff := cmp.Diff(want, got); diff != "" {
					t.Errorf("%T: unexpected cluster parameters (-want +got):\n%s", tr, diff)
				}
			}
		})
	}
}

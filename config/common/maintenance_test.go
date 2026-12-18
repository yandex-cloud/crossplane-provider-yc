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

	cluster "github.com/yandex-cloud/crossplane-provider-yc/apis/cluster/mdb/v1alpha1"
	namespaced "github.com/yandex-cloud/crossplane-provider-yc/apis/namespaced/mdb/v1alpha1"
)

func TestMaintenanceWindowLateInitialization(t *testing.T) {
	for _, tr := range []resource.Terraformed{
		&cluster.PostgresqlCluster{}, &namespaced.PostgresqlCluster{},
		&cluster.MySQLCluster{}, &namespaced.MySQLCluster{},
		&cluster.RedisCluster{}, &namespaced.RedisCluster{},
		&cluster.KafkaCluster{}, &namespaced.KafkaCluster{},
		&cluster.MongodbCluster{}, &namespaced.MongodbCluster{},
		&cluster.ClickhouseCluster{}, &namespaced.ClickhouseCluster{},
	} {
		for _, field := range []string{"maintenance_window", "maintenance_windows"} {
			desired := map[string]any{field: []any{map[string]any{"type": "ANYTIME"}}}
			obj := tr.DeepCopyObject().(resource.Terraformed)
			if err := obj.SetParameters(desired); err != nil {
				t.Fatal(err)
			}
			// A changed schedule may be returned in the other representation.
			state := `{"maintenance_windows":[{"type":"WEEKLY"}]}`
			if field == "maintenance_windows" {
				state = `{"maintenance_window":[{"type":"WEEKLY"}]}`
			}
			if _, err := obj.LateInitialize([]byte(state)); err != nil {
				t.Fatal(err)
			}
			got, err := obj.GetParameters()
			if err != nil {
				t.Fatal(err)
			}
			if diff := cmp.Diff(desired, got); diff != "" {
				t.Errorf("%s %s (-want +got)\n%s", obj.GetTerraformResourceType(), field, diff)
			}
		}
	}
}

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
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/crossplane/crossplane-runtime/v2/pkg/fieldpath"
	"github.com/crossplane/upjet/v2/pkg/config"
	"github.com/crossplane/upjet/v2/pkg/resource"
	"github.com/crossplane/upjet/v2/pkg/terraform"
	"github.com/google/go-cmp/cmp"
	"github.com/yandex-cloud/terraform-provider-yandex/yandex"

	cluster "github.com/yandex-cloud/crossplane-provider-yc/apis/cluster/mdb/v1alpha1"
	namespaced "github.com/yandex-cloud/crossplane-provider-yc/apis/namespaced/mdb/v1alpha1"
	"github.com/yandex-cloud/crossplane-provider-yc/config/common"
)

func postgresResource(t *testing.T) *config.Resource {
	t.Helper()
	sdk, err := yandex.NewPluginSDKProvider()
	if err != nil {
		t.Fatal(err)
	}
	r := &config.Resource{TerraformResource: sdk.ResourcesMap["yandex_mdb_postgresql_cluster"], ExternalName: config.IdentifierFromProvider}
	common.ConfigurePostgreSQLCluster(r)
	return r
}

func TestPostgreSQLClientTLSModeLateInitialization(t *testing.T) {
	const state = `{"config":[{"version":"15","client_tls_mode":"CLIENT_TLS_MODE_UNSPECIFIED"}]}`
	for name, mode := range map[string]string{
		"import":  "",
		"allow":   "CLIENT_TLS_MODE_ALLOW",
		"require": "CLIENT_TLS_MODE_REQUIRE",
	} {
		t.Run(name, func(t *testing.T) {
			cfg := map[string]any{"version": "15"}
			desired := map[string]any{}
			if mode != "" {
				cfg["client_tls_mode"] = mode
				desired["config"] = []any{cfg}
			}
			want := map[string]any{"config": []any{cfg}}
			for _, tr := range []resource.Terraformed{&cluster.PostgresqlCluster{}, &namespaced.PostgresqlCluster{}} {
				if err := tr.SetParameters(desired); err != nil {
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
					t.Errorf("%T: unexpected PostgreSQL configuration (-want +got)\n%s", tr, diff)
				}
			}
		})
	}
}

func TestPoolDiscardUpgradeState(t *testing.T) {
	r := postgresResource(t)
	for _, tc := range []struct {
		legacy        bool
		current, want string
	}{
		{true, "", "true"},
		{false, "", "false"},
		{false, "true", "true"},
		{false, "unspecified", "unspecified"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			for _, tr := range []resource.Terraformed{&cluster.PostgresqlCluster{}, &namespaced.PostgresqlCluster{}} {
				raw := fmt.Sprintf(`{"status":{"atProvider":{"id":"pg-legacy","config":[{"poolerConfig":[{
					"poolDiscard":%t,"poolerPoolDiscard":%q,"poolingMode":"SESSION"
				}]}]}}}`, tc.legacy, tc.current)
				if err := json.Unmarshal([]byte(raw), tr); err != nil {
					t.Fatal(err)
				}
				dir := t.TempDir()
				fp, err := terraform.NewFileProducer(t.Context(), nil, dir, tr, terraform.Setup{}, r)
				if err != nil {
					t.Fatal(err)
				}
				if err := fp.EnsureTFState(t.Context(), "pg-legacy"); err != nil {
					t.Fatal(err)
				}
				data, err := os.ReadFile(filepath.Join(dir, "terraform.tfstate"))
				if err != nil {
					t.Fatal(err)
				}
				var state map[string]any
				if err := json.Unmarshal(data, &state); err != nil {
					t.Fatal(err)
				}
				got, err := fieldpath.Pave(state).GetValue("resources[0].instances[0].attributes.config[0].pooler_config[0]")
				if err != nil {
					t.Fatal(err)
				}
				want := map[string]any{"pooling_mode": "SESSION", "pooler_pool_discard": tc.want}
				if diff := cmp.Diff(want, got); diff != "" {
					t.Errorf("%T migrated state (-want +got)\n%s", tr, diff)
				}
			}
		})
	}
}

func TestInitPoolDiscard(t *testing.T) {
	r := postgresResource(t)
	for _, tr := range []resource.Terraformed{&cluster.PostgresqlCluster{}, &namespaced.PostgresqlCluster{}} {
		const spec = `{"spec":{
			"forProvider":{"config":[{"poolerConfig":[{"poolingMode":"SESSION"}]}]},
			"initProvider":{"config":[{"poolerConfig":[{"poolDiscard":false}]}]}
		}}`
		if err := json.Unmarshal([]byte(spec), tr); err != nil {
			t.Fatal(err)
		}
		for _, init := range r.InitializerFns {
			if err := init(nil).Initialize(t.Context(), tr); err != nil {
				t.Fatal(err)
			}
		}
		desired, err := tr.GetParameters()
		if err != nil {
			t.Fatal(err)
		}
		initial, err := tr.GetInitParameters()
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"config[0].pooler_config[0].pooler_pool_discard"}
		if got := resource.GetTerraformIgnoreChanges(desired, initial); !slices.Equal(got, want) {
			t.Errorf("%T ignore_changes = %v, want %v", tr, got, want)
		}
	}
}

func TestPoolDiscardConversion(t *testing.T) {
	r := postgresResource(t)
	for _, tc := range []struct {
		name        string
		mode        config.Mode
		input, want map[string]any
		wantErr     bool
	}{
		{name: "enabled", input: map[string]any{"pool_discard": true}, want: map[string]any{"pooler_pool_discard": "true"}},
		{name: "disabled", input: map[string]any{"pool_discard": false}, want: map[string]any{"pooler_pool_discard": "false"}},
		{name: "unspecified", input: map[string]any{"pooler_pool_discard": "unspecified"}, want: map[string]any{"pooler_pool_discard": "unspecified"}},
		{name: "omitted", input: map[string]any{}, want: map[string]any{}},
		{name: "conflict", input: map[string]any{"pool_discard": false, "pooler_pool_discard": "true"}, wantErr: true},
		{name: "observed", mode: config.FromTerraform, input: map[string]any{"pooler_pool_discard": "false"}, want: map[string]any{"pool_discard": false, "pooler_pool_discard": "false"}},
		{name: "observed default", mode: config.FromTerraform, input: map[string]any{"pooler_pool_discard": "unspecified"}, want: map[string]any{"pooler_pool_discard": "unspecified"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pooler := maps.Clone(tc.input)
			pooler["pooling_mode"] = "SESSION"
			params := map[string]any{"config": []any{map[string]any{"pooler_config": []any{pooler}}}}
			_, err := r.ApplyTFConversions(params, tc.mode)
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected conflicting values to fail")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			tc.want["pooling_mode"] = "SESSION"
			if diff := cmp.Diff(tc.want, pooler); diff != "" {
				t.Errorf("pooler configuration (-want +got)\n%s", diff)
			}
			if tc.mode == config.FromTerraform {
				if _, err := r.ApplyTFConversions(params, config.ToTerraform); err != nil {
					t.Fatal(err)
				}
				if _, ok := pooler["pool_discard"]; ok {
					t.Error("legacy field leaked into Terraform state")
				}
			}
		})
	}
}

func TestAbsentPoolerConfig(t *testing.T) {
	r := postgresResource(t)
	for _, params := range []map[string]any{
		{}, {"config": []any{}}, {"config": []any{map[string]any{"pooler_config": []any{}}}},
	} {
		if _, err := r.ApplyTFConversions(params, config.ToTerraform); err != nil {
			t.Errorf("convert %v: %v", params, err)
		}
	}
}

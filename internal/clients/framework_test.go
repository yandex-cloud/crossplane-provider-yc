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

package clients

import (
	"encoding/json"
	"testing"

	"github.com/crossplane/upjet/v2/pkg/terraform"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

	"github.com/yandex-cloud/crossplane-provider-yc/config/common"
)

// Exercise the actual protocol used by Upjet without making cloud requests.
func checkFrameworkSetup(t *testing.T, setup terraform.Setup) {
	t.Helper()
	ctx := t.Context()
	server := providerserver.NewProtocol6(setup.FrameworkProvider)()
	schemas, err := server.GetProviderSchema(ctx, &tfprotov6.GetProviderSchemaRequest{})
	if err != nil {
		t.Fatal(err)
	}
	checkDiagnostics(t, schemas.Diagnostics)
	for name := range setup.Configuration {
		if _, ok := schemas.Provider.ValueType().(tftypes.Object).AttributeTypes[name]; !ok {
			t.Errorf("missing provider attribute %q", name)
		}
	}
	raw, err := json.Marshal(setup.Configuration)
	if err != nil {
		t.Fatal(err)
	}
	configured, err := server.ConfigureProvider(ctx, &tfprotov6.ConfigureProviderRequest{
		Config: &tfprotov6.DynamicValue{JSON: raw},
	})
	if err != nil {
		t.Fatal(err)
	}
	checkDiagnostics(t, configured.Diagnostics)
	for _, scope := range []string{"cloud", "folder"} {
		resource := "yandex_resourcemanager_" + scope + "_iam_member"
		for _, expression := range []string{"", "true"} {
			id := "target,viewer,serviceAccount:sa"
			if expression != "" {
				id += "," + expression
			}
			imported, err := server.ImportResourceState(ctx, &tfprotov6.ImportResourceStateRequest{
				TypeName: resource, ID: id,
			})
			if err != nil {
				t.Fatal(err)
			}
			checkDiagnostics(t, imported.Diagnostics)
			if len(imported.ImportedResources) != 1 {
				t.Fatalf("import of %s returned %d resources", resource, len(imported.ImportedResources))
			}
			state, err := imported.ImportedResources[0].State.Unmarshal(schemas.ResourceSchemas[resource].ValueType())
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]tftypes.Value
			if err := state.As(&fields); err != nil {
				t.Fatal(err)
			}
			var providerID string
			if err := fields["id"].As(&providerID); err != nil {
				t.Fatal(err)
			}
			key := scope + "_id"
			name, err := common.IAMExternalName(key, "role", "member").GetExternalNameFn(map[string]any{
				key: "target", "role": "viewer", "member": "serviceAccount:sa", "cel_expression": expression,
			})
			if err != nil || name != providerID {
				t.Errorf("%s external name = %q, %v, provider returned %q", resource, name, err, providerID)
			}
		}
	}
}

func checkDiagnostics(t *testing.T, diagnostics []*tfprotov6.Diagnostic) {
	t.Helper()
	for _, d := range diagnostics {
		if d.Severity == tfprotov6.DiagnosticSeverityError {
			t.Fatalf("%s: %s", d.Summary, d.Detail)
		}
	}
}

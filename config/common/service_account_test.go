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
	"strings"
	"testing"

	ujconfig "github.com/crossplane/upjet/v2/pkg/config"
	"github.com/google/go-cmp/cmp"

	"github.com/yandex-cloud/crossplane-provider-yc/config"
)

func TestIAMServiceAccountReferences(t *testing.T) {
	const module = "github.com/yandex-cloud/crossplane-provider-yc/"
	for scope, p := range map[string]*ujconfig.Provider{
		"cluster":    config.GetProvider(),
		"namespaced": config.GetProviderNamespaced(),
	} {
		for name, resource := range p.Resources {
			var field string
			switch {
			case strings.HasSuffix(name, "_iam_binding"):
				field = "members"
			case strings.HasSuffix(name, "_iam_member"):
				field = "member"
			default:
				continue
			}
			want := ujconfig.Reference{
				Type:              module + "apis/" + scope + "/iam/v1alpha1.ServiceAccount",
				Extractor:         module + "config/" + scope + "/iam.ServiceAccountRefValue()",
				RefFieldName:      "ServiceAccountRef",
				SelectorFieldName: "ServiceAccountSelector",
			}
			if resource.ShortGroup == "iam" {
				want.Type = "ServiceAccount"
			}
			if name == "yandex_resourcemanager_folder_iam_binding" {
				want.RefFieldName = "ServiceAccountsRef"
				want.SelectorFieldName = "ServiceAccountsSelector"
			}
			if diff := cmp.Diff(want, resource.References[field]); diff != "" {
				t.Errorf("%s %s.%s (-want +got):\n%s", scope, name, field, diff)
			}
		}
	}
}

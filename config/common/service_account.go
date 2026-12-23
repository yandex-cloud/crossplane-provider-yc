/*
Copyright 2022 YANDEX LLC
This is modified version of the software, made by the Crossplane Authors
and available at: https://github.com/crossplane-contrib/provider-jet-template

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

package common

import (
	"encoding/json"
	"fmt"

	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/reference"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	"github.com/crossplane/upjet/v2/pkg/config"
)

const (
	// ServiceAccountRefValueFn is the name of resolver.
	ServiceAccountRefValueFn = "ServiceAccountRefValue()"
	// ServiceAccountType is the generated ServiceAccount API type name.
	ServiceAccountType = "ServiceAccount"
	// ServiceAccountRefFieldName is the generated ServiceAccount reference field name.
	ServiceAccountRefFieldName = "ServiceAccountRef"
	// ServiceAccountSelectorFieldName is the generated ServiceAccount selector field name.
	ServiceAccountSelectorFieldName = "ServiceAccountSelector"
)

// ServiceAccountReference builds an IAM member reference for the given API scope.
func ServiceAccountReference(apiPath, configPath string) config.Reference {
	return config.Reference{
		Type:              apiPath + "." + ServiceAccountType,
		Extractor:         configPath + "." + ServiceAccountRefValueFn,
		RefFieldName:      ServiceAccountRefFieldName,
		SelectorFieldName: ServiceAccountSelectorFieldName,
	}
}

// ServiceAccountRefValue extracts the IAM member string from a resolved service account.
func ServiceAccountRefValue() reference.ExtractValueFn {
	return func(mg resource.Managed) string {
		if externalName := meta.GetExternalName(mg); externalName != "" {
			return fmt.Sprintf("serviceAccount:%s", externalName)
		}
		return ""
	}
}

func configureServiceAccounts(p *config.Provider, member config.Reference) {
	account := config.Reference{Type: ServiceAccountType}
	p.AddResourceConfigurator("yandex_iam_service_account_key", func(r *config.Resource) {
		r.References["service_account_id"] = account
		r.Sensitive.AdditionalConnectionDetailsFn = func(attr map[string]interface{}) (map[string][]byte, error) {
			bb, err := serviceAccountKey(attr)
			return map[string][]byte{
				"service_account_key": bb,
			}, err
		}
	})
	p.AddResourceConfigurator("yandex_iam_service_account_static_access_key", func(r *config.Resource) {
		r.References["service_account_id"] = account
		r.Sensitive.AdditionalConnectionDetailsFn = serviceAccountStaticKey
	})
	p.AddResourceConfigurator("yandex_iam_service_account_iam_policy", func(r *config.Resource) {
		r.References["service_account_id"] = account
	})
	p.AddResourceConfigurator("yandex_iam_service_account_api_key", func(r *config.Resource) {
		r.References["service_account_id"] = account
	})
	p.AddResourceConfigurator("yandex_iam_service_account_iam_binding", func(r *config.Resource) {
		r.ExternalName = IAMExternalName("service_account_id", "role")
		r.References["service_account_id"] = account
		r.References["members"] = member
	})
	p.AddResourceConfigurator("yandex_iam_service_account_iam_member", func(r *config.Resource) {
		r.ExternalName = IAMExternalName("service_account_id", "role", "member")
		r.References["service_account_id"] = account
		r.References["member"] = member
	})
}

func serviceAccountKey(attr map[string]interface{}) ([]byte, error) {
	required := []string{
		"id",
		"service_account_id",
		"created_at",
		"key_algorithm",
		"public_key",
		"private_key",
	}

	for _, field := range required {
		if _, ok := attr[field]; !ok {
			return nil, fmt.Errorf("required field %s is missing", field)
		}
	}

	// private_key is nil when returned for existing serviceAccountKey
	privateKey, ok := attr["private_key"].(string)
	if !ok {
		privateKey = ""
	}

	result := map[string]string{
		"id":                 attr["id"].(string),
		"service_account_id": attr["service_account_id"].(string),
		"created_at":         attr["created_at"].(string),
		"key_algorithm":      attr["key_algorithm"].(string),
		"public_key":         attr["public_key"].(string),
		"private_key":        privateKey,
	}
	encoded, err := json.Marshal(result)
	return encoded, err
}

func serviceAccountStaticKey(attr map[string]interface{}) (map[string][]byte, error) {
	if _, ok := attr["access_key"]; !ok {
		return nil, nil
	}
	if _, ok := attr["id"]; !ok {
		return nil, nil
	}
	return map[string][]byte{
		"attribute.access_key": []byte(attr["access_key"].(string)),
		"attribute.id":         []byte(attr["id"].(string)),
	}, nil
}

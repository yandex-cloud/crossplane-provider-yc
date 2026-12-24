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

package common

import (
	"context"
	"reflect"
	"strings"
	"testing"
)

func TestIAMExternalName(t *testing.T) {
	tests := map[string]struct {
		state   map[string]any
		fields  []string
		want    string
		wantErr string
	}{
		"provider ID is preferred": {
			state:  map[string]any{"id": "provider/resource/id", "cel_expression": "true"},
			fields: []string{"resource_id", "role"},
			want:   "provider/resource/id",
		},
		"binding ID is reconstructed": {
			state: map[string]any{
				"resource_id": "resource-id",
				"role":        "viewer",
			},
			fields: []string{"resource_id", "role"},
			want:   "resource-id/viewer",
		},
		"member ID is reconstructed": {
			state: map[string]any{
				"resource_id": "resource-id",
				"role":        "viewer",
				"member":      "serviceAccount:service-account-id",
			},
			fields: []string{"resource_id", "role", "member"},
			want:   "resource-id/viewer/serviceAccount:service-account-id",
		},
		"conditional membership includes the expression hash": {
			state: map[string]any{
				"folder_id":      "folder-id",
				"role":           "viewer",
				"member":         "serviceAccount:sa",
				"cel_expression": "true",
			},
			fields: []string{"folder_id", "role", "member"},
			want:   "folder-id/viewer/serviceAccount:sa/&b5bea41b6c623f7c",
		},
		"missing field is rejected": {
			state: map[string]any{
				"resource_id": "resource-id",
			},
			fields:  []string{"resource_id", "role"},
			wantErr: `field "role" is missing or empty`,
		},
		"non-string field is rejected": {
			state: map[string]any{
				"resource_id": "resource-id",
				"role":        42,
			},
			fields:  []string{"resource_id", "role"},
			wantErr: `field "role" is missing or empty`,
		},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			externalName := IAMExternalName(test.fields...)
			got, err := externalName.GetExternalNameFn(test.state)
			if test.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantErr) {
					t.Fatalf("GetExternalNameFn() error = %v, want an error containing %q", err, test.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("GetExternalNameFn() unexpected error: %v", err)
			}
			if got != test.want {
				t.Errorf("GetExternalNameFn() = %q, want %q", got, test.want)
			}
			if !reflect.DeepEqual(externalName.IdentifierFields, test.fields) {
				t.Errorf("IdentifierFields = %v, want %v", externalName.IdentifierFields, test.fields)
			}

			id, err := externalName.GetIDFn(context.Background(), got, nil, nil)
			if err != nil {
				t.Fatalf("GetIDFn() unexpected error: %v", err)
			}
			if id != got {
				t.Errorf("GetIDFn() = %q, want %q", id, got)
			}
		})
	}
}

func TestIAMGrantExternalName(t *testing.T) {
	for _, tc := range []struct {
		fields []string
		key    string
		id     string
	}{
		{[]string{"cluster_id", "role"}, "cluster,viewer", "cluster/viewer"},
		{[]string{"cluster_id", "role", "member"}, "cluster,viewer,system:group:organization:org:users", "cluster/viewer/system:group:organization:org:users"},
	} {
		t.Run(tc.key, func(t *testing.T) {
			name := iamGrantExternalName(tc.fields...)
			params := make(map[string]any)
			for i, value := range strings.Split(tc.key, ",") {
				params[tc.fields[i]] = value
			}
			for _, external := range []string{tc.key, tc.id} {
				if got, err := name.GetIDFn(t.Context(), external, params, nil); err != nil || got != tc.id {
					t.Errorf("state ID for %q = %q, %v", external, got, err)
				}
				if got, err := name.GetImportIDFn(t.Context(), external, params, nil); err != nil || got != tc.key {
					t.Errorf("import key for %q = %q, %v", external, got, err)
				}
			}
			for _, field := range tc.fields {
				value := params[field]
				for _, bad := range []string{"", "serviceAccount:other"} {
					params[field] = bad
					if _, err := name.GetIDFn(t.Context(), tc.key, params, nil); err == nil {
						t.Errorf("accepted import with %s = %q", field, bad)
					}
				}
				params[field] = value
			}
		})
	}
}

func TestIAMGrantInvalidMember(t *testing.T) {
	name := iamGrantExternalName("cluster_id", "role", "member")
	for _, member := range []string{"missing-type", ":id", "serviceAccount:", "userAccount:one,userAccount:two"} {
		params := map[string]any{"cluster_id": "cluster", "role": "viewer", "member": member}
		if _, err := name.GetIDFn(t.Context(), "cluster,viewer,"+member, params, nil); err == nil {
			t.Errorf("accepted malformed IAM member %q", member)
		}
	}
}

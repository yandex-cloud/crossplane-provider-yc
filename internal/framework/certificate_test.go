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

package framework

import (
	"testing"

	"github.com/yandex-cloud/go-genproto/yandex/cloud/access"
	"google.golang.org/protobuf/proto"
)

func TestCertificateRoleDelta(t *testing.T) {
	keep := &access.AccessBinding{RoleId: "viewer", Subject: &access.Subject{Type: "serviceAccount", Id: "keep"}}
	remove := &access.AccessBinding{RoleId: "viewer", Subject: &access.Subject{Type: "serviceAccount", Id: "remove"}}
	other := &access.AccessBinding{RoleId: "auditor", Subject: keep.GetSubject()}
	add := &access.AccessBinding{RoleId: "viewer", Subject: &access.Subject{Type: "system", Id: "group:organization:org:users"}}
	current := []*access.AccessBinding{keep, remove, other}

	delta, err := certificateRoleDelta("viewer", []string{"serviceAccount:keep", "system:group:organization:org:users"}, current)
	if err != nil {
		t.Fatal(err)
	}
	if len(delta.Deltas) != 2 || delta.Deltas[0].GetAction() != access.AccessBindingAction_REMOVE ||
		!proto.Equal(delta.Deltas[0].GetAccessBinding(), remove) || delta.Deltas[1].GetAction() != access.AccessBindingAction_ADD ||
		!proto.Equal(delta.Deltas[1].GetAccessBinding(), add) {
		t.Fatalf("unexpected role update: %v", delta.Deltas)
	}

	same, err := certificateRoleDelta("viewer", []string{"serviceAccount:remove", "serviceAccount:keep"}, current)
	if err != nil || len(same.Deltas) != 0 {
		t.Fatalf("a repeated reconcile changed grants: %v, %v", same, err)
	}
	deleted, err := certificateRoleDelta("viewer", nil, current)
	if err != nil || len(deleted.Deltas) != 2 {
		t.Fatalf("expected two revocations: %v, %v", deleted, err)
	}
	for _, change := range deleted.Deltas {
		if change.GetAction() != access.AccessBindingAction_REMOVE || change.GetAccessBinding().GetRoleId() != "viewer" {
			t.Fatalf("unexpected change on deletion: %v", change)
		}
	}
	if _, err := certificateRoleDelta("viewer", []string{"malformed"}, current); err == nil {
		t.Fatal("accepted malformed member")
	}
}

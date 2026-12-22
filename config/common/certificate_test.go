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
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/crossplane/crossplane-runtime/v2/pkg/logging"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	xpresource "github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	ujconfig "github.com/crossplane/upjet/v2/pkg/config"
	"github.com/crossplane/upjet/v2/pkg/controller"
	"github.com/crossplane/upjet/v2/pkg/resource"
	"github.com/crossplane/upjet/v2/pkg/terraform"
	"github.com/yandex-cloud/go-genproto/yandex/cloud/access"
	cm "github.com/yandex-cloud/go-genproto/yandex/cloud/certificatemanager/v1"
	ycsdk "github.com/yandex-cloud/go-sdk/v2"
	"github.com/yandex-cloud/go-sdk/v2/credentials"
	"github.com/yandex-cloud/go-sdk/v2/pkg/endpoints"
	"github.com/yandex-cloud/go-sdk/v2/pkg/options"
	"github.com/yandex-cloud/terraform-provider-yandex/yandex/providerconfig"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	certutil "k8s.io/client-go/util/cert"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	cluster "github.com/yandex-cloud/crossplane-provider-yc/apis/cluster/cm/v1alpha1"
	namespaced "github.com/yandex-cloud/crossplane-provider-yc/apis/namespaced/cm/v1alpha1"
	"github.com/yandex-cloud/crossplane-provider-yc/config"
	"github.com/yandex-cloud/crossplane-provider-yc/internal/framework"
)

func TestCertificateBindingID(t *testing.T) {
	params := map[string]any{"certificate_id": "cert", "role": "viewer"}
	for _, p := range []*ujconfig.Provider{config.GetProvider(), config.GetProviderNamespaced()} {
		name := p.Resources["yandex_cm_certificate_iam_binding"].ExternalName
		for _, external := range []string{"cert,viewer", "cert/viewer"} {
			if id, err := name.GetIDFn(t.Context(), external, params, nil); err != nil || id != "cert/viewer" {
				t.Errorf("state ID for %q = %q, %v", external, id, err)
			}
			if id, err := name.GetImportIDFn(t.Context(), external, params, nil); err != nil || id != "cert,viewer" {
				t.Errorf("import ID for %q = %q, %v", external, id, err)
			}
		}
		for _, external := range []string{"cert", "cert,", ",viewer", "cert,viewer,admin", "other/viewer", "cert/admin"} {
			if _, err := name.GetIDFn(t.Context(), external, params, nil); err == nil {
				t.Errorf("accepted invalid or mismatched binding %q", external)
			}
		}
	}
}

func TestCertificateBindingDrift(t *testing.T) {
	grants := &access.ListAccessBindingsResponse{AccessBindings: []*access.AccessBinding{
		{RoleId: "viewer", Subject: &access.Subject{Type: "serviceAccount", Id: "desired"}},
		{RoleId: "auditor", Subject: &access.Subject{Type: "serviceAccount", Id: "unrelated"}},
	}}
	mr := &cluster.CertificateIAMBinding{}
	meta.SetExternalName(mr, "cert,viewer")
	mr.SetManagementPolicies([]xpv2.ManagementAction{xpv2.ManagementActionAll})
	if err := mr.SetParameters(map[string]any{
		"certificate_id": "cert", "role": "viewer", "members": []any{"serviceAccount:desired"},
	}); err != nil {
		t.Fatal(err)
	}
	log := logging.NewNopLogger()
	cfg := config.GetProvider().Resources["yandex_cm_certificate_iam_binding"]
	setup := certificateSetup(t, grants)
	connector := controller.NewTerraformPluginFrameworkConnector(nil, setup, cfg,
		controller.NewOperationStore(log), controller.WithTerraformPluginFrameworkLogger(log))
	for _, drift := range []bool{false, true} {
		if drift {
			grants.AccessBindings = append(grants.AccessBindings, &access.AccessBinding{
				RoleId: "viewer", Subject: &access.Subject{Type: "serviceAccount", Id: "extra"},
			})
		}
		external, err := connector.Connect(t.Context(), mr)
		if err != nil {
			t.Fatal(err)
		}
		obs, err := external.Observe(t.Context(), mr)
		if err != nil {
			t.Fatal(err)
		}
		if !obs.ResourceExists || obs.ResourceUpToDate == drift || mr.GetID() != "cert/viewer" {
			t.Fatalf("drift %v, up to date %v, id %q", drift, obs.ResourceUpToDate, mr.GetID())
		}
		if drift {
			// A second caller corrected the drift after planning. Apply must
			// compare the new policy to the plan, not to the previous state.
			grants.AccessBindings = grants.GetAccessBindings()[:2]
			if _, err := external.Update(t.Context(), mr); err != nil {
				t.Fatal(err)
			}
		}
	}

	// Repeat for creation. The Framework sends a null response state here.
	initial := grants.GetAccessBindings()
	grants.AccessBindings = initial[1:]
	external, err := connector.Connect(t.Context(), mr)
	if err != nil {
		t.Fatal(err)
	}
	if obs, err := external.Observe(t.Context(), mr); err != nil || obs.ResourceExists {
		t.Fatalf("expected the role to be absent: %+v, %v", obs, err)
	}
	grants.AccessBindings = initial
	if _, err := external.Create(t.Context(), mr); err != nil || mr.GetID() != "cert/viewer" {
		t.Fatalf("create from plan returned ID %q, error %v", mr.GetID(), err)
	}
}

// Exercise the actual Terraform reader. The API returns both DNS records and
// changes their values on renewal without changing the certificate ID.
func TestCertificateImport(t *testing.T) {
	cert := &cm.Certificate{
		Id: "cert", Name: "test", FolderId: "folder", Type: cm.CertificateType_MANAGED,
		Status: cm.Certificate_VALIDATING, Domains: []string{"example.org"},
	}
	for _, kind := range []string{"CNAME", "TXT"} {
		cert.Challenges = append(cert.Challenges, &cm.Challenge{
			Type: cm.ChallengeType_DNS, Domain: "example.org",
			Challenge: &cm.Challenge_DnsChallenge{DnsChallenge: &cm.Challenge_DnsRecord{
				Name: "_acme-challenge.example.org.", Type: kind, Value: "initial",
			}},
		})
	}
	setup := certificateSetup(t, cert)
	for _, tc := range []struct {
		mr resource.Terraformed
		p  *ujconfig.Provider
	}{
		{&cluster.Certificate{}, config.GetProvider()},
		{&namespaced.Certificate{}, config.GetProviderNamespaced()},
	} {
		mr := tc.mr
		meta.SetExternalName(mr, "cert")
		mr.SetManagementPolicies([]xpv2.ManagementAction{xpv2.ManagementActionAll})
		if err := mr.SetParameters(map[string]any{
			"name": "test", "folder_id": "folder", "domains": []any{"example.org"},
			"managed": []any{map[string]any{"challenge_type": "DNS_TXT"}},
		}); err != nil {
			t.Fatal(err)
		}
		log := logging.NewNopLogger()
		connector := controller.NewTerraformPluginSDKConnector(nil, setup, tc.p.Resources["yandex_cm_certificate"], controller.NewOperationStore(log),
			controller.WithTerraformPluginSDKLogger(log), controller.WithTerraformPluginSDKManagementPolicies(true))
		for _, value := range []string{"initial", "renewed", "renewed"} {
			cert.Challenges[1].GetDnsChallenge().Value = value
			external, err := connector.Connect(t.Context(), mr)
			if err != nil {
				t.Fatal(err)
			}
			obs, err := external.Observe(t.Context(), mr)
			if err != nil {
				t.Fatal(err)
			}
			if !obs.ResourceExists || !obs.ResourceUpToDate || mr.GetID() != "cert" {
				t.Fatalf("%T unexpected observation: %+v", mr, obs)
			}
			state, err := mr.GetObservation()
			if err != nil {
				t.Fatal(err)
			}
			checks := state["challenges"].([]any)
			if len(checks) != 1 || checks[0].(map[string]any)["dns_type"] != "TXT" || checks[0].(map[string]any)["dns_value"] != value {
				t.Fatalf("%T expected one TXT challenge with value %q, got %v", mr, value, checks)
			}
		}
		if err := mr.SetParameters(map[string]any{
			"managed": []any{map[string]any{"challenge_type": "HTTP"}},
		}); err != nil {
			t.Fatal(err)
		}
		external, err := connector.Connect(t.Context(), mr)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := external.Observe(t.Context(), mr); err != nil {
			t.Fatal(err)
		}
		if _, err := external.Update(t.Context(), mr); err == nil || !strings.Contains(err.Error(), "requires a new certificate") {
			t.Fatalf("%T unexpected DNS to HTTP update result: %v", mr, err)
		}
		if err := mr.SetParameters(map[string]any{"managed": nil}); err != nil {
			t.Fatal(err)
		}
		external, err = connector.Connect(t.Context(), mr)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := external.Observe(t.Context(), mr); err != nil {
			t.Fatal(err)
		}
		if _, err := external.Update(t.Context(), mr); err == nil || !strings.Contains(err.Error(), "cannot remove managed") {
			t.Fatalf("%T unexpected validation removal result: %v", mr, err)
		}
	}
}

func TestCertificateImportIdentity(t *testing.T) {
	for _, scope := range []struct {
		name string
		mr   resource.Terraformed
		p    *ujconfig.Provider
	}{{"cluster", &cluster.Certificate{}, config.GetProvider()}, {"namespaced", &namespaced.Certificate{}, config.GetProviderNamespaced()}} {
		for _, tc := range []struct {
			name    string
			actual  cm.CertificateType
			domains []any
			wantErr string
		}{
			{"different domain", cm.CertificateType_MANAGED, []any{"example.org", "other.org"}, "domains"},
			{"missing wildcard", cm.CertificateType_MANAGED, []any{"example.org"}, "domains"},
			{"same domains", cm.CertificateType_MANAGED, []any{"*.EXAMPLE.org", "example.org."}, ""},
			{"different folder", cm.CertificateType_MANAGED, []any{"example.org", "*.example.org"}, "folderId"},
			{"want managed", cm.CertificateType_IMPORTED, []any{"example.org"}, "type"},
			{"want self-managed", cm.CertificateType_MANAGED, nil, "type"},
		} {
			t.Run(scope.name+"/"+tc.name, func(t *testing.T) {
				cert := &cm.Certificate{
					Id: "cert", Name: "test", FolderId: "folder", Type: tc.actual,
					Status: cm.Certificate_ISSUED, Domains: []string{"example.org", "*.example.org"},
				}
				mr := scope.mr.DeepCopyObject().(resource.Terraformed)
				meta.SetExternalName(mr, "cert")
				mr.SetManagementPolicies([]xpv2.ManagementAction{xpv2.ManagementActionAll})
				params := map[string]any{"name": "test", "folder_id": "folder"}
				if tc.wantErr == "folderId" {
					params["folder_id"] = "other"
				}
				if tc.domains != nil {
					params["domains"] = tc.domains
					params["managed"] = []any{map[string]any{"challenge_type": "DNS_TXT"}}
				} else {
					params["self_managed"] = []any{map[string]any{"certificate": "chain"}}
				}
				if err := mr.SetParameters(params); err != nil {
					t.Fatal(err)
				}
				log := logging.NewNopLogger()
				connector := controller.NewTerraformPluginSDKConnector(nil, certificateSetup(t, cert), scope.p.Resources["yandex_cm_certificate"],
					controller.NewOperationStore(log), controller.WithTerraformPluginSDKLogger(log), controller.WithTerraformPluginSDKManagementPolicies(true))
				for i := range 3 {
					if i == 2 {
						now := metav1.Now()
						mr.SetDeletionTimestamp(&now)
					}
					external, err := connector.Connect(t.Context(), mr)
					if err != nil {
						t.Fatal(err)
					}
					obs, err := external.Observe(t.Context(), mr)
					if err != nil || !obs.ResourceExists || obs.ResourceUpToDate != (tc.wantErr == "") {
						t.Fatalf("unexpected observation: %+v, %v", obs, err)
					}
					if mr.GetDeletionTimestamp() != nil {
						// A replacement diff would unexpectedly call Create after Delete.
						if _, err := external.Delete(t.Context(), mr); err != nil {
							t.Fatalf("delete with pending diff: %v", err)
						}
					} else if tc.wantErr != "" {
						if _, err := external.Update(t.Context(), mr); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
							t.Fatalf("expected %q error, got %v", tc.wantErr, err)
						}
					}
				}
			})
		}
	}
}

func TestCertificateImportIncompatibleChallenge(t *testing.T) {
	for _, state := range []cm.Certificate_Status{cm.Certificate_VALIDATING, cm.Certificate_ISSUED, cm.Certificate_RENEWING, cm.Certificate_RENEWAL_FAILED} {
		t.Run(state.String(), func(t *testing.T) { testIncompatibleChallenge(t, state) })
	}
}

func testIncompatibleChallenge(t *testing.T, state cm.Certificate_Status) {
	t.Helper()
	cert := &cm.Certificate{
		Id: "cert", Name: "test", FolderId: "folder", Type: cm.CertificateType_MANAGED,
		Status: state, Domains: []string{"example.org"},
		Challenges: []*cm.Challenge{{Type: cm.ChallengeType_DNS, Domain: "example.org",
			Challenge: &cm.Challenge_DnsChallenge{DnsChallenge: &cm.Challenge_DnsRecord{Type: "CNAME", Value: "target"}}}},
	}
	mr := &cluster.Certificate{}
	meta.SetExternalName(mr, "cert")
	mr.SetManagementPolicies([]xpv2.ManagementAction{xpv2.ManagementActionAll})
	if err := mr.SetParameters(map[string]any{
		"name": "test", "folder_id": "folder", "domains": []any{"example.org"},
		"managed": []any{map[string]any{"challenge_type": "HTTP"}},
	}); err != nil {
		t.Fatal(err)
	}
	log := logging.NewNopLogger()
	connector := controller.NewTerraformPluginSDKConnector(nil, certificateSetup(t, cert), config.GetProvider().Resources["yandex_cm_certificate"],
		controller.NewOperationStore(log), controller.WithTerraformPluginSDKLogger(log), controller.WithTerraformPluginSDKManagementPolicies(true))
	external, err := connector.Connect(t.Context(), mr)
	if err != nil {
		t.Fatal(err)
	}
	obs, err := external.Observe(t.Context(), mr)
	if err != nil || !obs.ResourceExists || obs.ResourceUpToDate {
		t.Fatalf("mismatched import: %+v, %v", obs, err)
	}
	if _, err := external.Update(t.Context(), mr); err == nil || !strings.Contains(err.Error(), "requires a new certificate") {
		t.Fatalf("unexpected import update result: %v", err)
	}
}

func TestInvalidCertificateDeletionProtection(t *testing.T) {
	for _, scope := range []struct {
		mr resource.Terraformed
		p  *ujconfig.Provider
	}{{&cluster.Certificate{}, config.GetProvider()}, {&namespaced.Certificate{}, config.GetProviderNamespaced()}} {
		cert := &cm.Certificate{
			Id: "cert", Name: "test", FolderId: "folder", Type: cm.CertificateType_MANAGED,
			Status: cm.Certificate_INVALID, Domains: []string{"example.org"},
		}
		mr := scope.mr
		meta.SetExternalName(mr, "cert")
		mr.SetManagementPolicies([]xpv2.ManagementAction{xpv2.ManagementActionAll})
		if err := mr.SetParameters(map[string]any{
			"name": "test", "folder_id": "folder", "domains": []any{"example.org"},
			"managed": []any{map[string]any{"challenge_type": "DNS_TXT"}}, "deletion_protection": false,
		}); err != nil {
			t.Fatal(err)
		}
		log := logging.NewNopLogger()
		connector := controller.NewTerraformPluginSDKConnector(nil, certificateSetup(t, cert), scope.p.Resources["yandex_cm_certificate"],
			controller.NewOperationStore(log), controller.WithTerraformPluginSDKLogger(log), controller.WithTerraformPluginSDKManagementPolicies(true))
		for _, protected := range []bool{true, false} {
			cert.DeletionProtection = protected
			external, err := connector.Connect(t.Context(), mr)
			if err != nil {
				t.Fatal(err)
			}
			obs, err := external.Observe(t.Context(), mr)
			if err != nil || !obs.ResourceExists || obs.ResourceUpToDate == protected {
				t.Errorf("%T deletion protection %t: %+v, %v", mr, protected, obs, err)
			}
			state, err := mr.GetObservation()
			if err != nil || state["deletion_protection"] != protected {
				t.Errorf("%T observed deletion protection %v, want %t: %v", mr, state["deletion_protection"], protected, err)
			}
		}
	}
}

func TestCertificateReadFailure(t *testing.T) {
	for _, tc := range []struct {
		name            string
		err             error
		exists, wantErr bool
	}{
		{"missing", status.Error(codes.NotFound, "gone"), false, false},
		{"invalid", nil, true, false},
		{"denied", status.Error(codes.PermissionDenied, "denied"), false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mr := &cluster.Certificate{}
			meta.SetExternalName(mr, "cert")
			mr.SetManagementPolicies([]xpv2.ManagementAction{xpv2.ManagementActionAll})
			mr.Spec.ForProvider.Name = new("test")
			now := metav1.Now()
			mr.SetDeletionTimestamp(&now)
			setup := certificateSetupResult(t, &cm.Certificate{Id: "cert", Status: cm.Certificate_INVALID}, tc.err)
			log := logging.NewNopLogger()
			connector := controller.NewTerraformPluginSDKConnector(nil, setup, config.GetProvider().Resources["yandex_cm_certificate"],
				controller.NewOperationStore(log), controller.WithTerraformPluginSDKLogger(log))
			external, err := connector.Connect(t.Context(), mr)
			if err != nil {
				t.Fatal(err)
			}
			obs, err := external.Observe(t.Context(), mr)
			if (err != nil) != tc.wantErr || obs.ResourceExists != tc.exists {
				t.Fatalf("exists %t, error %v", obs.ResourceExists, err)
			}
			if tc.exists && (mr.Status.AtProvider.Status == nil || *mr.Status.AtProvider.Status != "INVALID") {
				t.Errorf("missing INVALID status: %v", mr.Status.AtProvider.Status)
			}
		})
	}
}

func TestSelfManagedCertificateImport(t *testing.T) {
	chain, key, err := certutil.GenerateSelfSignedCertKey("test.invalid", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	pair, err := tls.X509KeyPair(chain, key)
	if err != nil {
		t.Fatal(err)
	}
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "tls", Namespace: "test"},
		Data:       map[string][]byte{"tls.key": key},
	}
	kube := fake.NewClientBuilder().WithObjects(secret).Build()
	cl := &cluster.Certificate{}
	cl.Spec.ForProvider.SelfManaged = []cluster.SelfManagedParameters{{
		Certificate:         new(string(chain)),
		PrivateKeySecretRef: &xpv2.SecretKeySelector{SecretReference: xpv2.SecretReference{Name: "tls", Namespace: "test"}, Key: "tls.key"},
	}}
	ns := &namespaced.Certificate{}
	ns.Namespace = "test"
	ns.Spec.ForProvider.SelfManaged = []namespaced.SelfManagedParameters{{
		Certificate:         new(string(chain)),
		PrivateKeySecretRef: &xpv2.LocalSecretKeySelector{LocalSecretReference: xpv2.LocalSecretReference{Name: "tls"}, Key: "tls.key"},
	}}
	for _, tc := range []struct {
		mr resource.Terraformed
		p  *ujconfig.Provider
	}{{cl, config.GetProvider()}, {ns, config.GetProviderNamespaced()}} {
		for _, variant := range []string{"match", "serial", "expiry"} {
			mr := tc.mr.DeepCopyObject().(resource.Terraformed)
			meta.SetExternalName(mr, "cert")
			mr.SetManagementPolicies([]xpv2.ManagementAction{xpv2.ManagementActionAll})
			if err := mr.SetParameters(map[string]any{"name": "test", "folder_id": "folder"}); err != nil {
				t.Fatal(err)
			}
			cert := &cm.Certificate{
				Id: "cert", Name: "test", FolderId: "folder", Type: cm.CertificateType_IMPORTED,
				Serial: pair.Leaf.SerialNumber.Text(16), Issuer: pair.Leaf.Issuer.String(), Status: cm.Certificate_ISSUED,
				Subject: pair.Leaf.Subject.String(), NotBefore: timestamppb.New(pair.Leaf.NotBefore), NotAfter: timestamppb.New(pair.Leaf.NotAfter),
			}
			switch variant {
			case "serial":
				cert.Serial = "1234"
			case "expiry":
				cert.NotAfter = timestamppb.New(pair.Leaf.NotAfter.Add(time.Hour))
			}
			setup := certificateSetup(t, cert)
			log := logging.NewNopLogger()
			connector := controller.NewTerraformPluginSDKConnector(kube, setup, tc.p.Resources["yandex_cm_certificate"], controller.NewOperationStore(log),
				controller.WithTerraformPluginSDKLogger(log), controller.WithTerraformPluginSDKManagementPolicies(true))
			external, err := connector.Connect(t.Context(), mr)
			if err != nil {
				t.Fatal(err)
			}
			obs, err := external.Observe(t.Context(), mr)
			if err != nil {
				t.Fatal(err)
			}
			if !obs.ResourceExists || obs.ResourceUpToDate != (variant == "match") {
				t.Errorf("%T %s, up to date = %v", mr, variant, obs.ResourceUpToDate)
			}
			raw, err := json.Marshal(mr)
			if err != nil || strings.Contains(string(raw), "PRIVATE KEY") {
				t.Fatalf("%T failed to keep private key out of the resource: %v", mr, err)
			}
			if obs.ResourceUpToDate {
				cert.NotAfter = timestamppb.New(pair.Leaf.NotAfter.Add(time.Hour))
				obs, err := external.Observe(t.Context(), mr)
				if err != nil || !obs.ResourceExists || obs.ResourceUpToDate {
					t.Fatalf("%T missed external rotation: %+v, %v", mr, obs, err)
				}
			}
		}
	}
}

func certificateSetup(t *testing.T, response proto.Message) terraform.SetupFn {
	t.Helper()
	return certificateSetupResult(t, response, nil)
}

func certificateSetupResult(t *testing.T, response proto.Message, responseErr error) terraform.SetupFn {
	t.Helper()
	sdk, err := ycsdk.Build(t.Context(),
		options.WithCredentials(&credentials.NoCredentials{}),
		options.WithEndpointsResolver(endpoints.NewPrefixEndpointsResolver(endpoints.PrefixToEndpoint{
			"yandex.cloud": endpoints.NewEndpointParams("localhost:0"),
		})),
		options.WithCustomDialOptions(grpc.WithUnaryInterceptor(func(_ context.Context, method string, req, reply any, _ *grpc.ClientConn, _ grpc.UnaryInvoker, _ ...grpc.CallOption) error {
			switch r := req.(type) {
			case *cm.GetCertificateRequest:
				if r.GetCertificateId() != "cert" || r.GetView() != cm.CertificateView_FULL {
					return fmt.Errorf("unexpected certificate request: %v", r)
				}
			case *cm.DeleteCertificateRequest:
				if r.GetCertificateId() != "cert" {
					return fmt.Errorf("unexpected deletion: %v", r)
				}
				return status.Error(codes.NotFound, "already gone")
			case *access.ListAccessBindingsRequest:
				if r.GetResourceId() != "cert" {
					return fmt.Errorf("unexpected role request: %v", r)
				}
			default:
				return fmt.Errorf("unexpected request %s", method)
			}
			if responseErr != nil {
				return responseErr
			}
			proto.Merge(reply.(proto.Message), response)
			return nil
		})),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sdk.Shutdown(context.Background()) })
	return func(context.Context, client.Client, xpresource.Managed) (terraform.Setup, error) {
		cfg := &providerconfig.Config{SDK: sdk}
		return terraform.Setup{Meta: cfg, FrameworkProvider: framework.Provider{SDKConfig: cfg}}, nil
	}
}

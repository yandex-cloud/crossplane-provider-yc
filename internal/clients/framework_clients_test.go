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
	"context"
	"net"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crossplane/upjet/v2/pkg/config"
	"github.com/crossplane/upjet/v2/pkg/terraform"
	"github.com/hashicorp/terraform-plugin-sdk/v2/diag"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
	endpointpb "github.com/yandex-cloud/go-genproto/yandex/cloud/endpoint"
	iampb "github.com/yandex-cloud/go-genproto/yandex/cloud/iam/v1"
	ycsdk "github.com/yandex-cloud/go-sdk/v2"
	"github.com/yandex-cloud/go-sdk/v2/credentials"
	"github.com/yandex-cloud/go-sdk/v2/pkg/endpoints"
	"github.com/yandex-cloud/go-sdk/v2/pkg/options"
	iamsdk "github.com/yandex-cloud/go-sdk/v2/services/iam/v1"
	"github.com/yandex-cloud/terraform-provider-yandex/yandex"
	"github.com/yandex-cloud/terraform-provider-yandex/yandex/services/iam/framework/yandex_iam_service_account"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/timestamppb"
	"k8s.io/utils/lru"

	clusteriam "github.com/yandex-cloud/crossplane-provider-yc/apis/cluster/iam/v1alpha1"
)

func TestFrameworkClientsTokenExchange(t *testing.T) {
	t.Setenv("YC_SERVICE_ACCOUNT_KEY_FILE", "unused-with-an-explicit-token")
	t.Setenv("YC_FOLDER_ID", "default-folder")
	t.Setenv("TF_ENABLE_API_LOGGING", "")
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	var exchanges atomic.Int32
	server := grpc.NewServer(grpc.UnknownServiceHandler(func(_ any, stream grpc.ServerStream) error {
		if err := stream.RecvMsg(&emptypb.Empty{}); err != nil {
			return err
		}
		method, _ := grpc.MethodFromServerStream(stream)
		switch method {
		case endpointpb.ApiEndpointService_List_FullMethodName:
			return stream.SendMsg(&endpointpb.ListApiEndpointsResponse{
				Endpoints: []*endpointpb.ApiEndpoint{{Id: "iam", Address: addr}},
			})
		case iampb.IamTokenService_Create_FullMethodName:
			exchanges.Add(1)
			return stream.SendMsg(&iampb.CreateIamTokenResponse{
				IamToken: "t1.synthetic.synthetic", ExpiresAt: timestamppb.New(time.Now().Add(time.Hour)),
			})
		case iampb.ServiceAccountService_Get_FullMethodName:
			return stream.SendMsg(&iampb.ServiceAccount{Id: "test"})
		default:
			return status.Error(codes.Unimplemented, method)
		}
	}))
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)

	p, err := yandex.NewPluginSDKProvider()
	if err != nil {
		t.Fatal(err)
	}
	p.Schema["plaintext"].Default = true
	mg := &clusteriam.ServiceAccount{}
	provider := &config.Provider{TerraformProvider: p, Resources: map[string]*config.Resource{
		mg.GetTerraformResourceType(): {TerraformPluginFrameworkResource: yandex_iam_service_account.NewResource()},
	}}
	cache := &frameworkClients{clients: lru.New(1)}
	conf := terraform.ProviderConfiguration{endpoint: addr, token: "synthetic-oauth", storageEndpoint: "storage.invalid", cloudID: "test-cloud"}
	for i := range 2 {
		meta, err := cache.configure(ctx, ctx, provider, mg, conf)
		if err != nil {
			t.Fatal(err)
		}
		if meta.CloudID != "test-cloud" || meta.FolderID != "default-folder" {
			t.Fatal("Framework setup lost the configured cloud or default folder")
		}
		if meta.DefaultS3Client() != nil || (i == 0 && exchanges.Load() != 0) {
			t.Error("Framework setup initialized storage or exchanged credentials before the first read")
		}
		if _, err := iamsdk.NewServiceAccountClient(meta.SDK).Get(ctx, &iampb.GetServiceAccountRequest{ServiceAccountId: "test"}); err != nil {
			t.Fatal(err)
		}
		if got := exchanges.Load(); got != 1 {
			t.Fatalf("got %d token exchanges, want one on the first read", got)
		}
	}
}

func TestFrameworkClients(t *testing.T) {
	providerCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ctx := t.Context()
	// Use a real SDK pool without endpoint discovery or cloud requests.
	provider := &schema.Provider{
		Schema: map[string]*schema.Schema{
			token:                 {Type: schema.TypeString, Optional: true},
			serviceAccountKeyFile: {Type: schema.TypeString, Optional: true},
		},
		ConfigureContextFunc: func(_ context.Context, d *schema.ResourceData) (any, diag.Diagnostics) {
			sdk, err := ycsdk.Build(providerCtx,
				options.WithCredentials(credentials.IAMToken("t1.synthetic.synthetic")),
				options.WithEndpointsResolver(endpoints.NewSingleEndpointResolver("127.0.0.1:1")),
			)
			if err != nil {
				return nil, diag.FromErr(err)
			}
			return &yandex.Config{SDK: sdk, Token: d.Get(token).(string),
				ServiceAccountKeyFileOrContent: d.Get(serviceAccountKeyFile).(string)}, nil
		},
	}

	cache := &frameworkClients{clients: lru.New(1)}
	var wg sync.WaitGroup
	results := make([]*yandex.Config, 12)
	for i := range results {
		wg.Go(func() {
			got, err := cache.get(ctx, providerCtx, provider, terraform.ProviderConfiguration{token: "first"})
			if err != nil {
				t.Error(err)
			}
			results[i] = got
		})
	}
	wg.Wait()
	first := results[0]
	for _, m := range results {
		if m == nil || m != first {
			t.Fatal("concurrent setups did not share one client")
		}
	}
	conn, err := first.SDK.GetConnection(ctx, "test.service.Read")
	if err != nil {
		t.Fatal(err)
	}
	cc := conn.(*grpc.ClientConn)
	second, err := cache.get(ctx, providerCtx, provider, terraform.ProviderConfiguration{token: "second"})
	if err != nil {
		t.Fatal(err)
	}
	if second == first || second.Token != "second" || cache.clients.Len() != 1 {
		t.Fatal("credential rotation did not replace the cached client")
	}
	runtime.GC()
	if cc.GetState() == connectivity.Shutdown {
		t.Fatal("eviction closed the connection used by an outstanding operation")
	}
	runtime.KeepAlive(first)

	other, err := second.SDK.GetConnection(ctx, "test.service.Read")
	if err != nil {
		t.Fatal(err)
	}
	// Terraform checks whether the path exists before treating it as JSON.
	// The same value can start out as inline JSON and become a filename.
	t.Chdir(t.TempDir())
	const path = "{}"
	conf := terraform.ProviderConfiguration{serviceAccountKeyFile: path}
	inline, err := cache.get(ctx, providerCtx, provider, conf)
	if err != nil || inline.ServiceAccountKeyFileOrContent != path {
		t.Fatalf("inline JSON was not preserved: %v", err)
	}
	for _, data := range []string{`{"id":"old"}`, `{"id":"new"}`} {
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		m, err := cache.get(ctx, providerCtx, provider, conf)
		if err != nil {
			t.Fatal(err)
		}
		if m.ServiceAccountKeyFileOrContent != data || conf[serviceAccountKeyFile] != path {
			t.Fatal("file rotation was ignored or the CLI configuration was modified")
		}
	}

	// The second setup is no longer referenced. Its pool can be released
	// even while the first operation and the provider are still running.
	deadline := time.Now().Add(5 * time.Second)
	for other.(*grpc.ClientConn).GetState() != connectivity.Shutdown {
		if time.Now().After(deadline) {
			t.Fatal("an unused evicted connection was not closed")
		}
		runtime.GC()
		time.Sleep(10 * time.Millisecond)
	}
	if cc.GetState() == connectivity.Shutdown {
		t.Fatal("retiring a different client closed the active connection")
	}

	cancel()
	wait, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	for state := cc.GetState(); state != connectivity.Shutdown; state = cc.GetState() {
		if !cc.WaitForStateChange(wait, state) {
			t.Fatal("provider shutdown left an evicted client's connection open")
		}
	}
	runtime.KeepAlive(first)
}

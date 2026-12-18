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
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"os"
	"runtime"

	"github.com/crossplane/upjet/v2/pkg/terraform"
	"github.com/hashicorp/terraform-plugin-sdk/v2/diag"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
	"github.com/mitchellh/go-homedir"
	"github.com/pkg/errors"
	"github.com/yandex-cloud/go-sdk/v2/pkg/iamkey"
	"github.com/yandex-cloud/terraform-provider-yandex/common"
	configutil "github.com/yandex-cloud/terraform-provider-yandex/pkg/config"
	"github.com/yandex-cloud/terraform-provider-yandex/yandex"
	"golang.org/x/sync/singleflight"
	"k8s.io/utils/lru"
)

// One cache per provider setup. Bound retained credentials even if Secrets
// rotate frequently. Native SDK resources keep their own mutable metadata.
type frameworkClients struct {
	clients *lru.Cache
	pending singleflight.Group
}

// The registered Framework resources only use the core SDK. The full SDK
// provider also configures S3, which exchanges credentials for an IAM token
// outside the SDK's token cache, even when no storage calls are made.
func frameworkSDKProvider(providerCtx context.Context, p *schema.Provider) *schema.Provider {
	return &schema.Provider{
		Schema: p.Schema,
		ConfigureContextFunc: func(_ context.Context, d *schema.ResourceData) (any, diag.Diagnostics) {
			defaulted := func(key, env, fallback string) string {
				return configutil.StringOrEnv(d.Get(key).(string), env, fallback)
			}
			meta := &yandex.Config{
				Endpoint:                       defaulted(endpoint, "YC_ENDPOINT", common.DefaultEndpoint),
				FolderID:                       defaulted(folderID, "YC_FOLDER_ID", ""),
				CloudID:                        defaulted(cloudID, "YC_CLOUD_ID", ""),
				OrganizationID:                 defaulted("organization_id", "YC_ORGANIZATION_ID", ""),
				Region:                         defaulted("region_id", "YC_REGION", common.DefaultRegion),
				Zone:                           defaulted("zone", "YC_ZONE", ""),
				Token:                          d.Get(token).(string),
				ServiceAccountKeyFileOrContent: d.Get(serviceAccountKeyFile).(string),
				Plaintext:                      d.Get("plaintext").(bool),
				Insecure:                       d.Get("insecure").(bool),
				MaxRetries:                     cmp.Or(d.Get("max_retries").(int), common.DefaultMaxRetries),
			}
			if err := meta.InitAndValidate(providerCtx, cmp.Or(p.TerraformVersion, "0.11+compatible"), false); err != nil {
				return nil, diag.FromErr(err)
			}
			return meta, nil
		},
	}
}

func frameworkCredentials(conf terraform.ProviderConfiguration) (terraform.ProviderConfiguration, error) {
	// Only fall back to the process identity if the ProviderConfig supplies
	// no credentials. Resolve it before computing the cache key.
	key, _ := conf[serviceAccountKeyFile].(string)
	if tok, _ := conf[token].(string); tok == "" && key == "" {
		conf = maps.Clone(conf)
		if key = os.Getenv("YC_SERVICE_ACCOUNT_KEY_FILE"); key != "" {
			conf[serviceAccountKeyFile] = key
		} else {
			conf[token] = os.Getenv("YC_TOKEN")
		}
	}

	if key == "" {
		return conf, nil
	}

	// Match Terraform's pathOrContents precedence. Even a name that looks
	// like JSON can refer to a file whose contents rotate at the same path.
	path, err := homedir.Expand(key)
	if err != nil {
		return nil, errors.New("cannot resolve service account key path")
	}
	parsed, err := iamkey.ReadFromJSONFile(path)
	if err != nil {
		// A path lookup can fail for inline credentials (e.g. a long
		// private key). Never fall back on a key file's JSON parse error.
		var pathErr *os.PathError
		if errors.As(err, &pathErr) && json.Valid([]byte(key)) {
			return conf, nil
		}
		return nil, errors.New("cannot read service account key file")
	}
	data, err := json.Marshal(parsed)
	if err != nil {
		return nil, errors.New("cannot encode service account key")
	}
	conf = maps.Clone(conf)
	conf[serviceAccountKeyFile] = string(data)
	return conf, nil
}

func (c *frameworkClients) get(ctx, providerCtx context.Context, provider *schema.Provider, conf terraform.ProviderConfiguration) (*yandex.Config, error) {
	conf, err := frameworkCredentials(conf)
	if err != nil {
		return nil, err
	}
	handle, err := conf.ToProviderHandle()
	if err != nil {
		return nil, err
	}
	value, err, _ := c.pending.Do(string(handle), func() (any, error) {
		if cached, ok := c.clients.Get(handle); ok {
			return cached, nil
		}
		meta, err := configureSDK(ctx, providerCtx, provider, conf)
		if err != nil {
			return nil, err
		}
		c.clients.Add(handle, meta)
		return meta, nil
	})
	if err != nil {
		return nil, err
	}
	return value.(*yandex.Config), nil
}

// Upjet keeps the configured provider alive during async operations but has
// no disconnect hook for its SDK. Eviction must not close an in-use pool.
// Close it once the last provider releases the config, or on process shutdown.
func manageSDKLifetime(meta *yandex.Config, providerCtx context.Context) {
	sdk := meta.SDK
	shutdown := func() { _ = sdk.Shutdown(context.WithoutCancel(providerCtx)) }
	runtime.AddCleanup(meta, func(stop func() bool) {
		if stop() {
			shutdown()
		}
	}, context.AfterFunc(providerCtx, shutdown))
}

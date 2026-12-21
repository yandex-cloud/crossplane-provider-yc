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

package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/crossplane/crossplane-runtime/v2/pkg/logging"
	"github.com/hashicorp/terraform-plugin-sdk/v2/terraform"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
)

func TestProviderLoggerOmitsTerraformDiff(t *testing.T) {
	var buf bytes.Buffer
	log := providerLogger{logging.NewLogrLogger(zap.New(zap.UseDevMode(true), zap.WriteTo(&buf)))}
	controller := log.WithValues("name", "cdn-test")
	diff := terraform.NewInstanceDiff()
	diff.Attributes["options.0.secure_key"] = &terraform.ResourceAttrDiff{
		Old: "old-test-key", New: "new-test-key", Sensitive: true,
	}
	controller.Debug("Diff detected", "instanceDiff", diff.GoString())
	controller.Debug("Reconciling", "step", "observe")

	output := buf.String()
	for _, want := range []string{"Diff detected", "cdn-test", "observe"} {
		if !strings.Contains(output, want) {
			t.Errorf("missing %q in debug output", want)
		}
	}
	for _, secret := range []string{"old-test-key", "new-test-key"} {
		if strings.Contains(output, secret) {
			t.Error("debug output contains a signing key")
		}
	}
}

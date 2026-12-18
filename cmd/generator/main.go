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

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/crossplane/upjet/v2/pkg/pipeline"
	"github.com/crossplane/upjet/v2/pkg/pipeline/templates"

	"github.com/yandex-cloud/crossplane-provider-yc/config"
)

func main() {
	if len(os.Args) < 2 || os.Args[1] == "" {
		panic("root directory is required to be given as argument")
	}
	rootDir := os.Args[1]
	absRootDir, err := filepath.Abs(rootDir)
	if err != nil {
		panic(fmt.Sprintf("cannot calculate the absolute path with %s", rootDir))
	}
	cluster := config.GetProvider()
	namespaced := config.GetProviderNamespaced()
	cluster.ControllerTemplate = controllerTemplate()
	namespaced.ControllerTemplate = cluster.ControllerTemplate
	pipeline.Run(cluster, namespaced, absRootDir)
}

// Upjet 2.5 does not pass a minimum to crossplane-runtime. Apply Crossplane's
// one-second floor to per-resource poll annotations in both scopes.
func controllerTemplate() string {
	const poll = "managed.WithPollInterval(o.PollInterval),"
	tmpl := templates.ControllerTemplate
	if strings.Count(tmpl, poll) != 1 || strings.Contains(tmpl, "managed.WithMinPollInterval(") {
		panic("Upjet controller template changed: review the minimum poll interval")
	}
	return strings.Replace(tmpl, poll, poll+"\n\t\tmanaged.WithMinPollInterval(time.Second),", 1)
}

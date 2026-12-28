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
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"

	ujconfig "github.com/crossplane/upjet/v2/pkg/config"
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

	controllers, err := os.OpenRoot(filepath.Join(absRootDir, "internal", "controller"))
	if err != nil {
		panic(err)
	}
	for scope, p := range map[string]*ujconfig.Provider{"cluster": cluster, "namespaced": namespaced} {
		for _, r := range p.Resources {
			path := filepath.Join(scope, r.ShortGroup, strings.ToLower(r.Kind), "zz_controller.go")
			if err := setMinPollInterval(controllers, path); err != nil {
				panic(fmt.Errorf("setting minimum poll interval in %s: %w", path, err))
			}
		}
	}
	if err := controllers.Close(); err != nil {
		panic(err)
	}
}

// Upjet 2.5 does not expose WithMinPollInterval. Append the one-second floor
// to the generated reconciler options independently of template formatting.
func setMinPollInterval(controllers *os.Root, path string) error {
	src, err := controllers.ReadFile(path)
	if err != nil {
		return err
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, src, 0)
	if err != nil {
		return err
	}
	var options *ast.CompositeLit
	for node := range ast.Preorder(file) {
		lit, ok := node.(*ast.CompositeLit)
		if !ok {
			continue
		}
		list, ok := lit.Type.(*ast.ArrayType)
		if !ok {
			continue
		}
		elem, ok := list.Elt.(*ast.SelectorExpr)
		if !ok || elem.Sel.Name != "ReconcilerOption" || list.Len != nil {
			continue
		}
		if options != nil {
			return fmt.Errorf("multiple reconciler option lists")
		}
		options = lit
	}
	if options == nil || len(options.Elts) == 0 {
		return fmt.Errorf("missing reconciler options")
	}
	for node := range ast.Preorder(options) {
		if sel, ok := node.(*ast.SelectorExpr); ok && sel.Sel.Name == "WithMinPollInterval" {
			return nil
		}
	}
	at := fset.Position(options.Elts[len(options.Elts)-1].End()).Offset
	src = slices.Insert(src, at, []byte(",\nmanaged.WithMinPollInterval(time.Second)")...)
	src, err = format.Source(src)
	if err != nil {
		return err
	}
	return controllers.WriteFile(path, src, 0o600)
}

// Customize the Upjet controller template for both API scopes.
func controllerTemplate() string {
	const kafkaUser = `{{ if eq .ResourceType "yandex_mdb_kafka_user" }}`
	const cdnResource = `{{ if eq .ResourceType "yandex_cdn_resource" }}`
	tmpl := templates.ControllerTemplate
	for _, edit := range []struct{ condition, original, replacement string }{
		{kafkaUser, "{{ .Imports }}", `"github.com/yandex-cloud/crossplane-provider-yc/internal/async"
	{{ .Imports }}`},
		{kafkaUser, "opts := []managed.ReconcilerOption", `updates := async.NewUpdates(mgr.GetClient(), mgr.GetAPIReader(), ac, eventHandler)
    initializers = append(initializers, updates)
    opts := []managed.ReconcilerOption`},
		{kafkaUser, "managed.WithExternalConnecter(", "updates.WithConnector("},
		{kafkaUser, "tjcontroller.WithCallbackProvider(ac)", "tjcontroller.WithCallbackProvider(updates)"},
		{kafkaUser, "ratelimiter.NewReconciler(name, r,", "ratelimiter.NewReconciler(name, updates.WithRecovery(r),"},
		// Synchronous CDN reconciliation needs up to five minutes each for
		// the SDK read and write, plus time to connect and resolve references.
		{cdnResource, "managed.WithTimeout(3*time.Minute)", "managed.WithTimeout(11*time.Minute)"},
	} {
		if strings.Count(tmpl, edit.original) != 1 {
			panic("unexpected Upjet controller template: " + edit.original)
		}
		tmpl = strings.Replace(tmpl, edit.original, edit.condition+edit.replacement+"{{ else }}"+edit.original+"{{ end }}", 1)
	}
	return tmpl
}

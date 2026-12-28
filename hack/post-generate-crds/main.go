//go:build generate
// +build generate

/*
Copyright 2025 YANDEX LLC.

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

// Post-generation tool to inject custom validations into CRDs.
// This addresses known issues where controller-gen removes custom x-kubernetes-validations.
// See: https://github.com/crossplane/upjet/issues/78

package main

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	indent20 = "                    "
	indent22 = "                      "
	indent24 = "                        "
)

// injectRoleImmutability injects immutability validation for the role field in IAM member CRDs.
func injectRoleImmutability(crdFile, resourceName string) error {
	fmt.Printf("Processing %s...\n", resourceName)

	// Read the file
	file, err := os.Open(crdFile)
	if err != nil {
		return fmt.Errorf("failed to open file: %w", err)
	}
	defer file.Close()

	var lines []string
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		lines = append(lines, scanner.Text())
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("failed to read file: %w", err)
	}

	// Check if validation already exists
	for _, line := range lines {
		if strings.Contains(line, "self == oldSelf") {
			fmt.Printf("  ✓ Immutability validation already present in %s\n", resourceName)
			return nil
		}
	}

	// Find the role field in either forProvider or initProvider. Upjet keeps
	// identifier fields in forProvider so they are available during state
	// reconstruction, while non-identifier immutable fields live in initProvider.
	inProviderSection := false
	providerSectionIndent := -1
	inRoleField := false
	roleFieldIndent := -1
	injectionLine := -1

	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		indent := len(line) - len(strings.TrimLeft(line, " "))

		if trimmed == "forProvider:" || trimmed == "initProvider:" {
			inProviderSection = true
			providerSectionIndent = indent
			inRoleField = false
			continue
		}

		if inProviderSection && trimmed != "" && indent <= providerSectionIndent {
			inProviderSection = false
			inRoleField = false
		}

		if inProviderSection && trimmed == "role:" {
			inRoleField = true
			roleFieldIndent = indent
			continue
		}

		if inRoleField && trimmed == "type: string" && indent == roleFieldIndent+2 {
			injectionLine = i
			break
		}
		if inRoleField && trimmed != "" && indent <= roleFieldIndent {
			inRoleField = false
		}
	}

	if injectionLine == -1 {
		return fmt.Errorf("pattern not found - could not locate role field in forProvider or initProvider")
	}

	// Prepare the validation lines to inject
	validationLines := []string{
		indent20 + "# WARNING: This will be deleted upon generation, see https://github.com/crossplane/upjet/issues/78 -",
		indent20 + "# WARNING: restore this manually!",
		indent20 + "x-kubernetes-validations:",
		indent22 + fmt.Sprintf("- message: 'Role can not be changed after creation. If changes are needed, delete this %s and create a new one.'", resourceName),
		indent24 + "rule: self == oldSelf",
	}

	// Insert the validation lines before the "type: string" line
	newLines := make([]string, 0, len(lines)+len(validationLines))
	newLines = append(newLines, lines[:injectionLine]...)
	newLines = append(newLines, validationLines...)
	newLines = append(newLines, lines[injectionLine:]...)

	// Write the modified content back
	output, err := os.Create(crdFile)
	if err != nil {
		return fmt.Errorf("failed to create output file: %w", err)
	}
	defer output.Close()

	writer := bufio.NewWriter(output)
	for _, line := range newLines {
		if _, err := writer.WriteString(line + "\n"); err != nil {
			return fmt.Errorf("failed to write line: %w", err)
		}
	}
	if err := writer.Flush(); err != nil {
		return fmt.Errorf("failed to flush writer: %w", err)
	}

	fmt.Printf("  ✓ Successfully injected immutability validation into %s\n", resourceName)
	return nil
}

// Allow references to resolve once, then keep the grant identifiable for deletion.
func protectIAMGrant(path, idField, target string, singleMember bool) error {
	kind := "binding"
	if singleMember {
		kind = "membership"
	}
	validation := fmt.Sprintf(`                x-kubernetes-validations:
                - rule: self.role == oldSelf.role
                  message: Create a new %s to change the role.
`, kind)
	// The reference resolver treats both absent and empty values as unresolved.
	protectReference := func(field, label string) string {
		return fmt.Sprintf(`                - rule: '!has(oldSelf.%[1]s) || oldSelf.%[1]s == "" || (has(self.%[1]s) && self.%[1]s == oldSelf.%[1]s)'
                  message: Create a new %[2]s to change the %[3]s.
`, field, kind, label)
	}
	validation += protectReference(idField, target)
	if singleMember {
		validation += protectReference("member", "member")
	}
	return addProviderValidation(path, validation)
}

func addProviderValidation(path, validation string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	const marker = "              forProvider:\n"
	before, after, ok := strings.Cut(string(data), marker)
	if !ok {
		return fmt.Errorf("missing forProvider in %s", path)
	}
	if strings.HasPrefix(after, validation) {
		return nil
	}
	return os.WriteFile(path, []byte(before+marker+validation+after), 0644)
}

func main() {
	fmt.Println("Post-processing generated CRDs...")

	// Get the current working directory (will be apis/ when run via go:generate)
	wd, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error getting working directory: %v\n", err)
		os.Exit(1)
	}

	// Determine project root (go up one level from apis/)
	projectRoot := filepath.Dir(wd)

	// Determine CRD directory
	crdDir := filepath.Join(projectRoot, "package", "crds")

	// Process FolderIAMMember CRD
	if err := injectRoleImmutability(
		filepath.Join(crdDir, "iam.yandex-cloud.jet.crossplane.io_folderiammembers.yaml"),
		"FolderIAMMember",
	); err != nil {
		fmt.Fprintf(os.Stderr, "Error processing FolderIAMMember: %v\n", err)
		os.Exit(1)
	}

	if err := injectRoleImmutability(
		filepath.Join(crdDir, "iam.yandex-cloud.m.jet.crossplane.io_folderiammembers.yaml"),
		"FolderIAMMember",
	); err != nil {
		fmt.Fprintf(os.Stderr, "Error processing FolderIAMMember: %v\n", err)
		os.Exit(1)
	}

	for _, grant := range []struct{ group, plural, idField, target string }{
		{"cm", "certificateiambindings", "certificateId", "certificate"},
		{"compute", "diskplacementgroupiambindings", "diskPlacementGroupId", "disk placement group"},
		{"compute", "filesystemiambindings", "filesystemId", "filesystem"},
		{"compute", "gpuclusteriambindings", "gpuClusterId", "GPU cluster"},
		{"compute", "imageiambindings", "imageId", "image"},
		{"compute", "instanceiambindings", "instanceId", "instance"},
		{"compute", "placementgroupiambindings", "placementGroupId", "placement group"},
		{"compute", "snapshotiambindings", "snapshotId", "snapshot"},
		{"compute", "snapshotscheduleiambindings", "snapshotScheduleId", "snapshot schedule"},
		{"dns", "zoneiambindings", "dnsZoneId", "DNS zone"},
		{"kubernetes", "clusteriambindings", "clusterId", "cluster"},
		{"kubernetes", "clusteriammembers", "clusterId", "cluster"},
		{"mdb", "kafkaclusteriambindings", "clusterId", "Kafka cluster"},
		{"mdb", "mongodbclusteriambindings", "clusterId", "MongoDB cluster"},
		{"mdb", "opensearchclusteriambindings", "clusterId", "OpenSearch cluster"},
		{"ydb", "databaseiambindings", "databaseId", "database"},
		{"ydb", "databaseiammembers", "databaseId", "database"},
	} {
		for _, domain := range []string{"yandex-cloud.jet.crossplane.io", "yandex-cloud.m.jet.crossplane.io"} {
			file := fmt.Sprintf("%s.%s_%s.yaml", grant.group, domain, grant.plural)
			singleMember := strings.HasSuffix(grant.plural, "iammembers")
			if err := protectIAMGrant(filepath.Join(crdDir, file), grant.idField, grant.target, singleMember); err != nil {
				fmt.Fprintf(os.Stderr, "Error processing %s: %v\n", file, err)
				os.Exit(1)
			}
		}
	}

	const freezeValidation = `                x-kubernetes-validations:
                - rule: '!has(oldSelf.resourceId) || oldSelf.resourceId == "" || (has(self.resourceId) && self.resourceId == oldSelf.resourceId)'
                  message: Create a new change freeze to change the %[1]s cluster.
                - rule: '!has(oldSelf.startAt) || (has(self.startAt) && self.startAt == oldSelf.startAt)'
                  message: To change startAt, delete and recreate only the %[2]s.
                - rule: '!has(oldSelf.endAt) || (has(self.endAt) && self.endAt == oldSelf.endAt)'
                  message: To change endAt, delete and recreate only the %[2]s.
                - rule: '!has(oldSelf.reason) || (has(self.reason) && self.reason == oldSelf.reason)'
                  message: To change the reason, delete and recreate only the %[2]s.
`
	for service, kind := range map[string]string{
		"Kafka":      "KafkaClusterChangeFreeze",
		"MongoDB":    "MongodbClusterChangeFreeze",
		"OpenSearch": "OpensearchClusterChangeFreeze",
	} {
		validation := fmt.Sprintf(freezeValidation, service, kind)
		for _, domain := range []string{"yandex-cloud.jet.crossplane.io", "yandex-cloud.m.jet.crossplane.io"} {
			file := "mdb." + domain + "_" + strings.ToLower(kind) + "s.yaml"
			if err := addProviderValidation(filepath.Join(crdDir, file), validation); err != nil {
				fmt.Fprintf(os.Stderr, "Error processing %s: %v\n", file, err)
				os.Exit(1)
			}
		}
	}
	const retentionValidation = `                x-kubernetes-validations:
                - rule: '!has(oldSelf.clusterId) || oldSelf.clusterId == "" || (has(self.clusterId) && self.clusterId == oldSelf.clusterId)'
                  message: Create a new backup retention policy to change the MongoDB cluster.
                - rule: '!has(oldSelf.retainForDays) || (has(self.retainForDays) && self.retainForDays == oldSelf.retainForDays)'
                  message: To change retainForDays, delete and recreate only the MongodbBackupRetentionPolicy.
`
	for _, domain := range []string{"yandex-cloud.jet.crossplane.io", "yandex-cloud.m.jet.crossplane.io"} {
		file := "mdb." + domain + "_mongodbbackupretentionpolicies.yaml"
		if err := addProviderValidation(filepath.Join(crdDir, file), retentionValidation); err != nil {
			fmt.Fprintf(os.Stderr, "Error processing %s: %v\n", file, err)
			os.Exit(1)
		}
	}
	fmt.Println("Post-processing complete!")
}

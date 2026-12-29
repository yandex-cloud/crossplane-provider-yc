# Changelog

## 0.17.0 - December 28, 2026
### Added
* Manage all members of one DNS zone role with the new cluster-scoped and namespaced `ZoneIAMBinding` resources.
* Add cluster-scoped and namespaced IAM bindings for Compute instances, filesystems, disk placement groups, GPU clusters, images, placement groups, snapshots and snapshot schedules.
* Manage Kubernetes cluster access with cluster-scoped and namespaced `ClusterIAMBinding` and `ClusterIAMMember` resources.
* Add OpenSearch clusters, cluster IAM bindings and change freezes in both cluster-scoped and namespaced APIs.
* Manage access to dedicated and serverless YDB databases with cluster-scoped and namespaced `DatabaseIAMBinding` and `DatabaseIAMMember` resources.
* Manage IAM role bindings and maintenance freezes on existing Kafka clusters in both cluster-scoped and namespaced APIs.
* Manage IAM role bindings, maintenance freezes and backup retention policies on existing MongoDB clusters in both cluster-scoped and namespaced APIs.
* Configure IPv4 and IPv6 prefix delegation on Compute instances, dedicated Kafka Iceberg sinks with Yandex Object Storage, and PostgreSQL client TLS and load balancing in both API scopes.
### Changed
* Upgrade the Yandex Cloud Terraform provider from v0.268.0 to v0.272.0.
### Fixed
* Allow `CertificateIAMBinding` to resolve a certificate reference when `certificateId` is explicitly empty.
* Refresh AsyncOperation and LastAsyncOperation on every KafkaUser update, including password changes in a referenced Secret.
* Preserve an omitted clientTlsMode when importing older PostgreSQL clusters that report CLIENT_TLS_MODE_UNSPECIFIED.
* Prevent duplicate CDN resource creation when reconciliation overlaps a successful create and loses the external ID.
### Security
* Upgrade the bundled Terraform CLI from 1.12.2 to 1.17.3 to address CVE-2026-37236, CVE-2026-33186 and CVE-2025-68121.

## 0.16.0 - December 22, 2026
### Added
* Support CEL conditions on cloud and folder IAM members, including distinct external names for conditional grants.
* Restored cluster-scoped and namespaced CDN Resource support with OriginGroup references.
* Added cluster-scoped and namespaced Certificate and CertificateIAMBinding resources. CertificateIAMMember can now reference a Certificate.
### Changed
* Upgrade the Yandex Cloud Terraform provider from v0.229.0 to v0.268.0.
* Map the deprecated PostgreSQL poolDiscard flag to poolerPoolDiscard. Use poolerPoolDiscard for new configurations.
* Upgrade Upjet from v2.4.2 to v2.5.1 and Crossplane Runtime from v2.2.0 to v2.4.0.
### Fixed
* Isolate Terraform SDK credentials across ProviderConfigs and reuse Framework connections until credentials or settings change.
* Prevent Kubernetes clusters from acquiring conflicting single and list pod CIDR fields during late initialization.
* Restore existing PostgreSQL pool settings on upgrade and prevent conflicting maintenance schedules on managed database clusters.

## 0.15.2 - October 7, 2026
### Fixed
* Support Object Storage in Kazakhstan with the ProviderConfig storageEndpoint setting.

## 0.15.1 - September 25, 2026
### Changed
* Upgrade the Yandex Cloud Terraform provider to v0.229.0.
### Fixed
* Keep the Terraform SDK provider context alive until provider shutdown so asynchronous Redis updates do not fail with context canceled after reconciliation returns.

## 0.15.0 - August 27, 2026
### Added
* Add DiskIAMBinding and CertificateIAMMember managed resources.
### Changed
* Upgrade terraform-provider-yandex to v0.222.0.
* Update the project to Go 1.26.7 and refresh its Upjet, Crossplane, and Kubernetes dependencies.
* Migrate resources implemented by the upstream Terraform Plugin Framework to the provider's Framework path.
### Removed
* Remove the ElasticsearchCluster managed resource because it is no longer supported by terraform-provider-yandex.

## 0.14.1 - January 27, 2026
### Fixed
* empty secret with connection information for kubernetes cluster

## 0.14.0 - November 25, 2025
### Changed
* use Upjet v2 for generation  
  This removes support for External Secrets Store-related API, introduces namespaced MRs, and also enables SafeStart capability (when used with Crossplane v.2).
### Removed
* support for CDN Resource

## 0.13.1 - November 5, 2025
### Fixed
* secrets handling in storage resources

## 0.13.0 - October 20, 2025
### Added
* handling credentials in separate secrets
### Changed
* update Terraform provider to version 0.150.0
### Fixed
* storage bucket issues due to non-forking processing

## 0.12.1 - October 14, 2025
### Fixed
* errors produced when applying changes to Kubernetes NodeGroup
* errors produced when applying changes to Kubernetes Cluster
* errors produced when applying changes to Compute InstanceGroup

## 0.12.0 - August 13, 2025
### Added
* support for IAM token auth in ProviderConfig
* support for storage credentials in ProviderConfig
### Changed
* update Terraform provider to version 0.148.0

## 0.11.0 - August 1, 2025
### Added
* labelling of the Yandex Cloud resources that support labels
### Removed
* support for Managed OpenSearch clusters  
  This is a BREAKING change; Managed OpenSearch clusters can no longer created, changed or removed via this provider. The existing clusters will not be affected.
### Fixed
* update Terraform Provider to version 0.130.0

## 0.10.0 - March 3, 2025
### Added
* support for Clickhouse clusters
### Fixed
* non-forking reconcile for Kafka
* non-forking reconcile for Storage

## 0.9.0 - February 14, 2025
### Added
* support for Compute resources: Disk, DiskPlacementGroup, Filesystem, GPUCluster, Image, InstanceGroup, PlacementGroup, Snapshot, SnapshotSchedule

## 0.8.0 - January 22, 2025
### Added
* support for most of VPC resources
* support for Network Load Balancer

## 0.7.0 - January 15, 2025
### Added
* support for most of IAM resources

## v0.6.1 - December 18, 2024
### Fixed
* Allow ID references in bucket/grant.

## v0.6.0
### Added
* Add CDN resource.

### Fixed
* Revert terraform provider version to 0.123.0.

## v0.5.1
### Fixed
* Bump terraform provider version to 0.130.0.

## v0.5.0
### Added
* Support for opensearch cluster.

## v0.4.1

### Fixed
* External repository name and documentation.

## v0.4.0
### Added
* Support for MongodbUser and MongodbDatabase.
* "No-fork" handling for MongodbCluster and RedisCluster.

### Fixed
* Disallow changing FolderIAMMember role after creation.

## v0.3.2
### Fixed
* Export Compute instance FQDN and IP addresses to connection details secret.

## v0.3.1
### Fixed
* Export Kafka cluster FQDN to connection details secret.

## v0.3.0
### Added
* Support for Kafka resouces (clusters, topics, users, connectors).

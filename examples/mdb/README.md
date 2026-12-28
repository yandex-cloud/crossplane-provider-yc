# MongoDB cluster settings

The examples use a ready `MongodbCluster` named `example-mongodb`. Choose
the plain files for cluster-scoped resources or the `-namespaced` files
for resources in `default`. The cluster and the referenced Yandex Cloud
`ServiceAccount` named `example-sa` must be in the same scope as the settings.

| Kind | Cluster reference | Import key for `crossplane.io/external-name` |
| --- | --- | --- |
| `MongodbClusterIAMBinding` | `clusterIdRef` | `<cluster_id>,<role>` |
| `MongodbClusterChangeFreeze` | `resourceIdRef` | `<cluster_id>:<change_freeze_id>` |
| `MongodbBackupRetentionPolicy` | `clusterIdRef` | `<cluster_id>:<policy_id>` |

Start imports with `managementPolicies: [Observe]`. Check `status.atProvider`
before enabling writes. Each setting can be deleted independently of the cluster.

Use one binding per role. Supply the cluster and role from the import key.
The provider stores the binding ID as `<cluster_id>/<role>`. Include all
members you want to keep. Deleting the binding revokes that role from all
members and preserves other roles.

Set `${data.freezeStart}` and `${data.freezeEnd}` to future RFC 3339 timestamps.
Changing either boundary requires a new freeze. The provider blocks replacement
while a freeze is active. Explicit deletion ends it early. A completed interval
stays completed.

To change `retainForDays`, save the policy's `clusterIdRef`, `policyName`,
`description` and `cron` first. For an imported policy, copy the schedule from
`status.atProvider.cron`. Delete only the `MongodbBackupRetentionPolicy`, wait
for deletion, then apply the saved settings with the new duration and without
the old external name. The replacement gets a new policy ID. The cluster,
role bindings and active freeze stay in place.

If a freeze or policy reports `create outcome unknown`, the provider pauses
reconciliation and deletion. Check the cluster and its operations. Wait for
creation to finish. If the setting exists, set `crossplane.io/external-name`
and `mdb.yandex-cloud.jet.crossplane.io/recreated-setting` to its verified
import key in the same edit. The second annotation confirms the replacement
when status still contains the previous ID. Remove
`mdb.yandex-cloud.jet.crossplane.io/pending-create` in that edit, or by
itself if you confirmed that creation failed.

# Kafka cluster settings

Use the plain files for cluster-scoped resources or the `-namespaced` files
for the `default` namespace. Both examples reference an existing
`KafkaCluster` named `kafka-cluster` in the same scope. The IAM example
also references the Yandex Cloud `ServiceAccount` named `example-sa`.

| Kind | Cluster reference | Import key for `crossplane.io/external-name` |
| --- | --- | --- |
| `KafkaClusterIAMBinding` | `clusterIdRef` | `<cluster_id>,<role>` |
| `KafkaClusterChangeFreeze` | `resourceIdRef` | `<cluster_id>:<change_freeze_id>` |

Start imports with `managementPolicies: [Observe]`. For a binding, specify
the same cluster and role as in the import key. The provider stores
`<cluster_id>/<role>` as the binding ID. Use one binding per role and
include every member you want to keep. Deleting the binding revokes that
role from all its members and leaves other roles unchanged.

If an IAM write loses its response, the controller waits for the recorded
operation before retrying or deleting the binding. If the
`mdb.yandex-cloud.jet.crossplane.io/pending-operation` annotation is
`unconfirmed`, check the cluster's IAM operations and role membership
before clearing that annotation. Leave `pending-grants` in place so the
controller can distinguish attempted additions from existing grants.

For a new freeze, set `${data.freezeStart}` and `${data.freezeEnd}` to
future RFC 3339 timestamps. An imported freeze retains both IDs in
`status.atProvider`. To change the dates or reason, delete only the
`KafkaClusterChangeFreeze` and apply the new interval without the old
external name. An active freeze blocks replacement. Explicit deletion
terminates it early. Completed intervals stay completed after a restart.
Deleting either setting leaves the Kafka cluster in place.

Let other operations on the cluster finish before creating a freeze.
Kafka can report a conflict after recording the interval. If a retry
reports an overlap, check the cluster's freeze history. Verify the owner,
dates, reason and creator before importing the confirmed ID. The provider
does not claim an existing freeze based on dates alone.

# Kafka user updates

Before rotating the password in the Secret referenced by `passwordSecretRef`,
record the `lastTransitionTime` of `LastAsyncOperation`. The previous success
remains visible until the controller detects the change.

During the update, `AsyncOperation` is `False` and `LastAsyncOperation` is
`Unknown`. Wait for `AsyncOperation=True` and a newer `LastAsyncOperation`.
A result of `True` means the update succeeded. For `False`, check the reason
and message on `LastAsyncOperation`. If the provider restarts and loses the
result, the condition stays `Unknown` with reason `ResultUnavailable`. Verify
the credentials before using them.

# OpenSearch

Choose the plain files for cluster-scoped resources or the `-namespaced`
files for the `default` namespace. Use a Network named `example-net` and
a Subnet named `example-subnet-a` in the same scope as the cluster.
Set `${data.zone}` to the subnet zone.

Create the admin password Secret in `default`. For the namespaced example,
set `secret=opensearch-namespaced` instead.

```sh
secret=opensearch
{
  printf 'Aa9'
  openssl rand -hex 18 | tr -d '\n'
} | kubectl -n default create secret generic "$secret" --from-file=password=/dev/stdin
```

Apply the cluster manifest and wait for Ready and Synced before applying a
binding or freeze. The binding resolves the ServiceAccount named `example-sa`.
It manages every member of the specified role on the cluster. Include all
members you want to keep. Other roles are independent.

Supply future UTC timestamps in RFC 3339 format for `${data.freezeStart}`
and `${data.freezeEnd}`. UpTest provides these values through
`hack/uptest_data.sh`.

## Import

Use the following values for the `crossplane.io/external-name` annotation.

| Kind | Import key |
| --- | --- |
| `OpensearchCluster` | `<cluster_id>` |
| `OpensearchClusterIAMBinding` | `<cluster_id>,<role>` (stored as `<cluster_id>/<role>`) |
| `OpensearchClusterChangeFreeze` | `<cluster_id>:<change_freeze_id>` |

Start with `managementPolicies: [Observe]` to inspect an existing resource.
Set the binding's `clusterId` and `role` to match the import key. The freeze
keeps both IDs in `status.atProvider`. When enabling management, specify the
cluster topology and choose only one of `diskSizeGb` (GiB) or `diskSize` (bytes)
per node group.

If the cloud creates a cluster but the controller fails to read it back,
verify the name and folder in the console and import the cluster by ID
before retrying. Terraform may not return the ID after a failed refresh.

If creation reports a conflicting operation, check the cluster's schedule
before retrying. The service can save an interval even when it returns an
error. If the dates and reason match the requested interval, import it
with the cluster and freeze IDs.

## Reschedule a freeze

The start time, end time and reason are immutable. Wait for an active interval to finish
unless you intend to terminate it early. Delete **only** the
`OpensearchClusterChangeFreeze` object, wait for deletion, and apply the
separate freeze manifest with new dates and the same cluster reference.
Omit the old external name when creating the new interval. The provider
terminates the old interval through the maintenance API and leaves the
cluster and its data in place. Completed intervals are not recreated.

# Redis lifecycle regression

`make uptest-redis` runs create, update, import, and delete against a running
provider for both cluster-scoped and namespaced Redis resources. Supply the same
credentials, folder, cloud, and kubeconfig as for `make uptest`. Both `make e2e`
and `make e2e-cloud` run this target after the general example suite.

Each Redis example is a separate UpTest run. UpTest 2.2's native update step
breaks JSON quoting before sending the patch. These examples instead execute
`cluster/test/redis-update.sh` as a post-assert hook after creation. The target
sets `UPTEST_REDIS_RESOURCE` to the resource under test. The native update phase
is skipped; the hook performs the real update and assertions before import.
Keep these cases separate from the general list, which excludes MDB resources.

The hook changes the description after creation, waits for the new value in
`status.atProvider`, then waits for Ready, Synced, LastAsyncOperation and Test.
This exercises the asynchronous Terraform SDK update after the original
reconcile context has ended (CLOUDMPDEV-5975). Keep the password in
`forProvider` and retain the default management policies, including late
initialization.

The hook explicitly selects the namespaced example's `default` namespace.
Each example uses one host; sharding is not required to trigger this regression.

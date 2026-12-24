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

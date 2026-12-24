# Yandex Cloud Crossplane Provider

`crossplane-provider-yc` is a [Crossplane](https://crossplane.io/) provider that is built
using [Upjet](https://github.com/crossplane/upjet/) code generation tools and exposes XRM-conformant
managed resources for [Yandex Cloud](https://cloud.yandex.com/).

## Getting Started

### Install crossplane-provider-yc

Install crossplane:

```
kubectl create namespace crossplane-system

helm repo add crossplane-stable https://charts.crossplane.io/stable
helm repo update

helm install crossplane --namespace crossplane-system crossplane-stable/crossplane 
```

Check crossplane status:

```
helm list -n crossplane-system

kubectl get all -n crossplane-system
```

Install crossplane CLI:

```shell
curl -sL https://raw.githubusercontent.com/crossplane/crossplane/master/install.sh | sh && \
sudo mv crossplane $(dirname $(which kubectl))
```

Install the provider by using the following command after changing tag to the latest release:


```
crossplane xpkg install provider xpkg.upbound.io/yandexcloud/crossplane-provider-yc:v0.4.1
```

### Setup ProviderConfig

Create service account:

```
yc iam service-account create --name <service-account>
```

Add roles to this service account:

```shell
yc resource-manager folder add-access-binding <folder-id> --role <role>
```

Request key:

```shell
yc iam key create --service-account-id <service-account-id> --output key.json
```

Create k8s secret:

```shell
kubectl create secret generic yc-creds -n "crossplane-system" --from-file=credentials=./key.json
```

Apply example ProviderConfig:

```
kubectl apply -f examples/providerconfig/providerconfig.yaml
```

For Yandex Cloud Kazakhstan, set both endpoints under `spec.credentials`:

```yaml
spec:
  credentials:
    source: Secret
    secretRef:
      namespace: crossplane-system
      name: yc-creds
      key: credentials
    endpoint: api.yandexcloud.kz:443
    storageEndpoint: s3.yandexcloud.kz
```

`storageEndpoint` is supported by legacy and namespaced `ProviderConfig` and
`ClusterProviderConfig`, in both `v1alpha1` and `v1beta1`. If omitted, the
Terraform provider keeps its default `storage.yandexcloud.net` endpoint.

### Manage Compute IAM bindings

The [instance binding](examples/compute/instanceiambinding.yaml) and the bindings
for filesystems, disk placement groups, GPU clusters, images, placement groups,
snapshots and snapshot schedules manage one role on an existing resource.
Use one binding per target and role. To change either, create a new binding.

On first use, include all current members of that role. To take over the role
and replace its membership, set `metadata.annotations["crossplane.io/external-name"]`
to `<resource-id>,<role>`, for example `<instance-id>,viewer`. The provider stores
the identity as `<resource-id>/<role>`. Reconciliation revokes grants omitted from
the managed role. Deleting the binding revokes that role and preserves the
target and its other roles.

### Manage Kubernetes cluster access

Choose one way to manage each role on a cluster, across both API scopes.
The examples use different roles so they can run together.

* [ClusterIAMBinding](examples/kubernetes/clusteriambinding.yaml) manages all
  members of one role. Use one binding per role. On creation, include all
  existing members or import the role to take over its membership.
  Reconciliation revokes omitted grants. Deleting the binding revokes the
  role for all its members.
* [ClusterIAMMember](examples/kubernetes/clusteriammember.yaml) grants a role
  to one subject. Deleting it preserves other members of the role.

Both resources preserve the cluster and its other roles. To change the
cluster, role or individual subject, create a new resource.

To import a grant, set `metadata.annotations["crossplane.io/external-name"]`
to the import key matching `spec.forProvider`. The provider records the state
ID in `status.atProvider.id`. With `LateInitialize` enabled, it also replaces
the import key in the annotation with that ID.

| Resource | Import key | State ID |
|---|---|---|
| ClusterIAMBinding | `<cluster-id>,<role>` | `<cluster-id>/<role>` |
| ClusterIAMMember | `<cluster-id>,<role>,serviceAccount:<id>` | `<cluster-id>/<role>/serviceAccount:<id>` |

### Manage YDB database access

Set `spec.forProvider.databaseId` to the ID of a dedicated or serverless database.
The [binding](examples/ydb/databaseiambinding.yaml) and
[member](examples/ydb/databaseiammember.yaml) examples use different roles
on the same database. Replace `${data.ydbDatabaseId}` with the database ID
or set `YDB_DATABASE_ID` for UpTest.

Choose one management method per database and role across both API scopes.

* Use one `DatabaseIAMBinding` to manage the entire role. Include all existing
  members on creation or explicitly import the role. Reconciliation revokes
  omitted grants. Deleting the binding revokes the role from all its members.
* Use `DatabaseIAMMember` to grant the role to one subject. Deleting the
  membership preserves the grants of other subjects.

The provider waits for unfinished IAM writes before retrying or deleting a
grant. If it loses the response before receiving an operation ID,
`ydb.yandex-cloud.jet.crossplane.io/pending-operation` stays `unconfirmed`.
Check the database IAM operation in Yandex Cloud. Once it has finished or
you have confirmed that YDB never accepted the write, remove only that
annotation to resume reconciliation. Keep
`ydb.yandex-cloud.jet.crossplane.io/pending-grants` so deletion of a failed
binding can clean up attempted additions and preserve prior members.

Both resources preserve the database and other roles. Create a new resource
to change the database, role or individual subject.

For import, set `metadata.annotations["crossplane.io/external-name"]` to the
key matching `spec.forProvider`. The provider stores the ID in `status.atProvider.id`.

| Resource | Import key | State ID |
|---|---|---|
| DatabaseIAMBinding | `<database-id>,<role>` | `<database-id>/<role>` |
| DatabaseIAMMember | `<database-id>,<role>,<type>:<id>` | `<database-id>/<role>/<type>:<id>` |

### Update crossplane-provider-yc

Update provider version on new tag (e.g. v0.4.1):

```
kubectl crossplane update provider crossplane-provider-yc v0.4.1
```

## Useful things

### Reconcile existing resources:

Add existing resource id `metadata.annotations["crossplane.io/external-name"]`

```yaml
metadata:
  annotations:
    crossplane.io/external-name: <cloud-resource-id>
```

To avoid making changes to an existing resouce that needs to be references (folder, subnet, etc.),
add `spec.managementPolicy: ObserveOnly`

```yaml
spec:
  managementPolicy: ObserveOnly
```

### Do not delete external resource with `kubectl delete`

Add `spec.deletionPolicy: Orphan`

```yaml
spec:
  deletionPolicy: Orphan
```

```shell
❯ k explain Folder.spec.deletionPolicy
KIND:     Folder
VERSION:  resourcemanager.yandex-cloud.jet.crossplane.io/v1alpha1

FIELD:    deletionPolicy <string>

DESCRIPTION:
     DeletionPolicy specifies what will happen to the underlying external when
     this managed resource is deleted - either "Delete" or "Orphan" the external
     resource.
```

You can enforce `deletionPolicy: Orphan` with gatekeeper if you need.

## Report a Bug

For filing bugs, suggesting improvements, or requesting new features, please open
an [issue](https://github.com/yandex-cloud/crossplane-provider-yc/issues).

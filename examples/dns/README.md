# DNS zone IAM bindings

A `ZoneIAMBinding` manages **all members of one role** on a DNS zone.
Reconciliation revokes that role from any member missing from the spec,
including grants made outside Crossplane. Deleting the binding revokes the
role from all members. Other roles on the zone are preserved.
To change the role or the resolved zone ID, delete the binding and create
a new one.

The [cluster-scoped example](zoneiambinding.yaml) references the existing
[zone](zone.yaml) and [service account](../iam/serviceaccount.yaml).
The [namespaced example](zoneiambinding-namespaced.yaml) includes its own
network, private zone and service account.

Use either `members` or service account references. Crossplane caches resolved
members by default. To follow changes to the references, set
`policy.resolve: Always` on each `serviceAccountRef` entry.

## Import

Set the `crossplane.io/external-name` annotation to `<dns_zone_id>,<role>`
or `<dns_zone_id>/<role>`. Specify the same zone and role in
`spec.forProvider` and include every member that should keep the role.
For example, to import a binding with one service account, replace the
placeholders with the actual IDs.

```yaml
metadata:
  annotations:
    crossplane.io/external-name: "<dns_zone_id>,dns.viewer"
spec:
  forProvider:
    dnsZoneId: "<dns_zone_id>"
    role: dns.viewer
    members:
      - "serviceAccount:<service_account_id>"
```

Crossplane records the slash-separated ID after reading the binding.
Manage each zone and role pair with a single binding across both scopes.

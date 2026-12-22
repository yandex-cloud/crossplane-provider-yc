# Certificate Manager

Use `cm.yandex-cloud.jet.crossplane.io/v1alpha1` for cluster-scoped resources
and `cm.yandex-cloud.m.jet.crossplane.io/v1alpha1` for namespaced resources.

## Managed certificates

[The cluster example](certificate.yaml) requests a DNS TXT challenge.
[The namespaced example](certificate-namespaced.yaml) starts with CNAME.
Use a domain you control and publish the record from
`status.atProvider.challenges`. Check `status.atProvider.status` for `ISSUED`.
A certificate can be ready for reconciliation while domain validation is pending.
You can switch between CNAME and TXT on the same certificate. Switching
between DNS and HTTP validation requires a new certificate.

To import an existing managed certificate, set the `crossplane.io/external-name`
annotation to its ID. Supply its name, domains and the desired
`managed[0].challengeType` (`DNS_TXT`, `DNS_CNAME` or `HTTP`).
The certificate type and managed domains must match the existing certificate.
Domain order, letter case and a trailing dot do not affect the comparison.

## Self-managed certificates

Store the private key in a Kubernetes Secret. For a namespaced Certificate,
create the Secret in the same namespace and use the following fields in
`spec.forProvider`. For a cluster-scoped Certificate, also specify
`privateKeySecretRef.namespace`.

```yaml
name: example-upload
selfManaged:
  - certificate: |
      -----BEGIN CERTIFICATE-----
      ...replace with your PEM certificate and chain...
      -----END CERTIFICATE-----
    privateKeySecretRef:
      name: example-tls
      key: tls.key
```

For import, provide the certificate ID, the full PEM chain and a matching
key in the Secret. Crossplane checks the issuer, serial number, subject and
validity dates without downloading the private key from Certificate Manager.
Use a unique serial number for each certificate from the same issuer. A
replacement with identical public metadata cannot be distinguished on import.

## Access to a certificate

[CertificateIAMBinding](certificateiambinding.yaml) owns **all members of one role**.
Reconciliation removes unlisted members, including grants made outside Crossplane.
Use [CertificateIAMMember](certificateiammember.yaml) for individual grants.
Use different roles when both resources target the same certificate.
Update the member list to change who has the role. To change the role or
the resolved certificate ID, delete the binding and create a new one.

Choose either `certificateId` or `certificateIdRef`. To import a binding, set
`crossplane.io/external-name` to `<certificate_id>,<role>` or
`<certificate_id>/<role>` and provide the matching certificate and role in
`spec.forProvider`. Crossplane stores the slash-separated ID after reading the role.

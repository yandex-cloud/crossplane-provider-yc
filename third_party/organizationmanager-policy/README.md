# Organization Manager policy client

These files come unchanged from the [Terraform provider v0.268.0](https://github.com/yandex-cloud/terraform-provider-yandex/tree/v0.268.0/vendor/github.com/yandex-cloud/go-sdk/v2/services/organizationmanager/v1/policy).
The provider's own tests import this client. Go loads those tests during
`go mod tidy`, but the public Go SDK v2.199.0 does not contain the package.

Once the public SDK includes this package, remove the local replacement
and this directory, upgrade the SDK and run `go mod tidy`.

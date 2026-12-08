# Terraform Provider for Scion

Use `mumme-it/scion` to manage [Scion Hub](https://github.com/GoogleCloudPlatform/scion) configuration with Terraform. The provider covers projects, GitHub triggers, webhook endpoints, templates, and access rules. See the [coverage matrix](docs/provider-coverage.md) for available resources, data sources, and actions.

## Requirements

- A Scion Hub that implements the verified API contract for [Scion `v0.4.0`](https://github.com/GoogleCloudPlatform/scion/releases/tag/v0.4.0).
- Terraform 1.11 or later. Terraform actions require Terraform 1.14 or later.
- A Scion credential with permissions for the target project and the features you use.

## Installation

Choose a [provider release](https://github.com/Mumme-IT/terraform-provider-scion/releases) that matches your Scion version. The example pins stable `0.4.0` and works once that version is available in the Terraform Registry.

```hcl
terraform {
  required_version = ">= 1.11"

  required_providers {
    scion = {
      source  = "mumme-it/scion"
      version = "= 0.4.0"
    }
  }
}

provider "scion" {}
```

Set `SCION_ENDPOINT` to the Hub's HTTPS base URL without `/api/v1`. Set `SCION_TOKEN` through a protected environment or your CI secret store. Do not put the token in Terraform configuration or `*.tfvars` files.

Run `terraform init` and `terraform validate` in your Terraform working directory. To use a prerelease, pin `= 0.4.0-<full-provider-commit-sha>` instead. If that version is not available in the Registry, [install it from a local Terraform mirror](docs/releasing.md#testrelease-erstellen).

## Examples and documentation

- [GitHub pull request label trigger](examples/github-pr-label/README.md): Start an agent when an allowed GitHub user adds a specific label. The example uses an existing project, GitHub App installation, and agent template.
- [Provider overview](docs/index.md), [API compatibility](docs/compatibility.md), and [coverage matrix](docs/provider-coverage.md).
- [Local checks](docs/provider-coverage.md#lokale-prüfung-und-pflege-der-matrix) and [release process](docs/releasing.md).

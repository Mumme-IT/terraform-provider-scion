---
page_title: "Scion Provider"
description: |-
  The Scion provider manages Scion Hub configuration with Terraform.
---

# Scion Provider

The Scion provider manages projects, GitHub triggers, webhook endpoints, and other Scion Hub configuration. Provider version `0.4.0` uses the Scion `v0.4.0` API contract. It requires Terraform Core 1.11 or later. Terraform Actions require Core 1.14 or later.

```terraform
terraform {
  required_providers {
    scion = {
      source  = "mumme-it/scion"
      version = "0.4.0"
    }
  }
}

provider "scion" {}
```

Set `SCION_ENDPOINT` to the Hub's HTTPS address without `/api/v1`. Supply `SCION_TOKEN` through a protected environment. The token's permissions determine which projects and features the provider can manage.

A GitHub trigger requires a configured GitHub App, an installation, a project, and an agent template. The [PR label example](https://github.com/Mumme-IT/terraform-provider-scion/tree/main/examples/github-pr-label) uses these existing objects and manages the trigger.

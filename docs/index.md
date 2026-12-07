---
page_title: "Scion Provider"
description: |-
  Der Scion-Provider verwaltet die Konfiguration eines Scion Hub mit Terraform.
---

# Scion Provider

Der Scion-Provider verwaltet unter anderem Projekte, GitHub-Trigger und Webhook-Endpunkte. Die Provider-Version `0.4.0` verwendet den API-Vertrag von Scion `v0.4.0`. Terraform Core 1.11 oder neuer ist erforderlich. Terraform Actions benötigen Core 1.14 oder neuer.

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

Setze `SCION_ENDPOINT` auf die HTTPS-Adresse des Hub ohne `/api/v1`. Stelle `SCION_TOKEN` über die geschützte Umgebung bereit. Die Rechte des Credentials begrenzen, welche Projekte und Funktionen der Provider verwalten kann.

Ein GitHub-Trigger setzt eine konfigurierte GitHub App, ihre Installation, ein Projekt und ein Agent-Template voraus. Das [PR-Label-Beispiel](https://github.com/Mumme-IT/terraform-provider-scion/tree/main/examples/github-pr-label) verwendet diese vorhandenen Objekte und verwaltet den Trigger.

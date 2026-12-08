# Terraform Provider für Scion

Der Provider `mumme-it/scion` verwaltet die Konfiguration eines [Scion Hub](https://github.com/GoogleCloudPlatform/scion) mit Terraform. Dazu gehören Projekte, GitHub-Trigger, Webhook-Endpunkte, Vorlagen und Zugriffsregeln. Die [Abdeckungsmatrix](docs/provider-coverage.md) zeigt, welche Funktionen als Ressourcen, Datenquellen oder Actions verfügbar sind.

## Voraussetzungen

- Ein Scion Hub mit dem geprüften API-Vertrag von [Scion `v0.4.0`](https://github.com/GoogleCloudPlatform/scion/releases/tag/v0.4.0).
- Terraform 1.11 oder neuer. Für Terraform Actions ist mindestens Terraform 1.14 erforderlich.
- Ein Scion-Credential mit den nötigen Rechten für das Zielprojekt und die verwendeten Funktionen.

## Installation

Wähle ein [GitHub-Release](https://github.com/Mumme-IT/terraform-provider-scion/releases) passend zur Scion-Version. Das Beispiel zeigt die Versionsbindung für das Stable-Release `0.4.0`, sobald es veröffentlicht ist.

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

Setze `SCION_ENDPOINT` auf die HTTPS-Basisadresse des Hub ohne `/api/v1`. Stelle `SCION_TOKEN` über eine geschützte Umgebung oder den Secret Store deiner CI bereit. Schreibe das Token nicht in Terraform-Dateien oder `*.tfvars`.

Führe `terraform init` und `terraform validate` im Terraform-Arbeitsverzeichnis aus. Für ein Testrelease ersetze die Versionsbindung durch `= 0.4.0-<vollständiger-provider-commit-sha>`. Falls das Testrelease noch nicht in der Registry verfügbar ist, folge der [Anleitung für einen lokalen Terraform-Mirror](docs/releasing.md#testrelease-erstellen).

## Beispiele und Dokumentation

- [GitHub-Trigger für ein PR-Label](examples/github-pr-label/README.md): Startet einen Agenten, wenn ein freigegebener GitHub-Sender ein bestimmtes Label hinzufügt. Das Beispiel verwendet ein vorhandenes Projekt, eine GitHub-App-Installation und ein Agent-Template.
- [Provider-Übersicht](docs/index.md), [API-Kompatibilität](docs/compatibility.md) und [Abdeckungsmatrix](docs/provider-coverage.md).
- [Lokale Prüfungen](docs/provider-coverage.md#lokale-prüfung-und-pflege-der-matrix) und [Veröffentlichungsablauf](docs/releasing.md).

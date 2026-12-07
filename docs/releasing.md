# Provider veröffentlichen

Der Provider verwendet dieselbe Versionsnummer wie das verifizierte Scion-Stable-Release. Für Scion `v0.4.0` ist das Provider-Tag `v0.4.0`; die Terraform Registry zeigt `0.4.0`. Das Profil unter [`.github/scion-release.json`](../.github/scion-release.json) bindet das Tag an den überprüften Scion-Commit. Prüfe bei jeder neuen Stable-Version zuerst den API-Vertrag und aktualisiere diese Datei zusammen mit dem Nachweis in [der Kompatibilitätsmatrix](compatibility.md). Der Workflow veröffentlicht kein ungeprüftes Upstream-Release automatisch.

## Einmalige Einrichtung

1. Verwende das öffentliche Repository `Mumme-IT/terraform-provider-scion`. Die [Terraform Registry](https://developer.hashicorp.com/terraform/registry/providers/publishing#writing-a-provider) verlangt `terraform-provider-<name>` als Repository-Namen.
2. Verwende einen eigenen RSA-GPG-Schlüssel für Provider-Releases. Hinterlege den ASCII-armierten **privaten** Schlüssel als [Actions-Secret](https://github.com/Mumme-IT/terraform-provider-scion/settings/secrets/actions) `GPG_PRIVATE_KEY`. Hinterlege die zugehörige Passphrase als `PASSPHRASE`, wenn der Schlüssel geschützt ist. GitHub Actions stellt `GITHUB_TOKEN` selbst bereit.
3. Hinterlege den **öffentlichen** GPG-Schlüssel bei den [Signing Keys der Terraform Registry](https://registry.terraform.io/settings/gpg-keys) für `mumme-it`. Dafür ist ein GitHub-Konto mit der nötigen Berechtigung für die Organisation erforderlich.

Mit der GitHub CLI lässt sich das Secret setzen, ohne den privaten Schlüssel in eine Datei zu schreiben. Setze `FINGERPRINT` auf den Fingerabdruck des Release-Schlüssels:

```sh
gpg --armor --export-secret-keys "$FINGERPRINT" |
  gh secret set GPG_PRIVATE_KEY --repo Mumme-IT/terraform-provider-scion
gh secret set PASSPHRASE --repo Mumme-IT/terraform-provider-scion
```

Der zweite Befehl fragt die Passphrase interaktiv ab. Überspringe ihn, wenn der Schlüssel keine Passphrase hat. Exportiere für die Registry ausschließlich den Public Key mit `gpg --armor --export "$FINGERPRINT"`.

## Testrelease erstellen

Erstelle ein Test-Tag auf einem Commit von `main`. Verwende den vollständigen SHA des **Provider-Commits**, nicht den SHA von Scion:

```sh
git fetch origin main
commit=$(git rev-parse origin/main)
test_tag="v0.4.0-$commit"
git tag -a "$test_tag" "$commit" -m "Terraform Provider test release $test_tag"
git push origin "refs/tags/$test_tag"
```

Der [Release-Workflow](../.github/workflows/release.yml) vergleicht die Basisversion mit Scions veröffentlichtem Stable-Release und dem verifizierten Scion-Commit. Er führt die lokalen Provider-Tests mit Terraform 1.11.4 und 1.14.9 aus. Nach erfolgreichen Tests baut GoReleaser die ZIP-Dateien für Linux, macOS und Windows, signiert die SHA-256-Prüfsummen und veröffentlicht die Assets mit dem Protokoll-6-Manifest auf GitHub.

GitHub markiert das Testrelease als **Pre-release** und zeigt es nicht als „Latest“ an. Die [Terraform Registry unterstützt Prereleases](https://developer.hashicorp.com/terraform/registry/providers/publishing#creating-a-github-release). Terraform wählt das Testrelease nur mit der genauen Versionsbindung `version = "= 0.4.0-<provider-commit-hash>"` aus. Ersetze den Platzhalter durch den vollständigen SHA.

Sobald ein GitHub-Release verfügbar ist, wähle einmal [Publish Provider](https://registry.terraform.io/publish/provider) und das Repository `Mumme-IT/terraform-provider-scion`. Die Registry richtet den Release-Webhook ein und übernimmt spätere Releases darüber. Die Veröffentlichung benötigt keinen separaten Registry-Token in GitHub Actions.

Wenn das Testrelease noch nicht in der [Registry-API](https://registry.terraform.io/v1/providers/mumme-it/scion/versions) erscheint, verwende das passende GitHub-ZIP über einen [lokalen Terraform-Mirror](https://developer.hashicorp.com/terraform/cli/config/config-file#filesystem_mirror). Prüfe ZIP-Prüfsumme und GPG-Signatur mit dem erwarteten Signaturschlüssel. Lege das ZIP mit unverändertem Dateinamen unter `<mirror>/registry.terraform.io/mumme-it/scion/` ab. Verwende für ein separates Testprojekt eine eigene Terraform-CLI-Konfiguration:

```hcl
provider_installation {
  filesystem_mirror {
    path    = "/absoluter/pfad/zum/mirror"
    include = ["registry.terraform.io/mumme-it/scion"]
  }
  direct {
    exclude = ["registry.terraform.io/mumme-it/scion"]
  }
}
```

Wähle die Datei über `TF_CLI_CONFIG_FILE` und führe `terraform init` aus. Behalte die genaue Testversion in `required_providers` bei.

## Getesteten Commit stabil veröffentlichen

Setze nach der Abnahme ein separates Stable-Tag auf **denselben** Commit wie das veröffentlichte Testrelease. Verwende den SHA des getesteten Releases, auch wenn `main` inzwischen weiter ist:

```sh
test_tag='v0.4.0-<getesteter-provider-commit>'
git fetch origin --tags
commit=$(git rev-parse "refs/tags/${test_tag}^{commit}")
git tag -a v0.4.0 "$commit" -m "Terraform Provider for Scion v0.4.0"
git push origin refs/tags/v0.4.0
```

Die CI blockiert Stable, wenn das zugehörige Test-Tag fehlt, auf einen anderen Commit zeigt oder kein veröffentlichtes GitHub-Pre-release hat. Der Push des Stable-Tags ist die ausdrückliche Freigabe. Die CI baut neue Artefakte mit Versionsnummer `0.4.0` aus demselben Quellstand. Ändere das Testrelease oder seine Dateien nicht nachträglich. Prüfe, dass `0.4.0` in der Registry erscheint und `terraform init` mit genau dieser Version funktioniert.

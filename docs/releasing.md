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

## Release erstellen

Erstelle das Tag auf dem geprüften Commit von `main` und pushe nur dieses Tag:

```sh
git tag -a v0.4.0 -m "Terraform Provider for Scion v0.4.0"
git push origin refs/tags/v0.4.0
```

Der [Release-Workflow](../.github/workflows/release.yml) vergleicht das Tag mit Scions veröffentlichtem Stable-Release und dem verifizierten Commit. Er führt die lokalen Provider-Tests mit Terraform 1.11.4 und 1.14.9 aus. Nach erfolgreichen Tests baut GoReleaser die ZIP-Dateien für Linux, macOS und Windows, signiert die SHA-256-Prüfsummen und veröffentlicht die Assets mit dem Protokoll-6-Manifest auf GitHub.

Wähle nach dem ersten erfolgreich veröffentlichten GitHub-Release einmal [Publish Provider](https://registry.terraform.io/publish/provider). Wähle das Repository in der Organisation `Mumme-IT` aus. Die Registry richtet den Release-Webhook ein und übernimmt spätere Releases darüber. Die Veröffentlichung benötigt keinen separaten Registry-Token in GitHub Actions.

Prüfe anschließend, dass die Version in der [Registry-API](https://registry.terraform.io/v1/providers/mumme-it/scion/versions) erscheint und ein `terraform init` mit genau dieser Version funktioniert. Ersetze die Dateien eines bereits veröffentlichten Releases nicht. Das ändert die Prüfsummen für bestehende Lock-Dateien.

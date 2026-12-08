<a name="provider-veröffentlichen"></a>

# Release the provider

The provider uses the same version number as the verified stable Scion release. For Scion `v0.4.0`, the provider tag is `v0.4.0`, and the Terraform Registry displays `0.4.0`. [`.github/scion-release.json`](../.github/scion-release.json) binds the tag to the verified Scion commit. For each new stable version, verify the API contract first. Then update the file and record the evidence in the [compatibility matrix](compatibility.md). The workflow does not automatically publish a provider release for an unverified upstream release.

<a name="einmalige-einrichtung"></a>

## One-time setup

1. Use the public repository `Mumme-IT/terraform-provider-scion`. The [Terraform Registry](https://developer.hashicorp.com/terraform/registry/providers/publishing#writing-a-provider) requires the repository name to follow the `terraform-provider-<name>` format.
2. Use a dedicated RSA GPG key for provider releases. Store the ASCII-armored **private** key as the `GPG_PRIVATE_KEY` [Actions secret](https://github.com/Mumme-IT/terraform-provider-scion/settings/secrets/actions). If the key is protected, store its passphrase as `PASSPHRASE`. GitHub Actions supplies `GITHUB_TOKEN` automatically.
3. Add the **public** GPG key to the [Terraform Registry signing keys](https://registry.terraform.io/settings/gpg-keys) for `mumme-it`. This requires a GitHub account with permission for the organization.

The GitHub CLI can set the secret without writing the private key to a file. Set `FINGERPRINT` to the release key fingerprint:

```sh
gpg --armor --export-secret-keys "$FINGERPRINT" |
  gh secret set GPG_PRIVATE_KEY --repo Mumme-IT/terraform-provider-scion
gh secret set PASSPHRASE --repo Mumme-IT/terraform-provider-scion
```

The second command prompts for the passphrase. Skip it if the key has no passphrase. For the Registry, export only the public key with `gpg --armor --export "$FINGERPRINT"`.

<a name="testrelease-erstellen"></a>

## Create a test release

Create a test tag on a commit from `main`. Use the full **provider commit** SHA, not the Scion commit SHA:

```sh
git fetch origin main
commit=$(git rev-parse origin/main)
test_tag="v0.4.0-$commit"
git tag -a "$test_tag" "$commit" -m "Terraform Provider test release $test_tag"
git push origin "refs/tags/$test_tag"
```

The [release workflow](../.github/workflows/release.yml) checks the base version against Scion's published stable release and verified commit. It runs the local provider tests with Terraform 1.11.4 and 1.14.9. After the tests pass, GoReleaser builds ZIP files for Linux, macOS, and Windows. It signs the SHA-256 checksums and publishes the assets with the protocol 6 manifest on GitHub.

GitHub marks the test release as a **pre-release** and does not display it as the latest release. The [Terraform Registry supports prereleases](https://developer.hashicorp.com/terraform/registry/providers/publishing#creating-a-github-release). Select the test release with the exact version constraint `version = "= 0.4.0-<provider-commit-hash>"`. Replace the placeholder with the full SHA.

Once a GitHub release is available, select [Publish Provider](https://registry.terraform.io/publish/provider) and choose `Mumme-IT/terraform-provider-scion`. This is a one-time step. The Registry sets up a release webhook and imports later releases through it. Publishing does not need a separate Registry token in GitHub Actions.

If the test release is not yet listed by the [Registry API](https://registry.terraform.io/v1/providers/mumme-it/scion/versions), use the matching GitHub ZIP through a [local Terraform mirror](https://developer.hashicorp.com/terraform/cli/config/config-file#filesystem_mirror). Verify the ZIP checksum and verify the GPG signature with the expected signing key. Keep the original ZIP filename and place it under `<mirror>/registry.terraform.io/mumme-it/scion/`. Use a separate Terraform CLI configuration for the test project:

```hcl
provider_installation {
  filesystem_mirror {
    path    = "/absolute/path/to/mirror"
    include = ["registry.terraform.io/mumme-it/scion"]
  }
  direct {
    exclude = ["registry.terraform.io/mumme-it/scion"]
  }
}
```

Select the file with `TF_CLI_CONFIG_FILE` and run `terraform init`. Keep the exact test version in `required_providers`.

<a name="getesteten-commit-stabil-veröffentlichen"></a>

## Publish the tested commit as stable

After acceptance, create a separate stable tag on the **same** commit as the published test release. Use the tested release's SHA even if `main` has moved on:

```sh
test_tag='v0.4.0-<tested-provider-commit>'
git fetch origin --tags
commit=$(git rev-parse "refs/tags/${test_tag}^{commit}")
git tag -a v0.4.0 "$commit" -m "Terraform Provider for Scion v0.4.0"
git push origin refs/tags/v0.4.0
```

CI blocks the stable release if the matching test tag is missing, points to another commit, or has no published GitHub prerelease. Pushing the stable tag explicitly approves the release. CI builds new artifacts for version `0.4.0` from the same source commit. Do not modify the test release or its files afterward. Check that `0.4.0` appears in the Registry and that `terraform init` works with that exact version.

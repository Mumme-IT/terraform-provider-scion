# Scion Env and Secret contract (K01)

The resources follow Scion `8333e761f381d4baa0ea8019712aa76ec97ea03d`
(`v0.4.0-preview.6`). `scion_env_var` manages only plain, non-empty values.
Terraform stores these values in state. Use `scion_secret` for secret values.
`scion_env_vars` lists visible plain variables and omits masked entries.
`scion_secret_metadata` lists visible secret metadata and never returns values.

| Scope | Item API prefix | Import ID |
|---|---|---|
| `hub` | `/api/v1/{env,secrets}/{key}` with `scope=hub` | `hub/key` |
| `user` | `/api/v1/{env,secrets}/{key}` with `scope=user` | `user/userUUID/key` |
| `project` | `/api/v1/projects/{uuid}/{env,secrets}/{key}` | `project/projectUUID/key` |
| `broker` | `/api/v1/runtime-brokers/{uuid}/{env,secrets}/{key}` | `broker/brokerUUID/key` |

Use the literal key in Terraform configuration and a percent-encoded UTF-8
segment in the import ID. For example, `key = "a%?"` imports as `hub/a%25%3F`.
The flat Hub and user handlers use the first decoded path component, so the
provider rejects slash-containing keys in those scopes. It also rejects dot or
empty path components and reserved Scion and integration namespaces.

The Hub and user handlers require an interactive or dev credential. The Hub
item handlers also require an unscoped local administrator. The provider checks
the current user before using the implicit user scope. The project handlers
accept appropriately scoped user access tokens. Broker writes require an
interactive or dev credential for a local user. Refresh and mutation keep the
same API base, user, scope, and record identity.

## Writes and ownership

Set `local_secret_storage = true` only after verifying that the Hub uses its
encrypted local secret backend. This is an operator assertion. The scoped API
does not verify the active backend. Do not change the Hub's backend while these
resources own keys. Secret Manager sanitizes key names and deletes both current
and legacy names; that API does not provide key isolation for arbitrary keys.
This restriction also applies to Env writes because their handlers can delete
an underlying secret. Metadata data sources do not require the assertion.

Use one writer per scope and key, including out-of-band writes. The Hub does
not offer conditional create, update, or delete for these endpoints. The
provider checks existing identity, checks for a same-key secret before any
Env mutation, and compares observable state before changing an existing
record. Those checks cannot close the race between the check and the write.
On an uncertain write, check the exact record before attempting another
apply. The provider never retries a write on its own.

An existing record requires explicit import. Import reads the record without
writing, and does not assert local storage. Once the operator verifies storage,
apply `local_secret_storage = true` to opt in to writes. An imported secret
with matching metadata needs neither a value nor a version signal.
An ambiguous 404 keeps existing state. The secret item endpoint masks internal
records as missing, so a missing secret on refresh also keeps prior state and
requires operator reconciliation. An authorized DELETE must return HTTP 204
to confirm removal of a secret.

## Supply the write-only value

Use Terraform 1.11 or newer. Supply the value through an ephemeral, sensitive
variable from your secret manager. Do not put secret literals in Terraform
source or `.tfvars` files. Saved plans can retain configuration source.

```hcl
variable "secret_value" {
  type      = string
  ephemeral = true
  sensitive = true
}

resource "scion_secret" "example" {
  scope                = "project"
  scope_id             = var.project_id
  key                  = "EXAMPLE"
  description          = "Credential used by the example agents."
  local_secret_storage = true
  value_wo             = var.secret_value
  value_wo_version     = 1
}
```

Increase `value_wo_version` and supply `value_wo` to write the value once.
Changing only metadata uses PATCH and does not retrieve the write-only input.
An imported secret starts with no version signal; set its first positive
signal only when you want to rotate it. The optional `remote_version` is
the Hub record version and can change on metadata edits. It can also be absent.
`value_drift` stays `unknown`: neither an unchanged nor an incremented
record version proves plaintext equality.

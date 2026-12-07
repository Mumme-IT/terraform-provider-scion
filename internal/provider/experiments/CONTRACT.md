# Experiment override state binding

`scion_experiment_override` keeps the public ID and import format `hub/name`.
Create and import record the normalized Hub API endpoint fingerprint and a
fingerprint of the principal kind and stable ID returned by `GET /auth/me`.
The resource stores neither the raw principal ID nor the credential.

Refresh, update, and destroy verify the recorded endpoint before contacting
the Hub. They then verify the principal before reading or writing experiment
settings. Apply performs these checks even with `-refresh=false` or a saved
plan. The Hub still checks `hub.experiments.update` on reads and writes,
and the section revision on writes. Destroy clears only the named override.

The plan modifier checks the recorded endpoint without calling the Hub. New
instance plans record the configured endpoint when known. Create checks that
endpoint before making any HTTP request, including when a saved plan creates
a replacement before destroying the old instance. Regenerate plans saved
with a provider version that did not pin the endpoint. Terraform can resolve
an unknown fingerprint during apply, so those plans cannot prove the original
endpoint.

The pinned Hub accepts interactive user sessions, Hub-scoped user access
tokens, and development credentials on the experiment route. Its `/auth/me`
route reports these identities without requiring broader permissions or an
administrator role. Rotating a token or switching between an interactive
session and a Hub-scoped token for the same user preserves the binding. The
development principal represents the Hub's shared development identity.
If `/auth/me` is unavailable or cannot prove a supported principal, the
resource stops before accessing experiment settings. The endpoint fingerprint
cannot detect a backend replacement behind the same URL that reports the same
principal.

## Migrate an existing state

An entry without both fingerprints cannot prove its original scope. Terraform
will not bind it automatically. Verify the original Hub, principal, and
explicit override independently. Back up the state and confirm that the
resource configuration selects the verified Hub and principal. Then remove
only that state entry and re-import it:

```shell
terraform state rm scion_experiment_override.example
terraform import scion_experiment_override.example hub/web.agent_edit
terraform plan
```

Replace the example resource address and experiment name with the original
values. Do not apply between removing the state entry and re-importing it.
If you cannot verify the original scope, keep the state and resolve the
missing information before re-importing.

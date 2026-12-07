# `scion_project_provider`: Hub and principal binding

The resource records fingerprints of the normalized Hub API base and the
authenticated principal when it creates or imports a link. It checks the
endpoint before any Hub request for an existing link or a planned create.
The [pinned Hub's self-profile route][profile] needs no new permission or
token selector, including for project-scoped user access tokens. The resource
uses the principal kind and ID returned by that route. It does not derive
the current principal from `linked_by`, which identifies the link's creator.

A plan fixes the Hub for new links. Terraform can report a changed Hub as
an inconsistent final plan for `hub_fingerprint`. A new link records its
principal at creation, not when Terraform plans the create.

A renewed token works if the Hub confirms the same principal and authorizes
the operation. If the Hub cannot confirm the principal, the resource stops
before any project link request. Identity confirmation does not prove
permission or broker-side consent. The endpoint fingerprint does not detect
replacement of the Hub behind the same API base.

The resource refuses to refresh or unlink state without both fingerprints.
It does not bind that state to the current Hub or principal. Verify the
original Hub, intended principal, and exact project/broker link before
removing the old state entry and importing the link again as
`projectUUID/brokerUUID`. Import does not write to the Hub. Discard any
plans made against the old state.

Keep refresh enabled when replacing a tainted link. Terraform can omit
tainted state when it asks the provider to plan a replacement. Without
refresh, Terraform can then plan a new link before it checks the old link.
The resource still verifies the old link's binding before it unlinks it.

Creation still requires project update rights and broker-side consent, and
the first link can set the project's default runtime broker. Destroy unlinks
only that project's broker association and does not reset the default. The
Hub has no conditional link writes, so a change can race with the preflight
read. Use one writer per link.

[profile]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/authzop/catalog_identity.go#L1609-L1633

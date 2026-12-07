# Webhook trigger integration contract

This synthetic TLS contract targets Scion baseline `8333e761f381d4baa0ea8019712aa76ec97ea03d`. It does not replay a real delivery or use a real credential.

1. `POST /api/v1/projects/{projectId}/triggers` accepts `create` and returns `201`, `ETag: "1"` and `active`.
2. `GET /api/v1/projects/{projectId}/triggers/{triggerId}` returns `200`, `ETag: "1"` and `active`.
3. `DELETE /api/v1/projects/{projectId}/webhook-endpoints/{endpointId}` returns `204`.
4. The same trigger GET returns `200`, `ETag: "1"` and `sourceDeleted`. The source UUID and authorization revision do not change.

The trigger test must reject calls to `/hooks/{id}`, GitHub readiness routes and the trigger `resume` route. The endpoint provider reads the endpoint's metadata before deletion. The trigger provider refreshes the trigger directly, even when the endpoint no longer exists.

## Proposed addition after T04 and G06

- Extend `internal/provider/trigger/wire.go` to accept two source shapes: `github` with an empty ID, and `webhook` with a canonical endpoint UUID. Keep GitHub preset metadata on GitHub sources only. Preserve the existing restrictions on match rules and actions unless G06 changes them.
- Set the omitted `dispatch_agent` GitHub credential mode by source. GitHub keeps `installation`. Webhook uses `user_preferred`, matching the pinned Hub's non-GitHub default. Preserve explicit valid modes and the Hub's returned value.
- Update the trigger source schema description and validation. Users can pass `scion_webhook_endpoint.example.id` as `source.id`. Allow the unknown UUID at plan time when it comes from a new endpoint resource. Retain the current trigger identity and import convention.
- Pass the source through ordinary trigger create and revision-aware update. The Hub validates endpoint visibility, project, active state and replay protection. Skip GitHub-only authorization checks for webhook sources. If source changes are allowed by the trigger resource, preserve its existing optimistic concurrency safeguards.
- Keep `status` and `status_reason` observed. On refresh, keep the trigger in state with `paused` and `source_deleted`. Do not resume or recreate it. Use the fixture in a protocol-level resource test after the source support lands.

The pinned Hub's `handlers_triggers.go` resolves webhook sources during authoring. `action_dispatch_agent.go` applies the source-specific credential default. `pkg/store/entadapter/trigger_store.go` records the pause as part of endpoint deletion and leaves the trigger revision unchanged.

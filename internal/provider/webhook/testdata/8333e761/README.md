# Webhook trigger integration contract

This synthetic TLS contract targets Scion baseline `8333e761f381d4baa0ea8019712aa76ec97ea03d`. It does not replay a real delivery or use a real credential.

1. `POST /api/v1/projects/{projectId}/triggers` accepts `create` and returns `201`, `ETag: "1"` and `active`.
2. `GET /api/v1/projects/{projectId}/triggers/{triggerId}` returns `200`, `ETag: "1"` and `active`.
3. `DELETE /api/v1/projects/{projectId}/webhook-endpoints/{endpointId}` returns `204`.
4. The same trigger GET returns `200`, `ETag: "1"` and `sourceDeleted`. The source UUID and authorization revision do not change.

The trigger test must reject calls to `/hooks/{id}`, GitHub readiness routes and the trigger `resume` route. The endpoint provider reads the endpoint's metadata before deletion. The trigger provider refreshes the trigger directly, even when the endpoint no longer exists.

## Provider integration

The trigger resource accepts `github` with an empty ID or `webhook` with a canonical endpoint UUID. GitHub preset metadata is only valid on GitHub triggers. When omitted, the dispatch credential mode defaults to `installation` for GitHub and `user_preferred` for webhook.

Users can pass `scion_webhook_endpoint.example.id` as `source.id`. Changing the webhook endpoint UUID uses the trigger's revision-checked update. Changing the source kind requires replacement. The Hub validates endpoint visibility, project, active state and replay protection.

`TestTerraformWebhookTriggerLifecycle` applies both resources over TLS, removes the endpoint and refreshes the trigger. Refresh keeps the trigger in state with `paused` and `source_deleted`. It makes no resume or ingress request.

The pinned Hub's `handlers_triggers.go` resolves webhook sources during authoring. `action_dispatch_agent.go` applies the source-specific credential default. `pkg/store/entadapter/trigger_store.go` records the pause as part of endpoint deletion and leaves the trigger revision unchanged.

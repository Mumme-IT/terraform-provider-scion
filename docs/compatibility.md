<a name="scion-versionsmatrix-u01-offline"></a>

# Scion version matrix: U01 (offline)

The baseline is Scion **[`v0.4.0`][stable-release]** at [`8333e761f381d4baa0ea8019712aa76ec97ea03d`][basis].
The comparison applies exclusively to [`121a72072bdd650713b7950f142608e42efd844e`][vergleich], not to `main` or Nightly.
The profile under [`internal/compatibility`](../internal/compatibility) describes source findings. The provider does not use it.
`P` stands for `/api/v1/projects/{projectId}`.

<a name="prüfung-der-stable-version"></a>

## Stable release verification

On December 7, 2026, Scion published `v0.4.0-preview.6` unchanged as `v0.4.0`. Both Git tags point to the same commit. The [GitHub comparison][stable-compare] reports `identical`, zero commits, and zero changed files. Routes, handlers, DTOs, authorization, experiment defaults, and CEL v2 are unchanged, including the GitHub PR label preset, sender filter, and trigger CRUD. Switching tags requires no provider code change or Terraform state migration. See the [release notes][stable-notes].

The published Linux/amd64 archive matches the SHA-256 digest of [Release-Assets][stable-release]. `go version -m` shows the expected Scion commit, `vcs.modified=false` and the version value `v0.4.0`. The version identifier can change the automatically recognized [Updater channel][version-channel] and the [Default agent image tag][version-image]. It does not change the API contract of the provider.

In the official source archive for `v0.4.0`, the Go tests passed in `pkg/hub/trigger/github`, `pkg/triggerrule` and `pkg/hub/authzop`. These tests include GitHub presets, CEL rules and the assignment of routes to authorization operations. The build proof applies to the tested artifact. A specific hub requires a separate live acceptance.

<a name="vergleich-der-api-verträge"></a>

## API contract comparison

| Contract | Baseline | Comparison commit |
| --- | --- | --- |
| CEL environment | [v2][cel2]: `event` and `trigger` are `map(string, dyn)`. | [v3][cel3]: `event` is `trigger.Event`; `trigger` remains dynamic. `event.attributes` and `event.lists` remain maps with typed values. |
| Preset gate | List and compile require `hub.triggers` and `hub.github_triggers`. Otherwise, authenticated callers receive `404 route not found`. [Router][preset2] · [Gate][preset2-gate] | At least one preset source must pass its gate. If all are closed, the response remains `404`. If only Jira is enabled, `GET …?source=github` returns `200 []`, and GitHub compile returns `400` with the field error `unknown_preset`. Compile accepts `project_id` and checks project access. [Gate][preset3-gate] · [Handler][preset3] · [Jira test][preset-test] |
| Chat source | No trigger source type `chat`. Already registered communication routes are no proof of this. | `hub.triggers` and `hub.chat_triggers`; Discussion binding and source authorization remain necessary. Typed `event.message`, `event.actor` and `event.target` are from projected chat facts. [Source][chat] · [Activation][activation3] |
| `includeAgentMessages` | No field in the trigger DTO. | Boolean on create; `*bool` on PATCH (`false` is explicit, omission leaves it unchanged); readback omits `false`. Before CEL evaluation, the default chat filter excludes all origins except `user` and `bridge`, including empty and unknown origins. [DTO][agent-messages] · [PATCH][agent-messages-patch] · [Readback][agent-messages-response] · [Filter][agent-messages-filter] |
| `message.offline: "start"` | Only `skip` and `queue`; `start` is rejected as `400 invalid_value`. [Validation][offline2] | `start` demands a literal `template` and rejects `queueTtlSeconds` unequal `0`. The trigger fallback can dispatch when the target is missing, deleted or stopped. Ongoing targets receive the normal message; suspended targets continue to follow the wake contract. Examine source and dispatch rights additionally. [Validation][offline3] · [Implementation][offline-action] · [Tests][offline-oracle] |
| Jira integration (O03) | Hub site, service accounts and link overview at `/api/v1/jira`; project link, bindings and Verify at `P/jira`. Gate: `hub.jira_integration`. [Hub router][admin2] · [Project router][jira-project2] | Same administrative routes and the same gate. [Hub router][jira-admin3] · [Project router][jira-project3] |
| Jira triggers and ingress | No source type `jira`, Jira presets, or `POST /api/v1/webhooks/jira` route. [Source types][source-types2] · [Ingress router][jira-no-ingress] | Triggers, presets, and routing require `hub.triggers`, `hub.jira_integration`, and `hub.jira_triggers`. `POST /api/v1/webhooks/jira` registers separately under the integration gate. Routing also requires a project link, a verified binding, and project approval through `P/trigger-sources/jira`. [Source][jira] · [Ingress][jira-ingress] |
| SCIM | `/api/v1/admin/scim/{config,tokens}` behind `hub.scim_provisioning`; no `/scim/v2/*`. [Router][admin2] | Adds discovery (`ServiceProviderConfig`, `ResourceTypes`, `Schemas`) and `Users` / `Groups` under `/scim/v2`. Both the experiment and the operational configuration must be active. Protocol routes require SCIM bearer credentials and return SCIM errors. [Router][scim] · [Auth][scim-auth] |
| App snapshots | No snapshot handler. | `GET /api/v1/apps/snapshots/{digest}` requires `project.applications` and `project.template_bundles`. Only authorized runtime brokers can read the manifest and blob access details. This is not a general metadata lookup. [Router][snapshot] · [Handler][app] |
| `P/app` | No project path. | Same app gates. `GET` requires a user identity and project read permissions; without binding `200` with `binding: null`. `upgrade`, `rollback`, `detach` and `sync` are their own operations. [Handler][app] |
| `P/workspace-migrations` | No project path. | Behind `hub.workspace_migration` Start by POST and `GET …/latest` request project update. Reincarnate and Admin-Resolve are operational operations. [Dispatcher][workspace-gate] · [Handler][workspace] |
| `P/broadcast` | `POST` sends messages to ongoing agents. The provider does not expose the path. [Handler][broadcast] | The project path is missing in the [Allowlist][projekt3]. This does not lead to any statement about other messaging routes. |

<a name="jira-verwaltungsfläche-und-trigger-getrennt"></a>

## Jira: Administration and triggers are separate

The baseline already reports `webhook_url` and `webhooks_enabled` and registers a route to the Secret rotation. These administrative functions do not prove any ingress. The router does not contain a handler for the reported Jira webhook URL. [`JiraConfigResponse` and URL formation][jira-config2] · [Hub router][admin2]

The [O03 Registration][o03-registration] for Provider-Commit `cf70b34a4b8166785be83511e73793753f1ab058` includes four resources, four data sources and two Verify actions for the management area. The `webhooks_enabled` field of the site resource stores only the configuration value. It does not unlock an Ingress or Jira trigger in the baseline. [O03 Schema][o03-config]

In the Comparison commit, Compile for `jira.asa_mentioned` can identify a missing `account_id` from the project link. To do this, `project_id` must name a project for which the caller has read permissions. Without a resolvable link or service account, the field errors `jira_not_linked` or `jira_asa_unavailable` follow. The resolver does not change any stored trigger definition; after a change of account, the operator must check the existing rule. [Jira resolver][jira-resolver]

Reproducible source comparison with the local Scion source trees described below: The search by source type, gate and **router registration** does not yield any hits in the baseline (exit code `1`), but hits in comparison (exitcode `0`). A mere URL string in the configuration handler does not count.

```sh
pattern='HandleFunc\("/api/v1/webhooks/jira"|TriggerSourceKindJira|registerJiraTriggerSource|const JiraTriggers'
for tree in "$SCION_U01_BASELINE_SOURCE" "$SCION_U01_COMPARISON_SOURCE"; do
  status=0
  rg -n -g '*.go' -g '!*_test.go' "$pattern" \
    "$tree/pkg/hub" "$tree/pkg/store/trigger_store.go" "$tree/pkg/experiments/registry.go" || status=$?
  printf '%s: rg-Exitcode %s\n' "$tree" "$status"
done
git grep -n 'jira.New' cf70b34a4b8166785be83511e73793753f1ab058 -- internal/provider/registrations.go
```

<a name="cel-goldens"></a>

## CEL golden tests

The same synthetic events and expressions run against both original Scion rule engines.
The PR label and sender rules behave the same. A rule with a presence guard does not match a missing sender ID.
Index, `in`, `size` and comprehensions directly on `event` work in v2, fail in v3 when compiling.
`event.recipient.kind` fails in v2 only when evaluating, in v3 already when compiling.
A missing key in `event.attributes` without Guard remains an evaluation error in both versions.
A JSON array counts in v2 as an existing `payload`, not in v3; a JSON object remains available.
Only v3 projects `event.source.name` from the non-empty `endpoint_name` and hydrates typed chat facts.
When writing, the Hub reports CEL compilation error as `400 invalid_rule`; v3 can provide a `path` in the error detail. [Activation v2][activation2] · [Activation v3][activation3] · [Fault detail][rule-error] · [PR-Preset][pr-label]

<a name="erkennung-und-freigabegrenze"></a>

## Detection and release boundary

If reachable, the protected `GET /api/v1/admin/maintenance/update-status` delivers in both pins `current.commit`. The value can be `unknown`; even a reported commit is not a deployment attestation. The provider does not request any additional admin rights for this. Without a robust build ID, the operator must confirm the actual rolled-out commit for all hub replicas using image digest and build or deployment proof. If this assignment is missing, the build remains unknown. [Update-Status Baseline][build2] · [Update status comparison][build3] · [Commit fallback][commit]

`/api/v1`, Health, a dialect `cel` and a single successful request do not identify a build. `GET P/triggers/dialects` reports the approval, not the CEL version. `GET /api/v1/experiments` reports the released gate view of the caller; this does not replace the credential class or project access. Incomplete vision or an ambiguous `404` do not allow mutation or state removal. The offline profile does not execute requests and does not release for known pins. [Dialect DTO][dialects] · [Experimental view][experiments] · [Capability model](provider-spec.md#common-provider-contract)

<a name="finaler-trigger-vertrag"></a>

## Final trigger contract

Tested provider commit: `39ea714d1e82eb6270b6fa70b3247b934e4b9d54` after G06 (`25d3eef`, `e303333`) and O03 (`cbeec0f`, `cf70b34`).

- **Schema and State:** `scion_trigger` remains with Schema version `0`. G06 adds to the ordered action list `message`, `github.comment` and `exec` as well as additional fields for `dispatch_agent`. G06 also extends the subject contract and supplements notifications. The framework round trip reads the synthetic state from the schema before `e303333` even afterwards without its own upgrader. It receives project and trigger ID, rule and action order, typed preset form, pause and revision. Missing new fields generate neither a policy nor an agent assignment. This proves the tested form of State v0, no migration to a future v3 provider scheme. [Schema][provider-schema] · [State Fixture](../internal/compatibility/testdata/trigger-state-v0.json)
- **Import and Readback:** Both Hub pins output canonical lists for valid old scalar memory entries `match.rules` and `actions`. Legacy singleton mirrors are not a substitute for these lists. The provider imports `projektUUID/triggerUUID` with an item GET and binds the scope via `GET /auth/me` if the identity is verifiable. Project and trigger must match, the numerical ETag must match `authorizationRevision`. The offline contract receives pause, form and G06 action order. Unchanged configuration results in an empty protocol plan on the canonical fixture. Readback only with legacy singleton mirrors, redacted command, `includeAgentMessages`, `message.offline: "start"` or chat / jira source delivers import error without adopted state. The checked refresh with `includeAgentMessages` reports an error and receives the previous state. [DTO Baseline][read2] · [DTO Comparison][read3] · [Provider-Import][provider-import]
- **Write Answers:** v3 can return `warnings[]` upon successful Create/PATCH, such as `dyn_on_declared_object`; Item-GET omits these warnings. The strict baseline decoder rejects the additional ownership. A rejected write response here does not mean that the hub mutation was omitted. Even a successful import of the common subquantity therefore does not justify a v3 write release. [Warning][write3-warnings] · [Provider-Decoder][provider-read]
- **Compile:**`scion_trigger_preset` only sends `preset` and a typed `fields` object to `POST /api/v1/trigger-presets/compile`. The call does not store a trigger definition. Both pinned GitHub compilers provide the same six preset IDs and pass their CEL goldens. The label fixture is identical in both source trees. The provider requires `200`, types, rules, subject mode and form v1 to match the requested ID. He does not expose any `suggested_action(s)` and does not send any `project_id`. Baseline compile rejects `project_id` as an unknown JSON field. The data source checks the response form; the resource only allows `github` or `webhook` and only accepts baseline-GitHub forms. A compiled jira or chat preset does not occupy a manageable trigger definition. [Compile Baseline][compile2] · [Compile Comparison][preset3] · [Provider-Compile][provider-compile] · [Provider Validation][provider-definition]

<a name="migration-und-gono-go"></a>

## Migration and go/no-go

**Go for the documented offline contract of the baseline. No-Go for the comparison commit as a default profile or write target.** An unknown build remains No-Go. The local proof does not change any registration, state version or permission. Live acceptance remains suspended.

For later release:

1. Secure the state and confirm hub build and gates per environment. Maintain provider address, hub namespace, project and trigger UUID. Infer neither possession nor missing objects from an ambiguous `404`.
2. Share existing definitions after the canonical Item-GET. Take only fully readable triggers. Compare pause, revision, form, subject, notification, rule and action order as well as declared and observed roles. Do not remove comparison fields to force an import. Keep redacted `exec` definitions and non-representable comparison definitions away from Apply.
3. Compile match and subject CEL with the target engine and compare the evaluation with v2. Decide on deviations explicitly; do not automatically rewrite CEL. Recompile presets in the target context and check form and rules separately. Only with suitable criteria may the stored form be preserved without renewed declaration.
4. Before a profile change, ask for lossless readback, a tested write-response contract for the target pin and an empty follow-up plan for unchanged old definitions. If the state schema changes, test a versioned upgrader with a fixture from the old version. Unknown or redacted content must not replace a state. If the evaluation of a write response fails, clarify the change about the canonical readback and revision before another write takes place.

The Jira administration of the baseline remains separate. There is no Terraform import for the Jira Ingress, SCIM protocol, broker snapshots or workspace migrations. [Import Contracts](provider-spec.md#schema-identity-and-drift-for-scion_trigger) · [Plan U01](implementation-plan.md#abschluss)

<a name="offline-prüfung"></a>

## Offline verification

`GOMAXPROCS=2 go test -p 1 ./internal/compatibility` checks profile and exact commit selection. The CEL comparison requires both unchanged Scion source trees, Go 1.26.11, and a populated Go module cache. Verify the source commits with `git rev-parse HEAD` or `git get-tar-commit-id` on the Git archive stream. The comparison uses a Go overlay with the same local test file and leaves both source trees unchanged:

```sh
SCION_U01_BASELINE_SOURCE=/path/to/baseline \
SCION_U01_COMPARISON_SOURCE=/path/to/comparison \
GOMAXPROCS=2 go test -p 1 ./internal/compatibility -run '^TestCELGoldensAgainstPinnedScion$' -count=1
```

Without both source trees, the CEL comparison does not run. It uses no Hub or credentials and does not verify a trigger fire.

The final schema, state, import and compile tests use archives of pinned provider commits. The synthetic response comes from the local TLS fixture; neither Terraform CLI nor a hub is executed. The test file remains in the compatibility module.

```sh
set -eu
export GOMAXPROCS=2 GOPROXY=off GOTOOLCHAIN=local
fixtures="$PWD/internal/compatibility/testdata"
export SCION_U01_STATE_FIXTURE="$fixtures/trigger-state-v0.json"
for pin in 25d3eefb1f9b9f9b42f4f24913d8869dbaee20bf 39ea714d1e82eb6270b6fa70b3247b934e4b9d54; do (
  tree=$(mktemp -d)
  trap 'rm -rf -- "$tree"' EXIT
  git archive --output="$tree/provider.tar" "$pin"
  tar -xf "$tree/provider.tar" -C "$tree"
  python3 -c 'import json,sys; print(json.dumps({"Replace": {sys.argv[1]: sys.argv[2]}}))' \
    "$tree/internal/provider/u01_oracle_test.go" "$fixtures/trigger_provider_oracle_test.go" > "$tree/overlay.json"
  case "$pin" in
    25d3eef*) tests='^TestU01StateRoundTrip$' ;;
    *) tests='^TestU01' ;;
  esac
  (cd "$tree" && go test -p 1 -overlay overlay.json ./internal/provider -run "$tests" -count=1)
); done
```

In each verified Scion source tree, the original tests test the GitHub compilers. In the comparison tree, the Jira compiler is added:

```sh
export GOMAXPROCS=2 GOPROXY=off GOTOOLCHAIN=local
for tree in "$SCION_U01_BASELINE_SOURCE" "$SCION_U01_COMPARISON_SOURCE"; do
  (cd "$tree" && go test -p 1 ./pkg/hub/trigger/github \
    -run '^Test(CompilePreset_GoldenAndCELCompilation|CompilePreset_RuntimeBehaviorAgainstNormalizedSemantics|Presets_RegistryAndSchemaCompleteness)$' -count=1)
done
(cd "$SCION_U01_COMPARISON_SOURCE" && go test -p 1 ./pkg/hub/trigger/jira \
  -run '^Test(CompilePreset_AllFourPresetsAndJSONShape|CompilePreset_EvaluateAgainstGoldenEvents|Normalize_GoldenFixturesAndSupportedEventCoverage)$' -count=1)
```

[basis]: https://github.com/GoogleCloudPlatform/scion/tree/8333e761f381d4baa0ea8019712aa76ec97ea03d
[stable-release]: https://github.com/GoogleCloudPlatform/scion/releases/tag/v0.4.0
[stable-compare]: https://api.github.com/repos/GoogleCloudPlatform/scion/compare/v0.4.0-preview.6...v0.4.0
[stable-notes]: https://googlecloudplatform.github.io/scion/release-notes/v0-4-0/
[version-channel]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/update_status.go#L146-L159
[version-image]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/image_tag.go#L34-L48
[vergleich]: https://github.com/GoogleCloudPlatform/scion/tree/121a72072bdd650713b7950f142608e42efd844e
[cel2]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/triggerrule/triggerrule.go#L417-L431
[cel3]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/triggerrule/triggerrule.go#L426-L462
[activation2]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/triggerrule/triggerrule.go#L576-L622
[activation3]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/triggerrule/triggerrule.go#L654-L723
[rule-error]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/trigger_rules.go#L1094-L1113
[pr-label]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/trigger/github/testdata/presets/label_added__on_pr.golden.json#L1-L14
[preset2]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/server.go#L9537-L9540
[preset2-gate]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/github_app_identity.go#L89-L106
[preset3]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/handlers_trigger_presets.go#L36-L220
[preset3-gate]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/trigger_source_registry.go#L310-L341
[preset-test]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/jira_trigger_presets_test.go#L54-L141
[chat]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/chat_source_registration.go#L30-L76
[agent-messages]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/handlers_triggers.go#L407-L425
[agent-messages-patch]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/handlers_triggers.go#L1672-L1680
[agent-messages-response]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/trigger_response.go#L209-L225
[agent-messages-filter]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/trigger/evaluate.go#L492-L502
[offline2]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/authorize_scheduled_message.go#L219-L246
[offline3]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/authorize_scheduled_message.go#L257-L326
[offline-action]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/action_message.go#L69-L105
[offline-oracle]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/trigger_offline_start_oracle_test.go#L86-L301
[admin2]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/server.go#L9542-L9562
[jira-project2]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_jira_links.go#L161-L204
[jira-admin3]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/server.go#L9820-L9831
[jira-project3]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/handlers_jira_links.go#L163-L206
[source-types2]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/store/trigger_store.go#L69-L74
[jira-no-ingress]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/server.go#L9616-L9624
[jira]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/jira_source_registration.go#L43-L134
[jira-ingress]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/server.go#L9912-L9921
[jira-config2]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_jira.go#L56-L114
[jira-resolver]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/jira_webhook_ingress.go#L785-L846
[o03-registration]: ../internal/provider/registrations.go
[o03-config]: ../internal/provider/jira/config.go#L43-L55
[scim]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/server.go#L9833-L9862
[scim-auth]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/scim_auth.go#L379-L415
[snapshot]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/server.go#L9754-L9757
[app]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/app_handlers.go#L75-L254
[workspace-gate]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/handlers_projects_core.go#L3038-L3046
[workspace]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/handlers_workspace_migration.go#L530-L597
[broadcast]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_agent_messaging.go#L4623-L4653
[projekt3]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/project_subroutes.go#L60-L114
[build2]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/update_status.go#L522-L575
[build3]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/update_status.go#L522-L575
[commit]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/version/version.go#L71-L84
[dialects]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/trigger_rules.go#L40-L71
[experiments]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/handlers_experiments.go#L38-L70
[provider-schema]: ../internal/provider/trigger/resource_schema.go#L28-L76
[provider-import]: ../internal/provider/trigger/resource.go#L159-L185
[provider-read]: ../internal/provider/trigger/read.go#L100-L149
[provider-compile]: ../internal/provider/preset/data_source.go#L127-L188
[provider-definition]: ../internal/provider/trigger/wire.go#L72-L120
[read2]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/trigger_response.go#L532-L630
[read3]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/trigger_response.go#L567-L665
[write3-warnings]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/handlers_triggers_test.go#L4313-L4355
[compile2]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_trigger_presets.go#L78-L168

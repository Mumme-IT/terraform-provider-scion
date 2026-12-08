<a name="scion-hub-api-befunde-für-einen-terraform-provider"></a>

# Scion Hub API: Findings for a Terraform provider

<a name="stand-und-quellenlage"></a>

## Baseline and sources

- **Baseline:**[`v0.4.0`][baseline], Commit`8333e761f381d4baa0ea8019712aa76ec97ea03d`. Upstream has published `v0.4.0-preview.6` unchanged. The [Stable matching](../compatibility.md#stable-release-verification) occupies the same source status and documents the version-dependent build values separately from the API contract. The [Release Index][release-index] lists both tags.
- **Upstream comparison:**[`main` On the 7. December 2026][upstream], Commit`121a72072bdd650713b7950f142608e42efd844e`. The [Commit Comparison][compare] contains 295 commits after the baseline. The [Nightly Build `nightly-20261207`][nightly] also listed in the release index comes from another commit and is not the comparison. All statements refer to the baseline, unless expressly indicated otherwise.
- **Contract:** In both Git trees, no checked-in OpenAPI or Swagger specification was found. Scion publishes a [Versioned API reference in Markdown][api]. It describes the most important areas, but does not completely cover the [Hub router][router-core] and its subrouters. For paths and methods, registration and the last handler are relevant; for fields, access and side effects, additional DTOs, authorization, store and tests. No ongoing target hub was surveyed.

**Result:** The baseline has CRUD for native GitHub triggers and supports PR label plus sender filters. The sender filter is a CEL rule, not a field of the GitHub preset. The GitHub app, its installation and project assignment are independent prerequisites. GitHub triggers do not use a project-related generic webhook endpoint. [Trigger Router][trigger-router] · [GitHub source validation][trigger-source-check] · [Preset][label-golden] · [Normalisation][gh-normalize]

The [provider specification](../provider-spec.md) defines the Terraform contract from these findings. The [implementation plan](../implementation-plan.md) describes the work and acceptance criteria.

<a name="gemeinsamer-http-vertrag"></a>

## Common HTTP contract

- **API and version.** The Hub API mainly uses JSON under `/api/v1`. The version number in the path does not distinguish the examined builds. The [Release and Comparison Commits][compare], available experiments and the concrete handler determine which operations are supported. Rule environment, preset version and `authorizationRevision` have their own meanings and are not HTTP API versions. [Reference][api] · [Experiments][experiment-defs] · [CEL environment][cel-base] · [Trigger DTO][trigger-dto]
- **Authentication.** Using normal API calls `Authorization: Bearer …`. The hub distinguishes user sessions, limited user access tokens (`scion_pat_…`), agent JWTs, federated and other credentials. For agents, there are also `X-Scion-Agent-Token`; brokers use their own HMAC headers. The web server can translate a session into a bearer context. For a provider, the write permissions of the selected credential must be checked separately: A valid token alone is not sufficient. [API reference][api] · [Auth-Middleware][auth] · [Bearer token types][auth-bearer] · [Web server bridge][web-proxy]
- **Authorization.** Routes have a guard; project-related handlers then check action, resource and, where applicable, visibility of the individual data set. When creating or expanding delayed work, a credential allowlist also applies. This includes limited user access tokens in principle, but their authorization boundary and project binding still apply. An agent is subject to its own minimum permissions and, depending on the experiment, a proposal procedure. A GitHub app binding set up on behalf of the hub, in turn, has other identity requirements. [Authorisation catalogue][trigger-catalog] · [Credential-Allowlist][deferred-auth] · [Trigger authorisation][trigger-auth] · [Binding][gh-bind]
- **IDs.** Project paths accept project UUID and the form `UUID__slug`. Trigger element paths expect a trigger UUID; `name` is unique per project, not a replacement for the item ID. GitHub installations have numeric GitHub IDs. Webhook input, Event ID, GitHub Delivery ID and Trigger ID denote different objects. [Project ID resolution][project-id] · [Trigger Router][trigger-router] · [Trigger Schema][trigger-schema] · [Installations Handler][gh-install-item] · [Ingress response][source-route-dto]
- **Paging and errors.**`limit` and `cursor` are available for many, but not all lists. Triggers use keyset paging based on decreasing creation time and UUID, 50 by default and with a maximum of 200 entries per page. The answer contains `nextCursor`, `totalCount` and `serverTime`. The trigger cursor is not sealed in the examined store; other areas, such as templates and groups, use bound, sealed cursors. For each list, the cursor is to be adopted unchanged. An invalid trigger cursor results in `400 invalid_cursor`. Common handler errors are JSON with `error.code`, `error.message` and optional `error.details`; status and form must be checked separately for special areas. [Trigger list][trigger-list] · [Store listing][trigger-page] · [Limits][paging-limits] · [Cursor Code][cursor-code] · [API reference][api] · [Error type][api-errors]
- **Existence and Conflict.**`401` stands for missing or unaccepted authentication; handlers also know `403` for missing rights and `404` for missing, invisible or deactivated paths. `409` must be classified according to error code, such as name conflict, revision conflict, quota or missing GitHub assignment. A `404` of a project path is therefore not a secure deletion document without context. [Error allocation][api-errors] · [Trigger authorisation][trigger-auth] · [GitHub gate][gh-gate] · [Trigger-Create][trigger-create-tx] · [Trigger-Patch][trigger-patch]

<a name="api-fläche-der-baseline"></a>

## Baseline API surface

Paths in this section are relative to `/api/v1` unless specified by another prefix. `P` stands for `/projects/{projectId}`. The following overview distinguishes persistent manageable objects, subordinate relationships and operational calls. It is not a scheme for all JSON fields.

| Range | Registered operations and borders |
| --- | --- |
| Auth and Credentials | `/auth` includes login, token, refresh, validate, logout, identity, scopes, federated token exchanges and CLI/Device flows. `/auth/tokens` supports `GET/POST`, the item path `GET/DELETE` and `POST …/revoke`. The session, broker and agent paths are not interchangeable provider credentials. [Auth Router][router-core] · [Token-Lifecycle][token-dispatch] · [Auth-Middleware][auth] |
| Projects, members, registration | `/projects` supports `GET/POST`; `P` supports `GET/PATCH/DELETE`. `/projects/register` is a separate registration path. `/projects/import` requires `ProjectTemplateBundles` and does not import Terraform state. Project deletion cascades in a database transaction, then cleans up external systems where possible. It returns `204` or `200` with information about retained storage. `P/members` supports `GET/POST`; `P/members/{bindingId}` supports `PATCH/DELETE`. Separate routes support principal-based `PUT/DELETE` and ownership transfer. Other project routes cover settings, shared directories, injected skills, template and catalog import, workspaces, visitors, usage, and integrations. [Registration][router-core] · [Project subrouter][project-subroutes] · [Collection][project-collection] · [Project CRUD][project-crud] · [Project deletion][project-delete] · [Members][project-members] · [Principal path][project-member-principal] |
| Agents and Runtime Broker | Hub Agents: `GET/POST /agents`, Item`GET/PATCH/DELETE`; additionally project-related agents. The agent router branches to runtime operations, including start, stop, restart, messaging, logs, ports and workspace. `/runtime-brokers` is `GET` -only; the item handler has `GET/PATCH/DELETE` and other paths, including registration and Heartbeat. `/brokers` and `/broker/inbound*` are separate messaging broker routes. The local runtime broker operates a separate router and uses broker HMAC for hub requests. Operational states and broker provisioning are life cycles of their own. [Agents][agent-ref] · [Agent Dispatcher][agent-dispatch] · [Broker list][broker-list] · [Broker Handler][broker-handlers] · [Messaging-Broker Router][router-messaging] · [Local router][broker-local] |
| Templates, Harness Configs, Skills, Hooks | `/templates` and `/harness-configs`: respectively `GET/POST` on the collection and `GET/PUT/PATCH/DELETE` on the item. Upload, finalize, download, validation and cloning are separate processes; template files have their own methods. `/skills` offers `GET/POST`, Item `GET/PATCH/DELETE`; versions offer `GET/POST` on the Collection and `GET` on the Item, complemented by Transfer and Resolve paths. `/skill-registries` offers Collection `GET/POST` and Item `GET/PUT/PATCH/DELETE`. Hub and project `pre-start-hooks` are registered. Metadata alone is no proof that template or skill content has been published. [Template-Collection][template-collection] · [Template-Item][templates] · [File handlers][template-files] · [Harness-Collection][harness-collection] · [Harness-Item][harness-routes] · [Skill Handler][skills] · [Skill versions][skill-versions] · [Registries][skill-registries] · [Hook routes][router-resources] · [Project subrouter][project-subroutes] |
| Env, Secrets, Provider Assignments and Git | Hub user, project and broker paths have Env/Secret lists and item operations. Env items support `GET/PUT/DELETE`, secret items also `PATCH`; the project secret GET provides metadata, not a secret value. An agent can request material through a separate agent path. `P/providers` has `GET/POST` and `DELETE` for assignments. `P/git/ssh-key` has: `GET/PUT/DELETE`; `git/ssh-known-hosts` has: `GET/PUT` and `POST …/scan`. Sensitive inputs and write accesses require a separate state and drift model. [Env Router][env-top] · [Secret Router][secret-top] · [Secret metadata][secret-read] · [Broker-Scopes][broker-env] · [Provider Handler][project-providers] · [Agent-Secret Router][router-agent-only] · [Git-SSH Handler][git-ssh] · [Known Hosts][git-hosts] · [Scan][git-host-scan] |
| Time control and events | `P/schedules`: Collection `GET/POST`, Item `GET/PATCH/DELETE`, in addition `POST …/pause`, `/resume`, `/run` and `GET …/history`. `P/scheduled-events`: Collection`GET/POST`, Item`GET/DELETE` and `GET …/output`. The `DELETE` path of a unique event calls Cancel; there is no `PATCH` there. Triggers, Webhook endpoints and GitHub are independent families. [Schedule Dispatcher][schedules] · [Scheduled-Event Dispatcher][scheduled-events] · [Trigger Dispatcher][project-triggers] |
| Users, groups, policies and permissions | `/users` and `/groups` offer `GET/POST`; Items offer `GET/PATCH/DELETE`. Groups have separate membership routes (`GET/POST` on the collection, `GET/DELETE` on the item). The registered path `/policies` provides `410 Gone`, also on subpaths. Authorization uses role bindings instead. `/principals`, `/authz/explain`, user settings and admin routes for roles, bindings and access checks are separate. Access Constraints and Effective Permissions depend on experiments. [User Handler][users] · [User-Item][user-item] · [Group Handler][groups] · [Group-Item][group-item] · [Group-Members][group-members] · [Group-Member-Item][group-member-item] · [Hub registration][router-identity] · [retired policy handler][retired-policies] · [Admin rights][router-rbac] |
| Cloud, files, relay | Project-related `gcp-service-accounts` are registered alongside the hub/user scopes. The flat collection supports `GET/POST`; your item supports `GET/DELETE` and `POST …/verify`, but no update and no project accounts. Token minting, GCS object access, conduit, artifacts (including shared/view) and port view are separate operations. The Artifacts routes use their own guard. [Cloud and file routers][router-cloud] · [GCP-Collection][gcp-list] · [GCP-Item][gcp-item] · [Cloud and artifact reference][cloud-ref] |
| Messaging, UI, and telemetry | `/messages`,`/conversations`,`/thread-groups`,`/notifications` and messaging capabilities are registered. `/chat/*`, Decisions and Attachments have additional server/feature checks. Usage, Metrics and Pricing have their own project, user and admin paths. The web server also operates `/auth/*`, `/events` (SSE) and UI paths. Streams, diagnostics, chat and runtime data are not suitable as ordinary Terraform CRUD objects. [Messaging Router][router-chat] · [Usage Router][router-usage] · [Web Router][web-routes] |
| Administration and Special Paths | In addition to the API reference, there is maintenance, server configuration, deploy/operation diagnostics, invitations, experiments, resource discovery/import, experimental SCM providers, Jira configuration and SCIM admin configuration. The baseline registers neither Jira Webhook-Ingress nor the SCIM protocol paths `/scim/v2/*`. Test identities have their own gates. OIDC Discovery/JWKS and Agent Identity Tokens are only registered with Key Manager; `/system/*` is intended for workstation credentials. Health, Readiness and Metrics have paths without `/api/v1`. [Admin Router][router-admin] · [Integrations/test][router-integrations] · [Special/system paths][router-special] · [Top-Level Router][router-core] · [Upstream comparison][compare] |

<a name="github-trigger-installation-routing-und-rechte"></a>

## GitHub triggers: Installation, routing, and permissions

<a name="voraussetzungen-und-getrennte-verwaltungsobjekte"></a>

### Prerequisites and separately managed objects

1. **Experiments.** `hub.triggers` and `hub.github_triggers` are both off by default. Native GitHub triggers require both. Otherwise, preset and GitHub trigger routing endpoints return `404`. When only the GitHub experiment is off, the general create route can return `400 experiment_disabled` for `source.kind: "github"`. With the event gate closed, native ingress responds `200 ignored` to valid ordinary events. App configuration, the GitHub setup callback, `ping`, and installation lifecycle events follow separate paths. [Experiment definitions][experiment-defs] · [GitHub gate][gh-gate] · [Trigger create validation][trigger-source-check] · [Webhook registration][router-special] · [Ingress gate test][gh-ingress-gate-test] · [Lifecycle and ping test][gh-ingress-lifecycle-test]
2. **Configure and install app.** The official setup registers a GitHub app with active webhooks and Shared Secret. As a webhook URL serves `https://<hub>/api/v1/webhooks/github`, as a setup callback `/github-app/setup`. GitHub must be able to access the webhook via publicly accessible HTTPS. The private app credentials are set up in the hub; when setting or changing `app_id`, the instructions call a restart. Checking the Readiness `contents`, `issues`, `pull_requests` with `write`, `metadata` with `read` and the events `issue_comment`, `issues`, `pull_request`, `pull_request_review`, `pull_request_review_comment`. `push` is optional. The app must be installed on the GitHub account and have access to the destination repository. Hub and project readiness show different sections. [Setup-Dokumentation][gh-setup] · [Permissions and Events][gh-readiness-requires] · [Readiness calculation][gh-readiness] · [Trigger-Dokumentation][trigger-gh-doc]
3. **Assign project and check routing.** A GitHub trigger has `source.kind: "github"`; `source.id` remains empty in the trigger definition. The hub checks the assignment when writing and again before execution. If the authorized assignment is missing, Create provides `409 github_not_associated`. An error in server-side checking has a different answer. The assignment can occur automatically in the project plant if the GitHub access of the project creator allows this. A manual binding by `PUT` with `installation_id` requires project update, `hub.github_app.update` and a user identity in the handler. The hub checks installation, host and owner and re-evaluates the stored binding later. A hub installation entry or a routing entry alone is not enough. [Source Validation][trigger-source-check] · [GitHub Source Registration][gh-source] · [Automatic assignment][gh-auto-project] · [Binding handler][gh-bind] · [Binding test][gh-association] · [GitHub project documentation][gh-project-doc]

| Administrative area | Baseline contract |
| --- | --- |
| `/github-app` | `GET/PUT` for hub configuration; `POST /sync-permissions` for matching. Read operations and write operations use `hub.github_app.read` and `hub.github_app.update` respectively. `PUT /github-app` requires a user session; a user access token is not sufficient for this even with hub update rights. The readback shows whether key and webhook secret are present, but never their values. The router does not offer a `DELETE` for the app configuration. [Router][router-github] · [Hub privileges][gh-hub-auth] · [App DTO and handler][gh-config] · [Session Test][gh-config-session-test] |
| `/github-app/installations` | Collection `GET/POST`, Item `GET/PUT/DELETE`, `POST /discover`. The list filters for `account_login` and `status`, returns `total` and has no cursor. `GET /github-app/installations/association-report` does not need an item ID; a `?refresh=true` repeated too early can trigger `429` with `Retry-After`. `POST` also returns the existing installation ID `201` and does not read back the existing entry. `PUT` writes, among other things, repository list and status without client revision. GitHub Lifecycle messages also change these fields. The hub operations do not replace installation and repository sharing in GitHub. [Router][router-github] · [List and create][gh-install-list] · [Installation item][gh-install-item] · [Store][gh-install-store] · [Lifecycle][gh-install-lifecycle] · [Assignment report][gh-install-report] |
| `/github-app/repo-routing` | `GET` on the collection, `PUT/DELETE /{owner}/{repo}` for the selection of a primary project. These are hub operations and both experiments apply. The item write path is not at the same time a `GET` path. For import and drift, therefore, list, repository keys and project readback come into consideration. [Router][router-github] · [Routing Handler][gh-routing] |
| `P/github`, `P/github-installation`, `P/github-status`, `P/github-permissions` | `GET /github` shows under `association` among other things installation ID, authorization, verification and write access. Binding by `PUT/DELETE /github-installation` without own item-GET. A user access token must be issued for `PUT` at the hub level; a project-bound token is not enough. `GET /github-status` reads the status; `POST` triggers the exam. `/github-permissions` has `GET/PUT/DELETE`. In addition, there are experimental `github-extra-repos` and the path `git-identity`. [Project dispatchers][project-crud] · [Project Readback][gh-project-read] · [Assignment][gh-bind] · [Credential boundary of the binding][gh-bind-auth] · [GitHub Project Configuration][gh-project-config] |
| `P/trigger-sources/github`, `P/github/options` | `GET/PUT /trigger-sources/github` reads/writes `unmatched_command_reply` and `unmatched_command_text` and reads routing/readiness. `GET /github/options?kind=…` knows `labels`, `branches` and `commands_in_use`. These are context-dependent UI options, not filters for the trigger list. The handler requires `trigger.create` and excludes agents and visitors. The GitHub retrieval for labels and branches uses a cache. `200` with an error field or `truncated` does not occupy that the list is complete. [Source dispatcher][gh-source-router] · [Source settings][gh-settings] · [Options Handler][gh-options] · [Options retrieval][gh-options-fetch] |

<a name="webhook-vertrag-und-lebenszyklus"></a>

### Webhook contract and lifecycle

- The native Ingress does not need a Scion Bearer. He checks `X-Hub-Signature-256` on the request body. For regular events, he checks the app target based on `X-GitHub-Hook-Installation-Target-Type` and `X-GitHub-Hook-Installation-Target-ID`. For supported event families, he expects `X-GitHub-Event` and a GUID in `X-GitHub-Delivery`. Verified deliveries can provide `202` for recording or a duplicate; this does not confirm agent execution. Incorrect signatures result `401`; when the content gate is active, an incorrect app target results `400`. `ping`, unsupported events and lifecycle messages have their own answers. [Ingress Router][gh-ingress] · [GitHub header check][gh-signature] · [Ingress response][source-route-dto] · [Route and Enqueue][source-route] · [Ingress error][source-route-errors] · [Redelivery Test][gh-ingress-dedup-test]
- A repository can be assigned to several suitable projects. The Ingress can distribute to these projects; a valid primary routing entry restricts to this project. The baseline test also shows the case `stale_primary`. Events of your own GitHub app are ignored to avoid feedback; third-party bots can pass the ingress and are then a rule/preset decision. An unknown or inactive installation does not lead to a normal trigger recording. [Multi-project test][gh-ingress-fanout-test] · [Routing Test][gh-ingress-routing-test] · [sender test][gh-ingress-sender-test] · [Installation test][gh-ingress-install-test]
- If GitHub removes a repository from the installation, Scion sets the status `repo_not_accessible` for affected projects and can pause triggers with `statusReason: "source_deleted"`. The repository removal handler neither deletes the trigger definition nor the stored installation ID. Resume checks the assignment and repository access again. The test occupies `409 repo_not_accessible` until access is restored. This is visible drift without changing the Terraform configuration. [Lifecycle Handler][gh-lifecycle] · [Pause Test][gh-lifecycle-pause-test] · [Resume Test][gh-lifecycle-resume-test] · [Source verification][gh-source]

<a name="github-trigger-pr-label-und-sender"></a>

## GitHub triggers: PR labels and senders

<a name="was-eine-regel-tatsächlich-sieht"></a>

### What a rule can see

| Feld | Significance in the Baseline |
| --- | --- |
| `event.type` | For a label addition to a PR: `github.pull_request.labeled`. `github.issues.labeled` is another event. [Normalization of PR and Issue Events][gh-normalize-types] |
| `event.attributes.label` | Name of the label added or removed by this event from the top `label.name`. `event.lists.labels`, on the other hand, is the label list normalized for the event. For "Label has been added" the event type and the delta are decisive. [Label extraction][gh-label-delta] · [PR attributes][gh-pr-fields] · [Golden Fixture][gh-label-event] |
| `event.attributes.sender`, `sender_id`, `sender_type` | The login is in `sender`; `sender_id` is a decimal string if available and `sender_type` is an optional string. This is the event sender, who may not be the PR author. `event.sender` is not a CEL field. `event.payload.sender.login` can only be reached via the projected payload. [sender normalization][gh-normalize] · [PR author attributes][gh-pr-author] · [CEL activation][cel-activation] · [Payload projection][gh-projection] |
| `event.attributes.author_association`, `is_fork`, `head_ref` | PR context. `author_association` on PR events comes from PR and is not suitable as proof of the relationship of the user who sets a label. Boolean normalization attributes such as `is_fork` are strings. Branch, title and other fields depend on event family, payload and projection. [PR normalization][gh-pr-author] · [PR fields][gh-pr-fields] · [Golden Fixture][gh-label-event] |
| `event.source.id`, `event.payload`, `event.lists` | At the normalized GitHub event, `source.id` is the installation ID as a string, unlike empty `source.id` in the trigger. CEL receives the approved event fields and a decoded payload, if any. Scion projects and limits the GitHub payload; it is not a complete dump of all GitHub fields. [Normalisation][gh-normalize] · [CEL environment][cel-base] · [CEL activation][cel-activation] · [Projection handler][gh-projection] |

<a name="preset-und-benutzerdefinierte-regel"></a>

### Preset and custom rule

- `GET /trigger-presets?source=github` lists the preset catalogue. `POST /trigger-presets/compile` takes `preset` and `fields` to, validate and deliver, inter alia: `match`, `subject`, `form` and proposals for action. The operation is accessible to authenticated identities as long as the gates are open, and does not persist a trigger. `github.label_added` support provided `label`, `on`, `include_forks`, `allow_bots` and `subject_mode`, but not a sender filter. For `on: "pull_request"`, it compiles to `github.pull_request.labeled` with exact label and by default without forks and third-party bots. [Preset Router][router-github] · [Compile Handler][preset-handler] · [Preset Schema][preset-label-schema] · [Compile implementation][preset-label-compile] · [Golden Fixture][label-golden]
- Add a second CEL rule for a user. Scion checks the rules in order as an AND link. The numeric GitHub user ID as a string is preferable here to the login-based rule if renaming should not trigger a configuration change. The Presence check handles events without this optional field. In addition to a secure sender check, the fork and bot conditions generated by the preset should be deliberately maintained or changed. [Rule manual][trigger-rules-doc] · [CEL activation][cel-activation] · [sender normalization][gh-normalize] · [Golden Fixture][label-golden]

```cel
('sender_id' in event.attributes) && event.attributes.sender_id == '12345'
```

- The rules are written about `match.rules` with `dialect: "cel"` and `expr`; `match.types` bears the event type. For a single rule, there is additionally the scalar form `match.dialect` / `match.expr`. `form` contains optional preset metadata. This metadata does not replace `match.rules` and does not automatically represent an extended rule. The compile response delivers `form` separately; the trigger API stores the metadata under `match.form`. If a `PATCH` changes rules or types without `form`, the handler deletes the stored preset metadata. [Trigger DTO][trigger-dto] · [Compile Response][label-golden] · [Patch of Rules and Form][trigger-match-patch]
- The GitHub normalizer determines what is visible for rules and templates. The list API filters triggers by configuration fields (`name`, `source` / `sourceKind`, `sourceId`, `status`). Neither trigger nor event lists support filtering by PR label or sender. `trigger-events` filters by source, source ID, status and `since`; Event detail and `simulate` serve for the examination of concrete events. [Trigger list][trigger-list] · [Event list and detail][trigger-events] · [Simulations Handler][trigger-simulate]

<a name="aktion-template-und-tatsächliche-ausführung"></a>

### Action, template, and runtime execution

- In the baseline there is `message`, `dispatch_agent`, `exec` and for GitHub sources `github.comment`. `action` is the single action form, `actions` is an ordered array with up to eight actions. For the PR example, `dispatch_agent` with an explicitly selected `template` and `task` is the appropriate form. `template` accepts a literal template reference, not a `${…}` interpolation; `ephemeral: true` is rejected in the baseline. The preset proposal uses `default` as a placeholder. In addition, he may: `agentName`, `branch`, `labels`, `ackComment`, `untrustedVars` and `githubToken: "installation"` contained therein. `exec` requires further experimentation and `agent.attach`. [Trigger-Aktions DTO][trigger-dto] · [Dispatch validation][dispatch-validate] · [Exec Authorisation][exec-authorize] · [Preset output][label-golden]
- `dispatch_agent` can reference the PR branch via `${event.attributes.head_ref}`. Branch and other event strings are input from the outside. Whether forks are allowed, which template is used and which agent role or token strategy is allowed, is determined separately. For GitHub, `installation` is the standard token strategy of the action; it suppresses user/project PATs. Lack of GitHub access can affect the action or the launched agent even though the event was accepted. [Dispatch and token contract][trigger-actions-doc] · [Preset output][label-golden] · [GitHub source verification][gh-source]
- The started agent receives the event context in the file behind `SCION_TRIGGER_EVENT_FILE`, for example with repository and PR number in `attributes`. If the runtime broker does not support this home file, the fire fails. `task` can also interpolate individual normalized event fields. Without explicit `untrustedVars`, the hub derives the list of referenced, untrustworthy fields and identifies their values as data. [Event-Kontext][dispatch-event-context] · [Template rules][dispatch-template-trust] · [Normalized PR fixture][gh-label-event]
- The hub binds the authority of a revision to the author or his credential and checks action-related and target-related rights. `dispatch_agent` requires more than Trigger-Create alone. In the case of Fire, the current state of rights or source can lead to refusal. `subject.mode` and optional `coalesce_window` affect reuse or bundling. Delivery deduplication does not replace this decision. `render?eventId=…` shows the rendered action without execution. `simulate` accepts `eventId` in JSON and checks the matching against an already saved event. [Authorisation limit][trigger-ceiling] · [Action checks][trigger-action-auth] · [Dispatch and subject documentation][trigger-actions-doc] · [Render handlers][trigger-render] · [Simulations Handler][trigger-simulate] · [E2E Test][gh-e2e]

Example of `POST /api/v1/projects/{projectId}/triggers`. The example uses the label rule of the preset plus the sender rule. Project UUID, user ID and existing template must match the target environment. It dispenses with comments and the automatic choice of the PR industry. [Create DTO][trigger-create-dto] · [Preset output][label-golden] · [Dispatch validation][dispatch-validate]

```json
{
  "name": "pr-label-review",
  "source": { "kind": "github", "id": "" },
  "match": {
    "types": ["github.pull_request.labeled"],
    "rules": [
      {
        "dialect": "cel",
        "expr": "event.attributes.label == 'agent:review' && event.attributes.is_pull_request == 'true' && event.attributes.is_fork == 'false' && event.attributes.sender_type != 'Bot'"
      },
      {
        "dialect": "cel",
        "expr": "('sender_id' in event.attributes) && event.attributes.sender_id == '12345'"
      }
    ]
  },
  "subject": { "mode": "new" },
  "actions": [
    {
      "type": "dispatch_agent",
      "template": "pr-review",
      "task": "Review the pull request. Read the repository and PR number from the file at SCION_TRIGGER_EVENT_FILE.",
      "githubToken": "installation"
    }
  ]
}
```

<a name="trigger-crud-diagnose-und-terraform-folgen"></a>

## Trigger CRUD, diagnostics, and Terraform implications

For user credentials `trigger.list`, `trigger.read`, `trigger.create`, `trigger.update` and `trigger.delete` the starting points. Pause and resume fall under `trigger.update`. `dispatch_agent` additionally checks `agent.create` and whether the caller is allowed to delegate the effective agent role. `github.comment` and `dispatch_agent` with `ackComment` demand `github_trigger.comment` which has no agent-scope correspondence in the baseline. Under `hub.rule_proposals`, an agent can get `202` for a proposal instead of changing a definition. Direct Agent PATCH is there an exception for a non-delegated agent with reference to the definition, `rule.author_direct` and `trigger.update`; the remaining authoring checks continue to apply. [Trigger Authorization Catalogue][trigger-catalog] · [Dispatch permissions][dispatch-permissions] · [Proposal router][rule-proposals] · [Exception for direct writing][direct-agent-rule] · [PATCH decision][direct-agent-patch]

| Operation | Baseline contract and Terraform Sequence |
| --- | --- |
| `GET/POST P/triggers` | `GET` lists visible definitions. Agent callers see, according to handlers, only triggers initiated by them. `POST` generates an active trigger (`201`, UUID, `ETag`); name is unique per project. The baseline sets limits of 200 triggers per project and 50 active triggers per source; certain actions have further limits. The handler does not offer a create-idempotency key. If the POST response is unclear, compare the project, name and expected configuration first. [List Handler][trigger-list] · [Create Handler][trigger-create] · [Create transaction][trigger-create-tx] · [Name index][trigger-schema-index] · [Quotas][trigger-quotas] |
| `GET P/triggers/{id}` | `200` with resource and `ETag` with visible resource. UUID is stable; import requires project and trigger UUID as addressing. `projectUUID/triggerUUID` is a possible provider format, not a Scion import endpoint. The item handler reports `404 not_found` with `Trigger not found` if the ID is missing, invalid or external to the project. The experiment gate reports `route not found`. Trigger authorization reports `403` when access is denied; for users, there is no separate filtering of individual triggers. This does not apply in general, for example in the case of template GET. [GET Handler][trigger-get] · [Project ID resolution][project-id] · [Trigger DTO][trigger-dto] · [Trigger authorisation][trigger-auth] · [Experiment Gate][experiment-route] · [404-Format][not-found] · [Template GET][template-read] |
| `PATCH P/triggers/{id}` | `200` with updated resource and `ETag`. Optional `If-Match` as revision and/or `expectedRevision` in JSON; an incorrect format gives `400`, a deviating revision `409 revision_conflict`. When writing, the store checks the previously read revision if it is not `0`. Changes to future execution authorize again and increase the authorization revision. Pure metadata can leave the revision unchanged; therefore, the ETag does not protect against any competing change. The request has no `status` field. [Patch DTO][trigger-patch-dto] · [Patch Handler][trigger-patch] · [Field and revision handling][trigger-patch-auth] · [CAS transaction][trigger-patch-tx] · [Lifecycle Test][trigger-cas-test] |
| `POST P/triggers/{id}/pause` and `/resume` | Separate transitions between `active` and `paused`. Success returns `200` and `ETag`. An unexpected initial status returns a validation error. Resume uses internal CAS and rechecks the source, actions, and permissions. These endpoints lack the client `If-Match` contract of PATCH. Do not silently resume an externally paused trigger. "Create, then pause" is not atomic. [Initial create status][trigger-create-tx] · [Pause handler][trigger-pause] · [Resume handler][trigger-resume] · [Lifecycle test][trigger-cas-test] |
| `DELETE P/triggers/{id}` | Successful deletion delivers `204`; the handler does not have a client-`If-Match` contract like PATCH. The handler deletes the definition and logs the mutation in a transaction. The Delete contract promises no rollback of already triggered agent executions. [Delete Handler][trigger-delete] |
| Diagnosis and approval | `GET P/triggers/dialects`,`POST P/triggers/simulate`,`POST P/triggers/{id}/render`,`GET P/triggers/{id}/history`. `GET P/trigger-events` provides the list; `GET P/trigger-events/{eventId}` provides details. `GET P/trigger-fires` is a list with `triggerId`, `eventId`, `status` and `since`, not a general Fire-CRUD. Visibility of data sets and payload is authorization-dependent. `P/rule-proposals` in the case of an active proposal procedure, the list/detail and `approve`, `reject`, `withdraw`, but no ordinary creator of definitions. [Router][trigger-router] · [History][trigger-history] · [Events][trigger-events] · [Event authorisation][trigger-event-auth] · [Fires][trigger-fires] · [Proposal router][rule-proposals] · [Authorisation catalogue][trigger-catalog] |
| Generic Webhook Endpoints | `GET/POST P/webhook-endpoints`, `GET/PATCH/DELETE …/{id}`, `POST …/{id}/rotate-secret`, Ingress `POST /hooks/{id}`. The ingress is attached to `hub.triggers` and a Durable Queue; depending on the endpoint configuration, it checks signature or hub tokens. Create supports an optional atomically created default trigger. Generated secrets are issued during creation or rotation, not in the normal read. Deleting an endpoint can pause its triggers. These endpoints are not a requirement for `source.kind: "github"`. [Webhook Dispatcher][webhook-routes] · [Ingress][webhook-ingress] · [Webhook-Create][webhook-create] · [Webhook DTO][webhook-dto] · [Rotation/Deletion][webhook-mutations] · [Webhook-Lifecycle Test][webhook-test] |

For the Terraform readback, desired fields are to be separated from server-side fields: `authorizationRevision`, timestamp, `lastFire*`, `fireCount`, `errorCount`, `statusReason` and execution profiles do not belong in the comparison of the desired definition. `status` is to be modeled separately if the provider should manage pause/resume. The answer can provide `actions` and a compatibility representation in `action` as well as similar reflections of the individual rule. Compare canonically, but get the order of rules and actions. For `exec`, the actual command line may be redacted depending on `agent.attach`; import and drift recognition are limited in this respect. [Reply DTO][trigger-dto] · [Readback and editorial logic][trigger-readback] · [Implementation documentation][trigger-actions-doc]

<a name="abweichungen-im-gepinnten-upstream"></a>

## Differences at the pinned upstream commit

| Topic | Findings at upstream commit `121a720…` |
| --- | --- |
| Trigger Presets and Sources | Use List/Compile `requireAnyTriggerPresets` instead of the baseline-GitHub gate. Upstream registers Chat and Jira as trigger sources and `/api/v1/webhooks/jira` as Jira-Ingress. The trigger DTOs complement `includeAgentMessages`; the evaluation uses it for chat events. [Baseline Router][router-github] · [Upstream-Preset Router][up-preset] · [Upstream chat source][up-chat-source] · [Upstream Jira source][up-jira-source] · [Upstream-Ingress][up-ingress] · [Upstream-Trigger DTO][up-trigger-dto] · [Upstream evaluation][up-trigger-chat-evaluate] |
| Action behaviour | Upstream supports `message` with `offline: "start"` a dispatch fallback for certain non-running targets. This conduct is not part of the Baseline contract. [Upstream change][up-offline-start] · [Upstream execution test][up-offline-test] |
| CEL | The baseline has the trigger CEL environment v2 with dynamic field mappings. Upstream uses environment v3 with typed event. Expression admission and field access must be checked per version; the common name `cel` is not sufficient as a proof of compatibility. [Baseline environment][cel-base] · [Upstream environment][up-cel] · [Upstream activation][up-cel-activation] |
| Other routing differences | Upstream registers the SCIM Discovery and Users/Groups protocol paths under `/scim/v2/*` and app snapshots. The Project Allowlist contains `app` and `workspace-migrations`; the baseline path `broadcast` is missing there. These are examples of the difference between API reference, path version and actually registered interface. [Baseline project pathways][project-subroutes] · [Upstream project pathways][up-project] · [Upstream-SCIM][up-scim] · [Upstream-Snapshots][up-snapshot] |

The pinned Nightly build already includes the new preset gate, SCIM protocol routes, the Jira-Ingress and CEL v3. The `message` fallback `offline: "start"` was added after this Nightly commit. [Nightly Router][nightly-presets-scim] · [Nightly-Jira-Ingress][nightly-jira] · [Nightly-CEL][nightly-cel] · [Nightly-Main Comparison][nightly-compare]

In the final exam `main` was one commit further ( `e6f41dd03951a3574b5c1663949c518a4f3a8fdb` ). This commit brings together helper functions for attachment uploads. It does not change the route registration or the GitHub trigger contract. The detailed comparison remains on `121a720…` pinned. [Delta since comparison][up-review-delta]

<a name="prüfungen"></a>

## Verification

- The investigation compares the API reference with the registered routes and the relevant methods of the subrouters. The baseline test for the completeness of the prefix dispatch was successful. [Router][router-core] · [Dispatch Test][prefix-dispatch-test]
- The baseline tests for GitHub normalisation, preset compilation, preset runtime behaviour and CEL v2 were successful. The two rules from the JSON example were additionally tested against the normalized PR label fixture. Matching label and matching sender ID result in a hit; other label, other sender ID and missing sender ID do not result in a match. This checks matching, not setting up the target hub or starting a real agent. [Normalization test][normalization-test] · [Preset-Tests][preset-tests] · [CEL-v2 Test][cel-v2-test]
- The additional run of selected tests of the full package `pkg/hub` ended without test result in the time limit. The statements about Ingress, Trigger-CRUD and Lifecycle are therefore based on handlers and versioned test cases, not on a completed local hub E2E run. [Ingress Test][gh-ingress-gate-test] · [Lifecycle Test][trigger-cas-test] · [E2E Test][gh-e2e]

<a name="offene-fragen-aus-der-recherche"></a>

## Open questions from the research

1. **Target hub and CI identity:** Are both experiments active? Which credential, which project/agent rights and which GitHub app assignment are CI available? In particular, compare the actual write rights for `dispatch_agent` and the project-specific binding path with the intended credential. The source code alone does not answer a deployment configuration.
2. **Responsibility for GitHub:** Should Terraform only manage triggers or hub installation entries, project binding and primary routing? Which instance has app configuration, secrets and repository shares? Set-up and rotation shall be decided separately from trigger CRUD.
3. **Rule and Action Policy:** Which GitHub user IDs, forks and bot senders are allowed? Which template, which agent role, which GitHub token strategy and which subject behavior are desired? Should Terraform store fixed CEL rules or compile and complement presets?
4. **Lifecycle and Import:** Should a pause forced by the Hub only be displayed or actively reset after restored source? Does an initial paused trigger have to be created without an activation window? How should the provider treat an unclearly answered Create and a `404` after credential/experiment change?
5. **Compatibility:** Which releases should the provider support? Whether existing v2 rules will work the same on the future target hub and which new fields are visible needs its own compatibility tests. The pinned upstream serves as a comparison here, not a baseline.

[baseline]: https://github.com/GoogleCloudPlatform/scion/tree/8333e761f381d4baa0ea8019712aa76ec97ea03d
[upstream]: https://github.com/GoogleCloudPlatform/scion/tree/121a72072bdd650713b7950f142608e42efd844e
[nightly]: https://github.com/GoogleCloudPlatform/scion/tree/83d05462ba7e912ce172d542f3fd4c3b1df609f1
[nightly-compare]: https://github.com/GoogleCloudPlatform/scion/compare/83d05462ba7e912ce172d542f3fd4c3b1df609f1...121a72072bdd650713b7950f142608e42efd844e
[nightly-presets-scim]: https://github.com/GoogleCloudPlatform/scion/blob/83d05462ba7e912ce172d542f3fd4c3b1df609f1/pkg/hub/server.go#L9770-L9810
[nightly-jira]: https://github.com/GoogleCloudPlatform/scion/blob/83d05462ba7e912ce172d542f3fd4c3b1df609f1/pkg/hub/server.go#L9868-L9874
[nightly-cel]: https://github.com/GoogleCloudPlatform/scion/blob/83d05462ba7e912ce172d542f3fd4c3b1df609f1/pkg/triggerrule/triggerrule.go#L35-L62
[compare]: https://github.com/GoogleCloudPlatform/scion/compare/8333e761f381d4baa0ea8019712aa76ec97ea03d...121a72072bdd650713b7950f142608e42efd844e
[release-index]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/LATEST.json#L1-L18
[api]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/docs-site/src/content/docs/reference/api.md#L6-L20
[agent-ref]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/docs-site/src/content/docs/reference/api.md#L24-L95
[cloud-ref]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/docs-site/src/content/docs/reference/api.md#L195-L329
[router-core]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/server.go#L9125-L9174
[router-cloud]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/server.go#L9176-L9207
[router-resources]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/server.go#L9209-L9232
[router-identity]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/server.go#L9238-L9266
[retired-policies]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_policies.go#L20-L36
[router-messaging]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/server.go#L9301-L9316
[router-admin]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/server.go#L9318-L9377
[router-usage]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/server.go#L9380-L9399
[router-rbac]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/server.go#L9401-L9416
[router-chat]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/server.go#L9418-L9479
[router-agent-only]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/server.go#L9482-L9504
[router-github]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/server.go#L9525-L9540
[router-integrations]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/server.go#L9514-L9585
[router-special]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/server.go#L9607-L9653
[web-proxy]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/web.go#L1289-L1320
[web-routes]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/web.go#L1665-L1690
[auth]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/auth.go#L319-L394
[auth-bearer]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/auth.go#L1028-L1087
[token-dispatch]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_auth.go#L1025-L1069
[deferred-auth]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/authorize_scheduled_agent.go#L30-L99
[api-errors]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/apierr/errors.go#L475-L599
[not-found]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/apierr/errors.go#L699-L703
[paging-limits]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/store/entadapter/schedule_store.go#L53-L67
[cursor-code]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/store/entadapter/message_store.go#L530-L560
[project-id]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_projects_core.go#L2780-L2812
[project-subroutes]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/project_subroutes.go#L54-L108
[project-crud]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_projects_core.go#L3209-L3253
[project-delete]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_projects_core.go#L4294-L4362
[project-collection]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_projects_core.go#L121-L131
[project-members]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_project_members.go#L122-L147
[project-member-principal]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_project_members.go#L747-L760
[project-providers]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_env_secrets.go#L3277-L3351
[project-triggers]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_projects_core.go#L2999-L3029
[agent-dispatch]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_agents_core.go#L5075-L5254
[broker-handlers]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_runtime_brokers.go#L252-L432
[broker-list]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_runtime_brokers.go#L76-L85
[broker-local]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/runtimebroker/server.go#L3590-L3617
[templates]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/template_handlers.go#L631-L694
[template-read]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/template_handlers.go#L691-L718
[template-collection]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/template_handlers.go#L251-L261
[template-files]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/template_file_handlers.go#L121-L161
[harness-routes]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/harness_config_handlers.go#L430-L602
[harness-collection]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/harness_config_handlers.go#L195-L205
[skills]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/skill_handlers.go#L173-L247
[skill-versions]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/skill_handlers.go#L925-L949
[skill-registries]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/skill_registry_handlers.go#L55-L96
[env-top]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_env_secrets.go#L475-L492
[secret-top]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_env_secrets.go#L1164-L1184
[secret-read]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_env_secrets.go#L2939-L3001
[broker-env]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_env_secrets.go#L3742-L3879
[git-ssh]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_git_ssh_key.go#L105-L157
[git-hosts]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_git_ssh_key.go#L388-L411
[git-host-scan]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_git_ssh_key.go#L479-L501
[schedules]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_schedules.go#L104-L254
[scheduled-events]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_scheduled_events.go#L257-L355
[gcp-list]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_gcp_identity_scoped.go#L139-L148
[gcp-item]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_gcp_identity_scoped.go#L315-L357
[users]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_users_core.go#L65-L75
[user-item]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_users_core.go#L196-L211
[groups]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_groups.go#L92-L101
[group-item]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_groups.go#L460-L510
[group-members]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_groups.go#L888-L905
[group-member-item]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_groups.go#L1407-L1438
[experiment-defs]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/experiments/registry.go#L1663-L1704
[experiment-route]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/experiments.go#L195-L213
[trigger-router]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_triggers.go#L488-L657
[trigger-catalog]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/authzop/catalog_projects.go#L1387-L1664
[trigger-auth]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/trigger_authz.go#L389-L470
[trigger-ceiling]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/trigger_authz.go#L126-L156
[trigger-action-auth]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/trigger_authz.go#L700-L815
[trigger-event-auth]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/trigger_authz.go#L1082-L1128
[exec-authorize]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/trigger_authz.go#L806-L895
[dispatch-validate]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/action_dispatch_agent.go#L220-L292
[dispatch-permissions]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/action_dispatch_agent.go#L1093-L1189
[trigger-source-check]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_triggers.go#L699-L730
[trigger-schema]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/ent/schema/trigger.go#L45-L55
[trigger-schema-index]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/ent/schema/trigger.go#L116-L125
[trigger-create-dto]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_triggers.go#L383-L396
[trigger-patch-dto]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_triggers.go#L488-L500
[trigger-create]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_triggers.go#L881-L954
[trigger-create-tx]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_triggers.go#L1096-L1208
[trigger-quotas]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/store/trigger_store.go#L26-L35
[trigger-list]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_triggers.go#L1222-L1259
[trigger-page]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/store/entadapter/trigger_store.go#L1540-L1601
[trigger-get]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_triggers.go#L1262-L1289
[trigger-patch]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_triggers.go#L1341-L1405
[trigger-match-patch]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_triggers.go#L1514-L1597
[trigger-patch-auth]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_triggers.go#L1708-L1850
[trigger-patch-tx]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_triggers.go#L1882-L1978
[trigger-pause]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_triggers.go#L1983-L2098
[trigger-resume]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_triggers.go#L2101-L2319
[trigger-delete]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_triggers.go#L2328-L2433
[trigger-history]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_triggers.go#L2436-L2461
[trigger-dto]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/trigger_response.go#L108-L226
[trigger-readback]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/trigger_response.go#L424-L634
[trigger-events]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_trigger_events.go#L35-L185
[trigger-fires]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_trigger_events.go#L229-L345
[trigger-simulate]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_trigger_simulate.go#L50-L203
[trigger-render]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_trigger_render.go#L43-L150
[rule-proposals]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_rule_proposals.go#L66-L130
[direct-agent-rule]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/rule_proposals.go#L1172-L1196
[direct-agent-patch]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/rule_proposals.go#L1279-L1301
[webhook-routes]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_webhook_endpoints.go#L108-L214
[webhook-ingress]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_hooks_ingress.go#L84-L159
[webhook-create]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_webhook_endpoints.go#L584-L785
[webhook-dto]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/trigger_response.go#L54-L104
[webhook-mutations]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_webhook_endpoints.go#L1252-L1384
[webhook-test]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_triggers_test.go#L309-L510
[trigger-cas-test]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_triggers_test.go#L607-L760
[trigger-gh-doc]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/docs-site/src/content/docs/hosted/user/triggers.md#L455-L475
[trigger-rules-doc]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/docs-site/src/content/docs/hosted/user/triggers.md#L141-L206
[trigger-actions-doc]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/docs-site/src/content/docs/hosted/user/triggers.md#L208-L347
[dispatch-event-context]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/docs-site/src/content/docs/hosted/user/triggers.md#L280-L287
[dispatch-template-trust]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/docs-site/src/content/docs/hosted/user/triggers.md#L289-L312
[cel-base]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/triggerrule/triggerrule.go#L409-L449
[cel-activation]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/triggerrule/triggerrule.go#L572-L619
[cel-v2-test]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/triggerrule/triggerrule_lists_test.go#L30-L97
[gh-gate]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/github_app_identity.go#L89-L106
[gh-config]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_github_app.go#L46-L183
[gh-hub-auth]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/authzop/catalog_hub.go#L846-L909
[gh-config-session-test]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/hub_integrations_token_test.go#L146-L183
[gh-setup]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/docs-site/src/content/docs/hosted/single-node/github-app.md#L23-L191
[gh-readiness-requires]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/github_app_identity.go#L41-L87
[gh-readiness]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/github_app_identity.go#L598-L666
[gh-bind]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_github_app.go#L630-L819
[gh-bind-auth]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/authzop/catalog_projects.go#L3295-L3325
[gh-association]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/github_app_association_authz.go#L169-L289
[gh-auto-project]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_projects_core.go#L1791-L1834
[gh-project-doc]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/docs-site/src/content/docs/hosted/user/github.md#L40-L145
[gh-install-list]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_github_app.go#L439-L493
[gh-install-item]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_github_app.go#L546-L623
[gh-install-store]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/store/entadapter/external_store.go#L465-L551
[gh-install-lifecycle]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/github_app_lifecycle.go#L70-L124
[gh-install-report]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_github_app.go#L499-L550
[gh-routing]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/github_app_repo_routing.go#L402-L606
[gh-project-config]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_github_app.go#L825-L998
[gh-project-read]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_project_github.go#L112-L198
[gh-source-router]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/trigger_source_registry.go#L321-L342
[gh-settings]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_github_trigger_settings.go#L177-L314
[gh-options]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_project_github_options.go#L187-L238
[gh-options-fetch]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_project_github_options.go#L311-L423
[gh-source]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/github_source_registration.go#L97-L255
[gh-ingress]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/github_app_route.go#L20-L25
[gh-signature]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/trigger/github/seams.go#L177-L247
[source-route-dto]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/trigger/source/route.go#L136-L175
[source-route]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/trigger/source/route.go#L248-L550
[source-route-errors]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/trigger/source/route.go#L675-L716
[gh-ingress-gate-test]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/github_webhook_ingress_test.go#L307-L355
[gh-ingress-install-test]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/github_webhook_ingress_test.go#L559-L619
[gh-ingress-sender-test]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/github_webhook_ingress_test.go#L620-L655
[gh-ingress-fanout-test]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/github_webhook_ingress_test.go#L681-L789
[gh-ingress-routing-test]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/github_webhook_ingress_test.go#L790-L895
[gh-ingress-dedup-test]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/github_webhook_ingress_test.go#L897-L975
[gh-ingress-lifecycle-test]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/github_webhook_ingress_test.go#L1115-L1158
[gh-lifecycle]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/github_app_lifecycle.go#L416-L529
[gh-lifecycle-pause-test]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/github_app_lifecycle_test.go#L1314-L1417
[gh-lifecycle-resume-test]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/github_app_lifecycle_test.go#L1536-L1654
[gh-normalize]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/trigger/github/normalize.go#L111-L175
[gh-normalize-types]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/trigger/github/normalize.go#L254-L315
[gh-pr-author]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/trigger/github/normalize.go#L385-L422
[gh-pr-fields]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/trigger/github/normalize.go#L953-L1011
[gh-label-delta]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/trigger/github/normalize.go#L1039-L1045
[gh-label-event]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/trigger/github/testdata/pull_request__labeled.golden.json#L1-L67
[gh-projection]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/trigger/github/project.go#L99-L237
[preset-handler]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_trigger_presets.go#L28-L157
[preset-label-schema]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/trigger/github/presets.go#L464-L501
[preset-label-compile]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/trigger/github/presets.go#L1042-L1142
[label-golden]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/trigger/github/testdata/presets/label_added__on_pr.golden.json#L1-L83
[normalization-test]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/trigger/github/golden_test.go#L135-L178
[preset-tests]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/trigger/github/presets_test.go#L564-L733
[prefix-dispatch-test]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/authzop/route_coverage_test.go#L1634-L1680
[gh-e2e]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/github_trigger_e2e_test.go#L504-L692
[up-preset]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/server.go#L9815-L9818
[up-chat-source]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/chat_source_registration.go#L30-L76
[up-jira-source]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/jira_source_registration.go#L55-L111
[up-trigger-dto]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/trigger_response.go#L209-L225
[up-trigger-chat-evaluate]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/trigger/evaluate.go#L488-L506
[up-ingress]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/server.go#L9912-L9921
[up-offline-start]: https://github.com/GoogleCloudPlatform/scion/commit/08b54b47b8a98c36cebc97e34e27838d1accc167
[up-offline-test]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/trigger_offline_start_oracle_test.go#L84-L138
[up-cel]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/triggerrule/triggerrule.go#L36-L83
[up-cel-activation]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/triggerrule/triggerrule.go#L645-L735
[up-project]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/project_subroutes.go#L60-L114
[up-scim]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/server.go#L9842-L9862
[up-snapshot]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/server.go#L9754-L9757
[up-review-delta]: https://github.com/GoogleCloudPlatform/scion/compare/121a72072bdd650713b7950f142608e42efd844e...e6f41dd03951a3574b5c1663949c518a4f3a8fdb

<a name="i04-access-constraints-audit-und-effektive-rechte"></a>

# I04: Access constraints, audit, and effective permissions

The basis is exclusively Scion [8333e761f381d4baa0ea8019712aa76ec97ea03d][baseline]. The decision follows [I04 in the implementation plan](../implementation-plan.md#p-and-i-project-and-access-management) and the [Provider specification](../provider-spec.md). The analysis uses router, handler, store and upstream tests. The provider tests only use local TLS fixtures with synthetic credentials.

<a name="freigegebene-lesesichten"></a>

## Supported read views

Paths are relative to `/api/v1`. Both data sources first call `GET /experiments` without `name`, using the same credential as the read. `experiments["hub.access_constraints"]` must be explicitly `true`. The experiment is off by default. A query by name does not reliably expose the flag. The provider does not query another view or enable the experiment. An open gate does not authorize the target route. A closed gate hides admin routes but stored constraints remain effective. [Experiment handler][experiments] · [Experiment definition][experiment-flag] · [Hub registration][routes]

- **`scion_access_constraints`:** `GET /admin/access-constraints` requires Hub-level `access_constraint.read`. A limited user access token (UAT) needs a Hub binding and the `access_constraint:read` selector. `project_id` sets `scopeType=project&scopeId=<UUID>`; the view remains `hub`. The list returns summaries. `maximum_permission_count` counts stored maximum permissions. It does not report effective permissions. The provider retains status, health, and time windows, including entries the Hub marks `degraded`. A record revision is a decimal string. [Route protection][guards] · [Authorization catalog][catalog] · [List][list] · [DTO][dto]
- **`scion_access_constraint_audit`:** `GET /admin/access-constraints/{id}/audit` independently requires `hub.audit.read`. A limited UAT needs a Hub binding and `hub_audit:read`. No earlier inventory or detail lookup is required. `_capabilities.actions` contains UI hints and does not establish audit permission. The `constraint_audit` view exposes only the operation, UTC time, and revisions before and after the change. Audit event IDs are validated in memory only. Actors, correlation, preview data, hashes, impact counts, changed fields, and free-form retention notes stay out of state. [Audit handler][audit] · [Audit DTO][dto] · [Store retention][history-store]

Both routes use `pageSize` (default 50, maximum 200) and `pageToken`. The provider validates all pages before writing state. It rejects incorrect target IDs, invalid records, repeated cursors, and inconsistent totals. The endpoints supply no snapshot. For audit events currently retained, `totalCountExact=true` is required. Each existing constraint retains at most 1,000 events. Permanent deletion removes the associated history. A valid empty `200` differs from `404`, which can hide a missing route, missing authorization, or missing target. The provider does not interpret such failures as deletion or an empty result. [List store][list-store] · [Audit handler][audit] · [Store history][history-store] · [Auth normalization][auth]

<a name="preview-job-und-commit-ermittelter-vertrag"></a>

## Preview, job, and commit: Verified contract

The following paths describe the baseline. They are not Terraform resources, actions or provider workflows.

<a name="preview-und-job"></a>

### Preview and job

1. `POST /admin/access-constraint-previews` requires `access_constraint.admin` at Hub level. A limited UAT requires `access_constraint:admin` and a Hub binding. The body contains `operation` (`create`, `update`, or `delete`), the draft for create and update, the target ID for update and delete, and `baseRevision` as a decimal string. The draft includes name, purpose, subject, scope, the full `maximumPermissions`, and time bounds. The project scope uses `id` in the draft and `projectId` in the read views. [Request DTO][requests] · [Handler][preview-route] · [Authorization catalog][catalog]
2. The handler calls `GeneratePreview` synchronously and responds with `200` and the result. The result includes, among others, `previewId`, Operation, Target, Draft-Hash, Classification, Completeness, Impact, Time Transitions, Lockout, `commitBlocked` and the Preview Token. `baseRevision` is a JSON number and is missing in revision 0 for Create. The token expires after five minutes. The synchronous calculation files an already successful in-memory job under the preview ID. `GeneratePreviewAsync` is not wired in the pinned HTTP path; the associated test calls the service directly. The provider must therefore not accept `202` and no asynchronous HTTP job creation. [Preview Handler][preview-route] · [Result DTO][preview-result] · [Service][preview-service] · [Service Test][async-test]
3. `GET /admin/access-constraint-previews/{jobId}` reads an existing job. `accepted`,`running`,`succeeded`,`failed`,`cancelled`. `GET …/{jobId}/result` delivers `200` after success, `409` without successful result and `404` with unknown ID. The routes have a Hub-Admin-Guard. When called up, there is no comparison with the original job actor; when committed, the token is tied to the actor. A restart can lose the in-memory job. [Job Handler][job-routes] · [Preview-Service][preview-service] · [Token verification][token]

<a name="mutation-und-bindung"></a>

### Mutation and binding

- **Create:**`POST /admin/access-constraints` sends the draft and`previewToken`;`201` delivers the detail and`auditId`, without `ETag`. **Update:**`PUT /admin/access-constraints/{id}` sends the full draft,`previewToken` and the expected revision as quoted`If-Match`. Without `If-Match` follows `428`. `200` provides detail, `auditId` and `ETag`. Both routes check first hub-read permissions and then admin right. [Route protection][guards] · [Create][create] · [Update][update]
- **Delete:**`DELETE /admin/access-constraints/{id}` requires a user session. The handler accepts the token in the JSON body or header `X-Preview-Token` and checks it against the current record revision. `200` delivers only `auditId`. This ID denotes a best-effort log entry, not a retrievable history entry. Recovery-deactivated constraints are not normally mutable. [Delete][delete] · [Governance][governance]
- The service checks HMAC, actor, operation, target ID, canonical draft hash, record revision, completeness, expiration, reuse and a fingerprint of the constraint state. The SHA-256 hash normalizes the order of permissions and time limits in UTC. In Delete without a draft, `draftHash` is the string `"null"`. The commit logic re-authorizes, classifies the mutation, checks administrative lockout and uses an expected revision for existing lines. Extended or mixed changes and shortened time windows are locked for limited UATs. Changes to the time window require additional authority. [Draft-Hash][draft-hash] · [Token verification][token] · [Governance][governance] · [Classification][classification]

<a name="offene-abnahme-vor-einer-schreibfreigabe"></a>

### Outstanding acceptance criteria for writes

Upstream tests prove rejection of modified drafts, wrong actor, wrong operation or target ID, wrong revision, expired or reused token and incomplete preview. They also demonstrate the detection of certain simultaneous changes to the constraint and the limitations for easing a constraint. This is not a binding between a confirmed effect set and the commit: The fingerprint records the number of constraints as well as the ID, revision and change time of the constraint in the relevant scope. It does not record role bindings, group memberships or Principal status and skips parts of store reading errors. Time can also change the actual effect. The commit does not receive an expected amount of effects and does not use a stable authorization revision over these inputs. Re-examination of authority and lockout does not bind the commit to the previously confirmed effect. [Fingerprint][fingerprint] · [Classification][classification] · [Preview tests][preview-tests] · [Governance-Tests][governance-tests]

A later release requires an HTTP-side proven contract for asynchronous generation and retrieval of results if I04 offers asynchronous previews. Such a client may only request the returned job ID, must observe timeout and token expiration and cancel if the result is missing, incorrect, incomplete or blocked. For each mutation, the hub operation, target, draft, original expected revision and released effect must be consistently tied up until commit. Tests must cover changed groups, role bindings, principal status and time limits between release and commit. The client may not replace an old plan revision with a newly read one and may not automatically rewrite or request a new token as a replacement for the release after a lost commit response. The preview token does not belong in state, URLs or diagnoses. Without this evidence, I04 remains limited to the two read views.

<a name="vertrag-mit-i02-effektive-rechte"></a>

## Contract with I02: Effective permissions

I02 must explicitly depict the authorization question and its scope. The Access Constraint list, audit summaries and dataset revisions do not provide any calculation or common revision tokens.

- **`GET /admin/effective-access`:**`principalType=user|agent` and `principalId`. Hub-`hub.audit.read`, for limited hub UATs`hub_audit:read`; no `hub.access_constraints` gate. The result with `scopeType=system` shows active binding number, matching active boundaries and intrinsic constraints. It is not a project or request decision. I02 must check type and ID in the request as well as the system scope in the result. The hub confirms the existence of the target, but does not return either type or ID in the result. [Effective Access][effective-access] · [Route protection][effective-guards]
- **`GET /admin/effective-permissions`:**`principalType=user`, `principalId`, optional `projectId`. The own, standard deactivated experiment `hub.effective_permissions` and hub-`role_binding.read` (`role_binding:read` for limited hub UATs) apply independently of I04. When specifying a project, `project.read` is also required; a missing or hidden project can provide `404`. The output separates Principal, Status Gate, Evaluation Time, Scope, Granted and Removed Permissions. I02 must validate Principal and Scope, obtain the status gate and separate the evaluation of a target identity from a concrete credential decision. Without hub-`access_constraint.read`, `removedBy` contains only the scope type and `redacted: true`; ID and name are empty. I02 must receive this editorial. The I04 inventory list must not supplement missing IDs, names and scopes. [Effective Permissions][effective-permissions] · [Eigenes Experiment][effective-flag] · [Dissolution][effective-resolver] · [Route protection][effective-guards]
- **`POST /authz/explain`:** Request-specific explanation with resource, action and optionally canonical permission. In `decision` mode, an HTTP `200` response can contain `allowed: false`. The `effective_permissions` mode instead provides an authorization evaluation. Self uses the calling credential with its scope boundary. another principal and comparison require hub audit right and a credential allowed for it. Provenance may be redacted. The decision-making process can write authorization audit. I02 must not use the POST silently as a side effect-free refresh or automatically call it as a fallback for a closed gate or missing rights. [Explain Handler][explain] · [Decision-Audit][decision-audit]

Acceptance tests for I02 must distinguish system and project, status gate, redacted provenance, missing gate, missing rights and hidden destination. For a request statement, they must also distinguish an explicit Deny decision from a rejected API request.

[baseline]: https://github.com/GoogleCloudPlatform/scion/tree/8333e761f381d4baa0ea8019712aa76ec97ea03d
[experiments]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_experiments.go#L28-L70
[experiment-flag]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/experiments/registry.go#L1784
[effective-flag]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/experiments/registry.go#L1075
[routes]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/server.go#L9409-L9416
[guards]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/route_metadata.go#L1384-L1420
[effective-guards]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/route_metadata.go#L1421-L1431
[catalog]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/authzop/catalog_identity.go#L1222-L1267
[dto]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_access_constraints.go#L254-L389
[list]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_access_constraints.go#L536-L592
[list-store]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/store/entadapter/access_constraint_store.go#L452
[audit]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_access_constraints.go#L728-L945
[history-store]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/store/entadapter/access_constraint_history_store.go
[auth]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/auth.go#L226-L294
[requests]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_access_constraints.go#L155-L252
[preview-route]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_access_constraints.go#L948-L1009
[job-routes]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_access_constraints.go#L1011-L1044
[preview-service]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/authz/accessconstraint/access_constraint_preview.go#L186-L329
[preview-result]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/authz/accessconstraint/access_constraint.go#L432-L482
[create]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_access_constraints.go#L1051-L1191
[update]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_access_constraints.go#L1194-L1350
[delete]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_access_constraints.go#L1353-L1450
[draft-hash]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/authz/accessconstraint/access_constraint_preview.go#L370-L413
[token]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/authz/accessconstraint/access_constraint_preview.go#L2217-L2357
[fingerprint]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/authz/accessconstraint/access_constraint_preview.go#L2363-L2403
[governance]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/authz/accessconstraint/access_constraint_governance.go#L308-L445
[classification]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/authz/accessconstraint/access_constraint_governance.go#L568-L655
[preview-tests]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/access_constraint_preview_test.go
[async-test]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/access_constraint_preview_test.go#L1371-L1415
[governance-tests]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/access_constraint_governance_test.go
[effective-access]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_admin_effective_access.go
[effective-permissions]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_admin_effective_permissions.go#L30-L162
[effective-resolver]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/authz_effective_permissions.go
[explain]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/audit_authz.go#L402-L605
[decision-audit]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/authz.go#L665-L740

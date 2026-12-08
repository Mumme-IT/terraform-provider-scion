<a name="f04-pre-start-hooks-und-injected-skills"></a>

# F04: Pre-start hooks and injected skills

See [Scion `8333e761`][baseline] and the
[API research](../../../docs/research/scion-api.md).

## Pre-start hooks

`NewPreStartHooksDataSource` provides the `scion_pre_start_hooks` list.
`NewPreStartHookDataSource` provides the `scion_pre_start_hook` lookup.
Both require `scope = "hub"` or `scope = "project"`. Only project scope
requires `project_id`. The individual lookup also requires `id`.
Both IDs are canonical lowercase UUIDs.

| Scope | List | Individual lookup |
| --- | --- | --- |
| Hub | `GET /api/v1/pre-start-hooks` | `GET /api/v1/pre-start-hooks/{id}` |
| Project | `GET /api/v1/projects/{projectId}/pre-start-hooks` | `GET /api/v1/projects/{projectId}/pre-start-hooks/{id}` |

The Hub registers [Hub hook routes][hub-routes] separately from
[project hook routes][project-routes]. The data sources report entries
only in the requested scope. They do not substitute a Hub list for an
empty project list or report an inherited hook. At runtime, an agent can
[fall back][fallback] to an active Hub hook. [Administrative lifecycle
hooks][admin-routes] are covered by O01.

State contains scope, project ID if applicable, hook ID, name, slug, and
status. Do not put secrets in names or slugs. The client does not retain
the script, description, or author identities. Project responses and
privileged Hub responses can still transmit the script over TLS.
Diagnostics use sanitized errors from the shared `hub.Client`. There
is no managed state to bind to a Hub with `EndpointFingerprint()`.

<a name="warum-kein-ressourcen-lebenszyklus-auf-dieser-baseline"></a>

### Why the baseline has no resource lifecycle

- [Create][create] always sets a new hook to `active` and atomically
  archives the previous active hook in that scope. There is no way to
  create an archived hook and activate it explicitly later.
- [Hub redaction][hub-redaction] hides scripts even from user access
  tokens with write permissions. The [Hub PUT][hub-put] and
  [project PUT][project-put] copy the previously read script into an
  update when the request omits it. The [store][update] writes that script
  without comparing a revision, so even a metadata PUT can overwrite a
  concurrent script update. Project mutations also require a
  [session or dev credential][project-auth] with the appropriate project
  permissions.
- [Activation][activate] archives other active hooks in the same scope.
  [Delete][delete] refuses to delete an active hook while other hooks
  exist. Deleting the last active project hook can restore Hub fallback.

The package provides no hook resource, Terraform import, or Action.
Look up existing Hub and project hooks separately by UUID. The provider
does not write, delete, or activate hooks.

## Injected skills

<a name="einzelne-projekt--und-benutzereinträge"></a>

### Individual project and user entries

- `NewInjectedSkillResource` provides `scion_injected_skill`.
- `NewInjectedSkillDataSource` looks up `scion_injected_skill` by entry
  UUID `id`. `NewInjectedSkillsDataSource` lists `scion_injected_skills`
  in the same scope.

`scope = "project"` requires `project_id`. `scope = "user"` requires
`user_id`, which must match the [identity verified via `/auth/me`][injection-auth-me].
The `/users/me` route cannot address another user's list. For resource
operations, the Hub base and principal must match state. Token rotation
for the same identity does not change the binding. For user POST and
DELETE, a user access token requires the
[Hub boundary and `user_skill_injection:update` scope][injection-user-write].
The Hub checks project access against the applicable project permission.

The [baseline][injection-types] distinguishes the entry UUID from the
referenced F03 skill UUID. `skill_uri` accepts non-secret
[`skill://` references or bank slugs][injection-uri]. A bare F03 UUID is
not a Hub lookup key. The provider passes the bank reference unchanged and
does not publish, download, or verify skill content. It does not manage
external URLs, queries, fragments, or credential URLs. The data sources
omit those URIs, set `skill_uri_redacted`, and do not retain enriched
skill names or slugs from the response. Do not put secrets in a URI or
`skill_as` alias: state contains bank references and valid aliases.

A `POST` to the collection creates one entry. The Hub assigns the UUID and
rejects duplicate URIs in the same scope. The provider confirms the entry
with a read by UUID. On conflict or an ambiguous create result, it does not
adopt an entry or repeat the POST. Check the list and import only a verified
entry. A UUID known only from a failed create does not establish ownership.
Import IDs are `project/<project UUID>/<entry UUID>` and
`user/<user UUID>/<entry UUID>`. Each entry has one Terraform resource owner.

An authorized [project][injection-project] or [user][injection-user]
list returns all entries [in that scope][injection-store-list]. A successful
complete list removes an entry from state if its UUID is absent. Errors
and partial responses cannot establish absence. DELETE checks the entry
UUID [in the project][injection-project-delete] or
[for the current user][injection-user-delete]. The provider verifies absence
in the same list. If the DELETE response is lost, the provider reads the
list again without sending a second DELETE.

The API has no item update. Terraform replaces the individual entry for a
change. This can leave a gap and assign a new UUID. With an unchanged URI,
`create_before_destroy` can fail the duplicate check. A collection PUT would
[delete existing entries and assign new UUIDs][injection-store-replace].
The provider never uses that path. `allow_progeny = true` applies only to
[user entries][injection-progeny]. `optional` and `allow_progeny` default
to `false`. Without `sort_order`, the Hub appends the entry.
[Concurrent POSTs][injection-project-create] can receive the same position.
Set explicit nonzero positions when required.

<a name="hub-aggregat-nur-lesbar"></a>

### Read-only Hub aggregate

`NewHubInjectedSkillsDataSource` provides `scion_hub_injected_skills`. It
reads `system` and `user_defined` separately through
[`GET /hub/settings/injected-skills`][injection-hub-get]. There is no resource
or `hub_injected_skills_set` Action. The [Hub PUT][injection-hub-put] replaces
the complete `user_defined` set and treats an omitted field as an empty list.
The route cannot address one entry or perform an isolated reset. The handler
reads the old `system` set, then writes the aggregate without comparing a
revision (`expectedRevision = -1`). [Platform seeding][injection-hub-seed]
also reads and writes the aggregate without revision comparison. Even an
explicit Action could overwrite concurrent changes to the Hub or system
set. A preflight GET cannot close this race.

[baseline]: https://github.com/GoogleCloudPlatform/scion/tree/8333e761f381d4baa0ea8019712aa76ec97ea03d
[hub-routes]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/server.go#L9218-L9221
[project-routes]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_projects_core.go#L3070-L3080
[admin-routes]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/server.go#L9358-L9359
[fallback]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_agent_create_helpers.go#L907-L950
[create]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/store/entadapter/project_pre_start_hook_store.go#L117-L169
[hub-redaction]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/hub_pre_start_hook_handlers.go#L31-L52
[hub-put]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/hub_pre_start_hook_handlers.go#L323-L387
[project-put]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/project_pre_start_hook_handlers.go#L253-L318
[project-auth]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/project_pre_start_hook_handlers.go#L344-L362
[update]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/store/entadapter/project_pre_start_hook_store.go#L204-L237
[activate]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/store/entadapter/project_pre_start_hook_store.go#L240-L284
[delete]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/store/entadapter/project_pre_start_hook_store.go#L287-L347
[injection-types]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/api/types.go#L963-L1004
[injection-project]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_skills_injection.go#L41-L109
[injection-user]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_skills_injection.go#L430-L475
[injection-progeny]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_skills_injection.go#L186-L203
[injection-auth-me]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_auth.go#L811-L890
[injection-uri]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/api/skill_uri_normalize.go#L36-L119
[injection-user-write]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_skills_injection.go#L405-L428
[injection-project-create]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_skills_injection.go#L159-L215
[injection-project-delete]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_skills_injection.go#L339-L400
[injection-user-delete]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_skills_injection.go#L639-L681
[injection-store-list]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/store/entadapter/skill_injection_store.go#L55-L115
[injection-store-replace]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/store/entadapter/skill_injection_store.go#L160-L200
[injection-hub-get]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_skills_injection.go#L688-L743
[injection-hub-put]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_skills_injection.go#L745-L826
[injection-hub-seed]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/platform_skills_seed.go#L74-L115

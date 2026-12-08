<a name="scion-verträge-für-t02"></a>

# Scion contracts for T02

The JSON fixtures represent selected fields from [Scion v0.4.0-preview.6 at
`8333e761f381d4baa0ea8019712aa76ec97ea03d`][pin]. All values are synthetic.
Paths are relative to `/api/v1`; `P` stands for `/projects/{projectUUID}`.

| GET | Response and checks |
|---|---|
| `P` | The project object is at the top level (`id`, `name`, `slug`). The [handler][project] requires `project.read` and can mask denial as `404`. |
| `/templates/{id}` | The [template object][template] is at the top level. For project-scoped templates, [`scopeId` determines the scope][scope]; `projectId` is not a substitute. The baseline uses only `active` templates with the matching project scope or global scope. `404` can indicate missing visibility. |
| `P/github` | The [project view][github] requires `project.read`. `association.installation_id` can be `null`. `authorized`, `verified`, and `write_allowed` are independent. `permissions.app_granted`, `requested`, and `effective` are distinct permission levels. `triggers_readiness` is absent when the GitHub trigger gate is disabled. |
| `P/triggers/dialects` | The [dialect list][dialects] requires `trigger.read` and the general trigger gate. The baseline needs `cel` with `admitted: true`. The list does not report the CEL version or verify the GitHub gate. |
| `/trigger-presets?source=github` | The [preset list][presets] requires authentication and both trigger gates. T02 expects `github.label_added` from `github` at version `1`. The data source does not compile a preset. |
| `P/trigger-sources/github` | The [source view][source] requires `project.read` and both trigger gates. `routing.status=none` is unambiguous only with one candidate. A missing status is not `none`. `ok` requires the target project to be the active primary project. `stale_primary` and routing warnings such as `multi_project_repo` block preflight. |

`checked_at` is the timestamp of the App metadata in the [Hub cache][cache].
The contract exposes no separate cache age for the association. `verified`
can rely on internal caches. Active project routing does not prove repository
access because [candidate selection][routing] ignores the stored installation
status. Preflight therefore also blocks `repo_not_accessible` when the routing
otherwise matches. Success only verifies the prerequisites that were read.
It does not verify fresh token issuance, delivery, or agent dispatch.

The HTTPS fixtures allow only the named GET calls with the synthetic
project credential. They return `can.bind=false` and `can.discover=false`.
The test does not need a GitHub App administrator. In the pinned Hub, a
project-scoped user token needs [`trigger:read`][dialect-auth] for the dialect
and [`project:read`][source-auth] for the GitHub source view on the target
project. `project:read` alone is insufficient. The [preset list][preset-auth]
requires no additional scope. A project template requires read permission
for that template.

These fixtures check the provider contract. They do not prove permissions
on a running target Hub. In `GET P`, the Hub can backfill missing project
groups from older data without assigning role bindings. For the baseline,
the prepared project's groups should already exist.

<a name="einbindung"></a>

## Integration

The four constructors receive the provider's `*hub.Client` through
`DataSourceData`. The client adds the API base, decodes the response, and
returns sanitized errors. Each data source expects HTTP 200.

`scion_project` takes the UUID as `id` or the hosted reference as
`project_ref`. Use the canonical `id` output to refer to the project.
For a project-scoped `scion_template`, specify `project_id`.
`scion_project_github_trigger_settings` expects `project_id`, `repository`
(`owner/repo`), and `installation_id`. On success, the preflight returns the
project UUID as `id`. The trigger can use that output as `project_id`.

[pin]: https://github.com/GoogleCloudPlatform/scion/tree/8333e761f381d4baa0ea8019712aa76ec97ea03d
[project]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_projects_core.go#L3919-L3979
[template]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/template_handlers.go#L691-L743
[scope]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/authz_capabilities.go#L76-L97
[github]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_project_github.go#L29-L198
[dialects]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/trigger_rules.go#L60-L113
[presets]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_trigger_presets.go#L45-L68
[source]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_github_trigger_settings.go#L314-L434
[cache]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/github_app_identity.go#L602-L666
[routing]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/github_app_repo_routing.go#L140-L165
[dialect-auth]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_triggers_test.go#L4097-L4168
[source-auth]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_github_trigger_settings_test.go#L711-L770
[preset-auth]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_trigger_presets_test.go#L303-L320

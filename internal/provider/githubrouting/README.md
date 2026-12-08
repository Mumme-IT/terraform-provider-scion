<a name="g05-github-routing-und-projektquellen"></a>

# G05: GitHub routing and project sources

| Terraform type | Constructor |
| --- | --- |
| Resource `scion_github_repo_routing` | `NewRepoRoutingResource` |
| Data source `scion_github_repo_routings` | `NewRepoRoutingsDataSource` |
| Data source `scion_project_github_trigger_source_settings` | `NewProjectTriggerSourceSettingsDataSource` |
| Data source `scion_project_github_options` | `NewProjectOptionsDataSource` |
| Action `scion_project_github_trigger_settings_set` | `NewProjectTriggerSettingsSetAction` |

`scion_project_github_trigger_source_settings` is separate from the
existing T02 data source `scion_project_github_trigger_settings`, which
performs the blocking readiness check.

<a name="primärrouting"></a>

## Primary routing

`scion_github_repo_routing` manages only the explicit primary target for
an installation and repository. G04 manages the project binding. Import
uses `installationID/owner/repo`, for example `101/testorg/shared`.
The installation ID must be positive and `owner/repo` must be lowercase.

The Hub also returns candidates without an explicit target. It reports
stored targets independently of the candidate list. `stale_primary`
preserves the stored target ID even if the Hub no longer reports a
candidate. Create does not adopt existing targets. The provider rejects
updates to a stale primary and deletes only with `?installation=…`.

The provider verifies the installation, Hub, and identity before removing
state for a confirmed absence. A `404` from the installation, routing,
or project endpoint is not sufficient. If the target ID changes externally,
the provider preserves the previous state. Verify the change and explicitly
reimport the target if needed. Candidate lists may be cached or truncated.

The Hub has no routing revision or conditional PUT or DELETE. The provider
compares the current target with state before mutation and confirms the
result with GET. Use one writer per route across Terraform states and
other clients.

<a name="projektquellen"></a>

## Project sources

The data sources and Action require the project UUID, installation, and
repository. They verify the binding at the project GitHub endpoint.
The settings data source returns toggles, text length in bytes, and
sanitized status values. It does not store response text or raw errors.
The Action sets both fields with at most one PUT and verifies the result
with GET. It does not own state or offer reset or destroy. Input text can
appear in Terraform plans and on GitHub.

The options data source distinguishes complete empty lists, truncated
lists, errors, and unverifiable cache entries. Labels and branches can
include private names. The Hub does not tag cache entries with an
installation ID or project revision. `fetched_at` uses the Hub clock at
the end of the original cache fill, including on cache hits. The writer
sets `updated` with `time.Now()` when it writes the project. This timestamp
does not identify a commit or revision.

The provider checks the project binding and `updated` before and after
retrieval. It returns labels and branches only if the binding remains
verified, `updated` is unchanged, and `fetched_at` is more than 15 seconds
later than `updated`. The cache fill has a 15-second timeout. If `updated`
changes or the interval is too short, the values stay empty and the status
is `unverified_cache`. This check assumes synchronized Hub and writer
clocks. It does not prove cache provenance or replace atomic version
checking. The Hub reads `commands_in_use` directly from project triggers.

The settings handler writes a complete project snapshot in the Hub.
G04 writes and the G05 Action share a per-project lock within the same
provider process. The G05 Action holds the lock from preflight through
readback. Coordinate writes to the same project from other processes
or clients separately.

<a name="gepinnter-scion-vertrag"></a>

## Pinned Scion contract

Checked on `8333e761f381d4baa0ea8019712aa76ec97ea03d`:

- [Router: Permissions and gates][router], [Candidates and stored targets][routes],
  [PUT and DELETE][writes], [Installation GET][installation].
- [Project binding and GitHub scope][binding], [Project snapshot for the Options cache][project].
- [Settings DTO, permissions, and snapshot write][settings], [Stored snapshot fields][store].
- [Project timestamp][project-time], [Hub clock][hub-clock].
- [Options DTO and Cache Key][cache], [Options gates, cache, and retrieval][options].

[router]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/server.go#L9525-L9538
[routes]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/github_app_repo_routing.go#L141-L442
[writes]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/github_app_repo_routing.go#L444-L640
[installation]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_github_app.go#L546-L565
[binding]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_project_github.go#L142-L193
[project]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/store/models.go#L1243-L1279
[settings]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_github_trigger_settings.go#L80-L335
[store]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/store/entadapter/project_store.go#L376-L442
[project-time]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/ent/schema/project.go#L72-L77
[hub-clock]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_github_app.go#L996
[cache]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_project_github_options.go#L33-L68
[options]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_project_github_options.go#L185-L420

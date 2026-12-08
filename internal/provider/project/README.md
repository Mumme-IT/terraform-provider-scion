<a name="p01-projekte-und-transfermetadaten"></a>

# P01: Projects and transfer metadata

`scion_project` creates a Hub project with `POST /api/v1/projects`. It manages
the name and, when configured, the slug, full custom label set, and project
template flag. Labels are stored in Terraform state and must not contain
secrets. Unconfigured optional fields are observed only. The resource does
not change owners, broker assignments, project settings, or registered
directories. `git_remote` shows the normalized remote of an existing
project. The first version only creates projects without a Git remote.

`terraform import scion_project.example PROJECT_UUID` imports an existing
project without mutating it or requiring a broker or transfer approval.
`/projects/register` links existing checkouts and brokers. `/projects/import`
reads a bundle and can create several objects. The operator owns both
workflows, as well as cloning and file or bundle transfer.

Create and import store a fingerprint of the normalized Hub API base URL.
A different URL stops the resource before its first HTTP request, even
when the other Hub contains the same project UUID. For old unbound state,
independently verify the Hub and UUID before reimporting.

`GET /api/v1/auth/me` identifies the managing principal. The provider stores
only a fingerprint of the principal type and user UUID. A renewed token for
the same user is valid if its project scope matches. The pinned Scion commit
admits Hub- and project-bound user access tokens on this route regardless
of their permission selectors. CI needs no additional permissions for this
check. The Hub still authorizes each project operation separately.

If the profile returns `403` or `404`, or identifies no supported principal,
the provider initially binds only the API base URL. Until positive identity
verification, it cannot detect a change of principal at the same URL. After
verification, a different principal or unverifiable profile blocks all
project requests. The URL binding cannot detect a different Hub backend
behind the same URL.

`is_template` marks a project as a source for project clones. It does not
create an agent template. The separate POST requires `project.update`,
`project.clone`, and a user identity. The Hub can reject marking when
agents exist. Labels under `scion.io/` and `scion.dev/` are not configurable.
The provider echoes existing reserved labels in a label PATCH because the
Hub replaces the entire map. The baseline offers no revision comparison for
project PATCH, template marking, or delete. Coordinate changes across writers.

If creation succeeds but verification or marking later fails, Terraform
reports the UUID and stores `creation_incomplete`. Terraform may mark the
instance as tainted. The provider blocks automatic replacement. Verify the
UUID in the Hub. If necessary, remove only the Terraform state entry and
reimport the same UUID.

Destroy sends a project DELETE without `force`. `204` confirms the Hub
cascade without reported retained storage. `200` with `storageKept`
confirms the cascade and reports retained storage as a warning. The provider
does not clean up that storage. An ambiguous response triggers a read-only
check, and `deletion_unconfirmed` blocks further mutations. The operator
checks the project and storage and reimports only a confirmed existing
project. The shared client does not distinguish the two project GET `404`
responses. The provider therefore retains state on `404`, even after
external deletion.

`scion_projects` lists visible projects in the selected template category
and follows Hub cursors. It does not confirm absence on the Hub.
`scion_project_export_inventory` and `scion_project_import_checklist` read
selected metadata under `project.template_bundles`; they do not download
files or store secret values. Export inventory requires `project.update`,
a user identity, and the token boundary `project.export`. The import
checklist requires `project.read`. The individual `scion_project` data
source is part of T02.

P02, P03, and F05 can use `scion_project.example.id` as the project UUID.
Membership and ownership, settings and messaging policies, and shared
directory registrations have separate contracts and write paths. Project
DELETE can cascade to these objects. Terraform dependencies should
reference the project UUID directly.

The contract was verified against Scion commit
`8333e761f381d4baa0ea8019712aa76ec97ea03d`. Relevant sources are
`pkg/hub/handlers_projects_core.go`, `project_template_handlers.go`,
`project_delete_storage_kept.go`, `project_export_handlers.go`, and
`project_import_handlers.go`. `handlers_auth.go` and
`identity_governance_token_test.go` establish the profile contract. Local
Terraform contract tests use TLS fixture servers rather than a live Scion Hub.

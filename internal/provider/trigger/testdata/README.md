# T04: Wire fixtures

The JSON files contain synthetic IDs and tasks. They were checked against
Scion source at `8333e761f381d4baa0ea8019712aa76ec97ea03d`. They are not from
a live run.

- [`create.json`](create.json) follows
  [`CreateTriggerRequest` and the create handler][create]. The GitHub source
  ID is empty. The handler sets `active`; the request contains neither a status
  nor a revision.
- [`read.json`](read.json) follows [`TriggerResponse`][response] and
  [canonical list projection][projection]. The pinned
  [PR label preset fixture][preset] is the reference for the type, rule, and
  form. Legacy singleton mirrors are not part of the definition.
- [`patch-metadata.json`](patch-metadata.json) and
  [`patch-rules.json`](patch-rules.json) follow
  [`UpdateTriggerRequest`][create] and [match PATCH behavior][match].
  Requests can send empty values explicitly. Updating rules or types without
  a form removes the stored form. A PATCH for name, description, or limits
  preserves it.
- The [ETag producer][etag] returns the revision in quotation marks.
  The [If-Match parser][if-match] accepts only positive revisions.
  The [update handler][revision] accepts `expectedRevision: 0` in the body.
- A [handler test][roles] shows that echoing the stored default role for
  paired actions preserves it. Omitting it resolves the role again.
  `effectiveAgentRole` is not a write argument.

[`resource.tf`](resource.tf) uses the pinned preset fixture through a local
HTTPS stub. When the criteria change, the Terraform adapter plans to remove
an undeclared form. When the criteria do not change, it preserves the imported
form. The wire contract checks structure and version. It does not compile a
preset or derive a form from CEL.

Confirming absence requires the exact [item `404`][item], the same HTTPS API
base, the same user according to [`auth/me`][identity], and a successful
response for the canonical [parent project][project]. Otherwise state is
preserved. Checks before and after the operation report visible conflicts.
They cannot prevent concurrent changes at revision `0`, metadata-only changes,
or changes between GET and DELETE.

[create]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_triggers.go#L385-L500
[response]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/trigger_response.go#L107-L218
[projection]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/trigger_response.go#L532-L633
[preset]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/trigger/github/testdata/presets/label_added__on_pr.golden.json#L1-L54
[match]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_triggers.go#L1496-L1590
[etag]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_triggers.go#L748-L750
[if-match]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_access_constraints.go#L2063-L2079
[revision]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_triggers.go#L1380-L1404
[roles]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/trigger_installation_default_role_test.go#L532-L639
[item]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_triggers.go#L1262-L1289
[identity]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_auth.go#L811-L891
[project]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_projects_core.go#L3928-L3984

# Trigger definition fixtures

These are reduced contract fixtures from Scion baseline
`8333e761f381d4baa0ea8019712aa76ec97ea03d`. They omit unrelated response
fields. Agent IDs and names are examples. Tests only read and encode JSON.
The resource contract tests in `internal/provider/trigger` also exercise
Terraform against a loopback HTTP fixture. The fixture stores definitions;
it never runs actions.

- `actions_messages_and_exec.json` and `actions_redacted_exec.json`: see
  `pkg/hub/trigger_actions_p9_test.go`, `TestTriggerActions_PerElementExecRedaction`.
  The exec fixture uses inert `["true"]` argv data in place of upstream test
  argv. The viewer response omits the command and contains its redaction
  marker, argument count, and digest. `pkg/hub/trigger_exec_test.go`,
  `TestTriggerExec_AuthoringRefusalsAndCaps`, covers missing experiments,
  permissions, and replay protection at the Hub.
- Ordered replacement, the action count boundary, and per-action authority are
  covered by `TestTriggerActions_APIContractAndScheduleRefusal`,
  `TestTriggerActions_ExecRateCapIgnoresNonExecSiblingsInMixed8ActionTrigger`,
  and `TestTriggerActions_PerActionAuthorityAndAgentMode` in
  `pkg/hub/trigger_actions_p9_test.go`.
- `legacy_github_comment.json`: the `action` from
  `pkg/hub/trigger/github/testdata/presets/cli_create_request__issue_opened_comment.golden.json`.
  The same DTO is the legacy response projection in `pkg/hub/trigger_response.go`.
- `actions_dispatch_authority.json`: the dispatch template, task, and ack are
  from `pkg/hub/trigger/github/testdata/presets/cli_create_request__pr_opened_dispatch_ack.golden.json`.
  The stored `baseline` role and effective `readonly` role are from
  `pkg/hub/trigger_installation_default_role_test.go` (GET after the project cap
  is lowered). The second element illustrates an explicit role, and the fixture
  adds fields from `TriggerActionSpec` to exercise extended dispatch encoding.
- `subject_notify_form.json`: subject mode, window, and typed form fields are
  from `pkg/hub/trigger/github/testdata/presets/pr_updated__default.golden.json`.
  The default subject dialect is from `pkg/hub/trigger_rules.go`. Notification
  defaults, target permission checks, and partial updates are covered in
  `pkg/hub/trigger_notify_test.go`, `TestTriggerNotify_AuthoringValidationAndRevisionBump`.
  See `pkg/hub/handlers_trigger_presets_test.go`,
  `TestTriggerPresets_MatchFormRoundTripAndPatchClear` and
  `TestTriggerPresets_DetachFormOnlyPatchAndRevisionConflict`, for PATCH semantics.

The resource accepts the six GitHub form IDs represented by the baseline
default goldens. It preserves typed fields but does not recompile forms or
turn suggested actions into configuration. Subject expressions use the
baseline CEL dialect (`pkg/hub/trigger_rules.go`). Omitting `notify` leaves
an existing policy intact; set `user_notice = false` and omit both target
selectors to disable delivery (`pkg/hub/handlers_triggers.go`). GitHub comment
authoring drops explicit empty `untrustedVars` before validation, so the
provider rejects that input rather than letting it acquire opt-ins
(`pkg/hub/action_github_comment.go`).

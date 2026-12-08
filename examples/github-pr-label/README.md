<a name="scion-review-agent-bei-einem-neuen-pr-label"></a>

# Scion: Start a review agent when a PR label is added

This example manages the `pr-label-review` trigger in an existing Scion project. The trigger starts an agent when the configured GitHub sender adds the `agent:review` label to a pull request. An event that adds a different label does not match, even if the target label is already present. The preset rules exclude fork PRs and bots. The extra CEL rule compares `sender_id` as a decimal string and rejects events without it. The PR author, login, and installation ID are not substitutes for the sender ID.

The agent uses the literal ID of the existing template and a GitHub installation token. Its fixed task reads the context from `SCION_TRIGGER_EVENT_FILE`. The definition does not check out the PR branch or post a comment. Because the sender rule adds to the preset rules, `match.form` is unset. The operator manages the GitHub App, installation, project, routing, and template.

**Status:** `terraform validate` passed with a local provider build on Terraform 1.11.4 and 1.14.9. Automated end-to-end testing is deferred. The operator tests the trigger in their own project. This example does not verify a live run or satisfy T08 acceptance.

<a name="voraussetzungen"></a>

## Prerequisites

- Terraform Core 1.11 or later and a `mumme-it/scion` build that provides the data sources and `scion_trigger` used here. The example does not need Terraform Actions. The optional pause and resume Actions require Core 1.14 or later. The reference is [Scion `v0.4.0`](../../docs/compatibility.md#stable-release-verification). For acceptance, verify the provider build and the deployed Hub.
- An existing project with the expected GitHub remote and an active global or project-scoped agent template. The template lookup uses the project ID in either case. A template with the same name in another scope is not a substitute. The runtime broker must make the event file available to the agent.
- Enable `hub.triggers` and `hub.github_triggers`. Configure the GitHub App with a reachable HTTPS ingress and grant its installation access to the repository.
- `scion_project_github_trigger_settings` checks CEL, the preset, the project binding, the repository, the installation, permission metadata, and routing through read-only calls. The trigger takes its project ID from this lookup. A lookup error blocks the plan. The check does not verify trigger write permissions, token issuance, webhook delivery, or an agent start.
- The CI user credential needs the relevant read permissions and `trigger.list`, `trigger.read`, `trigger.create`, `trigger.update`, and `trigger.delete`. Dispatch needs `agent.create` and permission to delegate the effective agent role. GitHub App administrator permissions are not required.

<a name="lokalen-build-validieren"></a>

## Validate a local build

If a published provider is not available, validate a local build from the repository root:

```sh
build_dir="$(mktemp -d)"
go build -o "$build_dir/terraform-provider-scion" .
cat > "$build_dir/terraform.rc" <<EOF
provider_installation {
  dev_overrides {
    "registry.terraform.io/mumme-it/scion" = "$build_dir"
  }
  direct {}
}
EOF
TF_CLI_CONFIG_FILE="$build_dir/terraform.rc" terraform -chdir=examples/github-pr-label validate
```

Skip `terraform init` in this mode. `terraform validate` checks the example against the local provider schema without Hub access or credentials. The protected environment steps below require an approved installation source.

<a name="plan-apply-und-refresh"></a>

## Plan, apply, and refresh

Work in `examples/github-pr-label`. Set `SCION_ENDPOINT` to the Hub's HTTPS base URL without `/api/v1`. Supply `SCION_TOKEN` through the protected environment. Keep the token out of Terraform variables, `*.tfvars`, outputs, and logs. This keeps the provider secret out of the configuration that feeds the plan and state.

| Terraform input | Value |
|---|---|
| `TF_VAR_project_id` | UUID of the verified target project |
| `TF_VAR_template_id` | UUID of the active global or project-scoped agent template |
| `TF_VAR_repository` | Expected GitHub repository as `owner/repo`, without a URL |
| `TF_VAR_installation_id` | Expected GitHub App installation ID as a positive integer no greater than `9223372036854775807` |
| `TF_VAR_sender_id` | Positive numeric GitHub user ID of the authorized sender, for example `12345678` |

Run the following steps in the protected environment. Make the provider and version available from the approved installation source. Store state with encryption and restricted access. Keep saved plans in the protected workspace.

```sh
terraform init
terraform validate
terraform plan -out=create.tfplan
```

**The trigger is active as soon as it is created.** The baseline cannot create a paused trigger. Pausing later does not eliminate the initial window when it is active. If that window is unacceptable, do not apply the create plan.

Review the saved plan. A new trigger must show exactly one addition for `scion_trigger.review`. Verify that `match.types` contains only `github.pull_request.labeled`. The first rule must check the label change and the PR, fork, and bot attributes. The second rule must allow only the approved sender ID. Verify the template ID, project, and single dispatch action. After approval, apply that exact plan with state locking and the same Hub and authorization scope. Applying a saved plan does not guarantee another readiness check. If binding, routing, or permissions changed since planning, generate and approve a new plan.

```sh
terraform apply create.tfplan
```

After creation, verify the trigger ID and status in the expected project. Then create a second normal plan and a refresh-only plan:

```sh
terraform plan -detailed-exitcode
terraform plan -refresh-only -out=refresh.tfplan
```

The second normal plan must be empty (exit code `0`; `2` means changes and `1` means failure). The refresh-only plan shows external changes to the observed state. Run `terraform apply refresh.tfplan` only to accept reviewed changes into state. A refresh-only apply does not change the trigger definition in the Hub. A later normal plan shows whether the definition differs from the configuration.

<a name="unklare-anlage-und-import"></a>

## Recover from an uncertain create and import

A timeout, cancellation, or `5xx` after the POST does not prove that creation failed. A name conflict is also not a reason to repeat the apply or choose a replacement name.

1. Stop all runs that can write. If the response or diagnostic includes a trigger UUID, read that item in the verified Hub and target project. Otherwise, read every page of the trigger list in the target project and look for the exact name `pr-label-review`. Read each candidate's individual definition.
2. Compare the project, source, rules, actions, and template with the planned definition. Matching configuration does not prove ownership. An empty, restricted, or incomplete view does not prove absence. If evidence is inconclusive, do not create or adopt the trigger until the operator confirms existence and ownership.
3. Import only a verified definition explicitly approved for adoption. If the target state already lists the verified UUID under `scion_trigger.review`, readback is sufficient. Plan a new create only after confirming absence.

Import with the same inputs and Hub identity. For an isolated import test, block writes from the previous owner. Only one state may manage writes to the trigger at a time.

```sh
terraform import scion_trigger.review 'PROJECT_UUID/TRIGGER_UUID'
terraform plan -detailed-exitcode
```

Replace both placeholders with canonical UUIDs. The trigger name, delivery GUID, and event ID are not trigger UUIDs. Import reads the definition and updates state. It does not create or toggle the trigger. Review any drift in the plan before approving a correction.

<a name="externe-pause-und-konkurrierende-änderungen"></a>

## External pauses and concurrent changes

`status` and `status_reason` are observed values. Import, refresh, and definition changes preserve an external pause. If revisions conflict, read again, create a new plan, and get fresh approval. A stale plan must not overwrite the newer definition.

Revoking repository access can leave the trigger `paused` with the reason `source_deleted`. Resolve access outside Terraform. Restoring access does not resume the trigger. Resume is a separate operation that requires explicit approval and a fresh check of the source and permissions.

<a name="manueller-projektcheck-und-spätere-sandbox-abnahme"></a>

## Manual project check and later sandbox acceptance

Run the manual project check only in an authorized project. Unprivileged PR jobs use only local fixtures. Later T08 acceptance still requires T05, T07, and a separate sandbox with a dedicated repository and a protected job. Use only short-lived, scoped credentials. The steps below describe that acceptance; they were not run here.

1. Verify create, readback, and an empty second plan. Import the trigger into isolated state and keep writes from the previous owner blocked.
2. Verify that a normal plan detects an external CEL change. Apply the correction using the revision from that plan. Separately verify that a stale plan cannot overwrite a newer definition.
3. Pause the trigger externally. Verify `paused` after import, refresh, and a definition change. Test repository access removal only in a separate, authorized fixture. Verify `source_deleted`, rejection of resume without access, and explicit resume after access is restored.
4. Verify the real GitHub label event and negative cases from the [end-to-end case matrix](../../docs/implementation-plan.md#end-to-end-test-matrix-for-t06t08). Correlate the delivery, event ID, and Terraform trigger ID with the terminal fire. For the match, verify `dispatch_agent`, `status=fired`, and the started agent, including its template and event file. Neither `202` nor a simulation confirms an agent start.
5. Test trigger deletion only with separate approval. Finish already started agents separately. Do not delete the supplied parent objects.

Redacted CI evidence includes the build and versions, credential class, IDs, counts, and statuses. Do not publish secrets, task contents, payloads, raw plans, or state dumps. T08 remains open until T05, T07, and the protected sandbox run are verified.

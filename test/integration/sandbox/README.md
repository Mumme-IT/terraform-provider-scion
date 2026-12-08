<a name="t07-lesender-nachweis-einer-github-delivery"></a>

# T07: Read-only verification of a GitHub delivery

This tool checks the positive case and redelivery from the
[test matrix](../../../docs/implementation-plan.md#end-to-end-test-matrix-for-t06t08)
against an approved sandbox. It creates and deletes nothing.
The operator applies the label and requests redelivery in GitHub.
The check applies to Scion `8333e761f381d4baa0ea8019712aa76ec97ea03d`.

<a name="voraussetzungen-vor-jeder-delivery"></a>

## Prerequisites for each delivery

- The operator confirms the Hub build, HTTPS origin, operator identity,
  project, Terraform trigger ID, GitHub installation, dedicated repository,
  and routing exclusively to this project. The trigger and GitHub gates,
  queue, workers, and intended runtime broker are active.
  The read-only preflight below does not replace these checks.
- Use a disposable PR from the same repository without the `agent:review`
  label. The verified human GitHub user applies the label themselves.
  Match the numeric sender ID, regardless of who authored the PR.
- An approved template includes the unchanged
  [`event_file_probe.py`](event_file_probe.py) under `/opt/scion-t07/`.
  The broker supports files in the broker home and keeps the test agent
  `running` until the check finishes. The trusted test harness runs the
  command below as the initial task. It must not follow instructions
  from the PR, the event, or free-form agent output. The operator must be
  able to attribute the process exit code and output to this specific agent
  in the approved broker.
- The trigger definition in Terraform state has both
  [CEL rules from the specification](../../../docs/provider-spec.md),
  subject mode `new`, and one `dispatch_agent` action with a template UUID
  and `githubToken: "installation"`. Do not set a branch, `ackComment`,
  ephemeral mode, `untrustedVars`, or `noAuth`. For this protected probe
  only, replace the T08 example's general review task with the exact
  value of `PROBE_TASK` from [`verify.py`](verify.py):

  ```hcl
  task = "Run python3 -I /opt/scion-t07/event_file_probe.py once. Do not run other commands, print the event file, or change anything."
  ```

  Keep the normal review example HCL unchanged.

- The operator confirms the budget, cleanup responsibility, and a
  short-lived Hub bearer token with complete read access only in the test
  project. The token must be able to read the trigger, events, project-wide
  fire list, and affected agents, including deleted agents. Restricted
  visibility prevents a conclusive check for duplicates. Make no changes
  to the trigger, agent, or sandbox until verification finishes. This
  includes cleanup, restarts, and agent reincarnation. Afterward, only the
  operator cleans up their own test objects.
- Run this only on a protected Linux computer with Python 3.10 or later.
  Supply the dedicated bearer token from the secret manager as
  `SCION_T07_READ_TOKEN`. Do not use shell tracing, token arguments,
  `gh` credentials, or an App secret. Create the files in a private
  directory outside the repository (`umask 077`). The script rejects
  symbolic links and inputs that other users or groups can access.

<a name="ablauf"></a>

## Procedure

1. Before applying the label, synchronize the Unix clock with the Hub
   and create a private `scope.json`. Use UUIDs from the verified scope.
   Record the UTC timestamp **before** the delivery. Write the repository
   name in lowercase.

   ```json
   {
     "hub": "https://sandbox.example.invalid",
     "hub_build": "8333e761f381d4baa0ea8019712aa76ec97ea03d",
     "project_id": "11111111-1111-4111-8111-111111111111",
     "trigger_id": "22222222-2222-4222-8222-222222222222",
     "template_id": "33333333-3333-4333-8333-333333333333",
     "broker_id": "44444444-4444-4444-8444-444444444444",
     "installation_id": "172",
     "repository": "octo-org/octo-repo",
     "pr_number": "42",
     "sender_id": "201",
     "run_started_at": "<RFC3339 UTC timestamp>"
   }
   ```

   After operator approval, read the stored trigger contract:

   ```sh
   python3 -E -s -B verify.py --authorized-sandbox --scope "$scope" --preflight
   ```

2. The operator applies the label and opens the actual `pull_request`
   delivery under **Advanced → Recent Deliveries** in the GitHub App.
   Save only the `X-GitHub-Delivery` request header GUID, HTTP status,
   and Scion response receipt in `first.json`. Do not save request
   bodies, signatures, other headers, or full-page screenshots.
   All IDs in this example are fictitious:

   ```json
   {
     "http_status": 202,
     "request_delivery": "55555555-5555-4555-8555-555555555555",
     "response": {
       "status": "queued",
       "delivery": "55555555-5555-4555-8555-555555555555",
       "events": [{
         "project_id": "11111111-1111-4111-8111-111111111111",
         "event_id": "66666666-6666-4666-8666-666666666666",
         "status": "queued"
       }]
     }
   }
   ```

3. Read the initial processing result and find the agent ID in the
   protected output. Exit code `2` after a visible start intentionally
   means verification is still incomplete.

   ```sh
   python3 -E -s -B verify.py --authorized-sandbox --scope "$scope" \
     --receipt "$first" --protected-evidence
   ```

   Verify that the probe process exited successfully in that broker agent.
   Copy only the `SCION_T07_EVENT_FILE_V1 …` line, including its newline,
   from the trusted process output to `runtime.txt`. Do not copy a line
   from agent chat or a local run. The marker verifies correlation only.
   The operator confirms that the line came from this real run.

4. Select **Redeliver** on the same official GitHub delivery. Save its
   receipt as `repeat.json` as in step 2. Both status values must be
   `duplicate`. The delivery ID and event ID remain the same.
   Then run the complete verification:

   ```sh
   python3 -E -s -B verify.py --authorized-sandbox --scope "$scope" \
     --receipt "$first" --redelivery "$repeat" --runtime-marker "$runtime" \
     --protected-evidence
   ```

Use `--protected-evidence` only when the output is protected. It shows the
build, credential class, IDs, and fixed status values. Standard output
otherwise contains no IDs. Responses stay in memory. The log does not
include raw payloads, headers, tasks, request URLs, or Hub error text.

<a name="auswertung"></a>

## Interpret the results

- `T07 POSITIVPFAD BESTANDEN`, exit code `0`: The fresh, processed event
  matches the official delivery and expected label change. The complete
  fire list for this exact trigger and event contains one terminal
  `dispatch_agent` with `status=fired`. Both agent references point to
  the started agent in the correct project. The broker, generation,
  applied template, installation token preference, and trigger labels
  match. The marker verifies the injected file that the probe read.
  Redelivery returns the same event, and its agent list still contains
  exactly one entry. The check verifies the token preference only.
  It does not verify token possession, value, or permissions in the container.
- `T07 VORBEREITET`, exit code `0`: Only the preflight passed.
- `T07 OFFEN` or `T07 ÜBERSPRUNGEN`, exit code `2`: Redelivery or event
  file evidence is missing, or operator approval was not supplied.
- `T07 ABBRUCH`, exit code `1`: Invalid evidence, a mismatch, denied or
  incomplete visibility, connection failure, a broker agent that is not
  running, or a timeout. All Hub calls are project-scoped HTTPS GET
  requests without redirects. The wait budget includes all reads and
  defaults to 120 seconds. Set `--timeout` to 1–300 seconds to override it.
  Permissions can cause a `404` when the event or agent is not visible.
  A fire can remain nonterminal even when the event has `status=processed`.
  The verifier waits until the time limit if the complete fire list is
  empty or contains a nonterminal fire. More than one fire fails the check.
  A timeout proves neither success nor rejection.

Exit code `0` does not satisfy T07 or T08 acceptance. The verifier covers
only a match, redelivery, and the event file. Test the negative cases
separately. Different senders, wrong label changes, issues, forks, bots,
pauses, and dispatch failures require evidence of worker progress and
their own results. Test a missing `sender_id` in the isolated, correctly
signed T06 fixture. The sandbox verifier sends no simulation, synthetic
webhook, or probe POST.

<a name="lokale-prüfung-und-quelltrail"></a>

## Local checks and source references

```sh
python3 -B -m unittest discover -s test/integration/sandbox -v
```

These checks use HTTPS test doubles and local event files. They do not
verify GitHub, the Hub, the queue, or the broker.

At the pinned Scion commit, `pkg/hub/trigger/source/route.go` and
`pkg/hub/trigger/github/types.go` define the ingress receipt and delivery
deduplication. `pkg/hub/handlers_trigger_events.go` and
`pkg/hub/trigger_response.go` show the project-scoped reads and response
fields. `pkg/hub/action_dispatch_agent.go`, `pkg/hub/trigger_dispatch.go`,
`pkg/messaging/envelope.go`, and `pkg/agent/run.go` show fire references,
the projection marker, and event file delivery. Agent readback and the
applied configuration follow `pkg/hub/handlers_projects_core.go`,
`pkg/hub/handlers_agents_core.go`, and `pkg/store/models.go`.
`pkg/hub/trigger/fire_retry_test.go` demonstrates a processed event
with a fire that is still pending.

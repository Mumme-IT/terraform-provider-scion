"""Offline tests for the T07 commands. No network connection is opened."""

from contextlib import redirect_stderr, redirect_stdout
from datetime import datetime, timedelta, timezone
from email.message import Message
from io import BytesIO, StringIO
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch
from urllib.parse import parse_qs, urlsplit

import verify


PROJECT = "11111111-1111-4111-8111-111111111111"
TRIGGER = "22222222-2222-4222-8222-222222222222"
TEMPLATE = "33333333-3333-4333-8333-333333333333"
BROKER = "44444444-4444-4444-8444-444444444444"
DELIVERY = "55555555-5555-4555-8555-555555555555"
EVENT = "66666666-6666-4666-8666-666666666666"
FIRE = "77777777-7777-4777-8777-777777777777"
AGENT = "88888888-8888-4888-8888-888888888888"
OTHER = "99999999-9999-4999-8999-999999999999"
PREFIX = f"/api/v1/projects/{PROJECT}"
TOKEN = "fixture-test-bearer"
PRIVATE = "fixture-private-sentinel"


class FixtureResponse(BytesIO):
    def __init__(self, status, body):
        super().__init__(json.dumps(body).encode())
        self.status = status
        self.headers = Message()
        self.headers["Content-Type"] = "application/json"
        self.headers["Location"] = "https://other.invalid/"


class SandboxTest(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.directory = Path(directory.name)
        self.calls = []
        current = datetime.now(timezone.utc)
        self.started = (current - timedelta(seconds=30)).isoformat()
        received = (current - timedelta(seconds=20)).isoformat()
        finished = (current - timedelta(seconds=10)).isoformat()
        self.scope = {
            "hub": "https://sandbox.invalid/api/v1/", "hub_build": verify.BUILD,
            "project_id": PROJECT, "trigger_id": TRIGGER, "template_id": TEMPLATE, "broker_id": BROKER,
            "installation_id": "172", "repository": "octo-org/octo-repo", "pr_number": "42",
            "sender_id": "201", "run_started_at": self.started,
        }
        source = {"kind": "github", "id": "172"}
        attributes = {
            "action": "labeled", "delivery": DELIVERY, "event": "pull_request",
            "installation_id": "172", "repo": "octo-org/octo-repo", "number": "42",
            "label": "agent:review", "sender_id": "201", "sender_type": "User",
            "is_fork": "false", "is_pull_request": "true",
        }
        subject = "github:octo-org/octo-repo#42"
        self.body = {
            "type": "trigger.fired", "event_type": "github.pull_request.labeled",
            "trigger": {"id": TRIGGER}, "event_id": EVENT, "fire_id": FIRE,
            "source": source, "subject": subject, "attributes": attributes,
            "external_payload": {"verified": "github-hmac-sha256+projected", "text": PRIVATE},
        }
        self.trigger = {
            "id": TRIGGER, "projectId": PROJECT, "status": "active", "authorizationRevision": 1,
            "source": {"kind": "github", "id": ""}, "subject": {"mode": "new"},
            "match": {
                "types": ["github.pull_request.labeled"],
                "rules": [
                    {"dialect": "cel", "expr": (
                        "event.attributes.label == 'agent:review' && event.attributes.is_pull_request == 'true'"
                        " && event.attributes.is_fork == 'false' && event.attributes.sender_type != 'Bot'"
                    )},
                    {"dialect": "cel", "expr": "('sender_id' in event.attributes) && event.attributes.sender_id == '201'"},
                ],
            },
            "actions": [{
                "type": "dispatch_agent", "template": TEMPLATE,
                "task": verify.PROBE_TASK, "githubToken": "installation",
            }],
        }
        self.event = {
            "id": EVENT, "projectId": PROJECT, "source": source, "subject": subject,
            "type": "github.pull_request.labeled", "attributes": attributes.copy(),
            "dedupKey": f"{DELIVERY}/{PROJECT}", "status": "processed",
            "receivedAt": received, "processedAt": finished, "payload": {"body": PRIVATE},
        }
        self.fire = {
            "id": FIRE, "triggerId": TRIGGER, "projectId": PROJECT, "eventId": EVENT,
            "targetAgentId": AGENT, "resultRef": AGENT, "startedAt": received, "finishedAt": finished,
            "actionIndex": 0, "actionType": "dispatch_agent", "status": "fired", "error": PRIVATE,
        }
        self.agent = {
            "id": AGENT, "projectId": PROJECT, "runtimeBrokerId": BROKER, "phase": "running",
            "created": finished, "lastSeen": finished, "generation": 1,
            "appliedConfig": {"templateId": TEMPLATE, "githubTokenPreference": "installation"},
            "labels": {"trigger": TRIGGER, "trigger_event": EVENT, "trigger_source": "github"},
        }
        self.fires = {"fires": [self.fire], "totalCount": 1}
        self.agents = {"agents": [self.agent], "totalCount": 1}
        self.responses = {
            f"/triggers/{TRIGGER}": (200, self.trigger),
            f"/trigger-events/{EVENT}": (200, self.event),
            "/trigger-fires": (200, self.fires),
            f"/agents/{AGENT}": (200, self.agent),
            "/agents": (200, self.agents),
        }
        self.scope_path = self.private_file("scope.json", self.scope)
        self.first_path = self.private_file("first.json", self.receipt("queued"))
        self.repeat_path = self.private_file("repeat.json", self.receipt("duplicate"))

    def private_file(self, name, obj):
        path = self.directory / name
        path.write_bytes(obj if isinstance(obj, bytes) else json.dumps(obj).encode())
        path.chmod(0o600)
        return str(path)

    def receipt(self, status, event_id=EVENT):
        return {
            "http_status": 202, "request_delivery": DELIVERY, "response": {
                "status": status, "delivery": DELIVERY,
                "events": [{"project_id": PROJECT, "event_id": event_id, "status": status}],
            },
        }

    def run_probe(self):
        home = self.directory / "home"
        (home / ".scion").mkdir(parents=True, exist_ok=True)
        event_file = home / ".scion" / "trigger-event.json"
        event_file.write_text(json.dumps(self.body))
        return subprocess.run(
            [sys.executable, "-I", str(Path(verify.__file__).with_name("event_file_probe.py"))],
            env={
                "HOME": str(home), "SCION_TRIGGER_EVENT_FILE": str(event_file),
                "SCION_TRIGGER_EVENT_ID": EVENT, "SCION_TRIGGER_ID": TRIGGER,
                "SCION_AGENT_ID": AGENT, "SCION_PROJECT_ID": PROJECT,
            },
            capture_output=True, timeout=3, check=False,
        )

    def connection(self, host, port, *, timeout, context):
        self.assertEqual((host, port, timeout), ("sandbox.invalid", None, 5))
        self.assertTrue(context.check_hostname)
        test = self

        class FixtureConnection:
            def request(self, method, target, *, headers):
                test.assertEqual(method, "GET")
                test.assertEqual(headers["Authorization"], f"Bearer {TOKEN}")
                parsed = urlsplit(target)
                test.assertTrue(parsed.path.startswith(PREFIX + "/"))
                path = parsed.path.removeprefix(PREFIX)
                test.calls.append(path)
                query = parse_qs(parsed.query)
                if path == "/trigger-fires":
                    test.assertEqual(query, {"triggerId": [TRIGGER], "eventId": [EVENT], "limit": ["2"]})
                elif path == "/agents":
                    test.assertEqual(query, {"label": [f"trigger_event={EVENT}"], "includeDeleted": ["true"], "limit": ["2"]})
                else:
                    test.assertEqual(query, {})
                self.reply = test.responses[path]

            def getresponse(self):
                return FixtureResponse(*self.reply)

            def close(self):
                pass

        return FixtureConnection()

    def invoke(self, args, expected):
        output = StringIO()
        with (
            patch("verify.http.client.HTTPSConnection", side_effect=self.connection),
            patch.dict(os.environ, {verify.TOKEN_ENV: TOKEN}, clear=True),
            redirect_stdout(output), redirect_stderr(output),
        ):
            status = verify.main(args)
        text = output.getvalue()
        self.assertEqual(status, expected, text)
        self.assertNotIn(TOKEN, text)
        self.assertNotIn(PRIVATE, text)
        if expected != 0:
            self.assertNotIn("BESTANDEN", text)
        return text

    def options(self):
        return ["--authorized-sandbox", "--scope", self.scope_path]

    def evidence(self):
        probe = self.run_probe()
        self.assertEqual(probe.returncode, 0, probe.stderr)
        self.assertNotIn(PRIVATE.encode(), probe.stdout)
        marker = self.private_file("runtime-marker", probe.stdout)
        return [
            "--receipt", self.first_path, "--redelivery", self.repeat_path, "--runtime-marker", marker,
        ]

    def test_closed_by_default_and_preflight_only_reads_exact_trigger(self):
        self.invoke(["--scope", self.scope_path], 2)
        self.assertEqual(self.calls, [])
        text = self.invoke(self.options() + ["--preflight"], 0)
        self.assertNotIn("BESTANDEN", text)
        self.assertEqual(self.calls, [f"/triggers/{TRIGGER}"])

    def test_redelivery_and_event_file_are_required_to_complete_the_positive_path(self):
        text = self.invoke(self.options() + ["--receipt", self.first_path], 2)
        self.assertIn("OFFEN", text)
        self.assertNotIn(AGENT, text)
        text = self.invoke(self.options() + self.evidence() + ["--protected-evidence"], 0)
        self.assertIn("T07 POSITIVPFAD BESTANDEN", text)
        self.assertNotIn("T07 BESTANDEN", text)
        self.assertIn(f"agent={AGENT}", text)
        self.assertIn("redelivery=duplicate", text)

    def test_different_redelivery_and_non_private_scope_fail_before_network(self):
        invalid_repeat = self.private_file("wrong-repeat.json", self.receipt("duplicate", OTHER))
        self.invoke(self.options() + ["--receipt", self.first_path, "--redelivery", invalid_repeat], 1)
        Path(self.scope_path).chmod(0o644)
        self.invoke(self.options() + ["--preflight"], 1)
        self.assertEqual(self.calls, [])

    def test_wrong_scope_stale_event_or_failed_dispatch_does_not_pass(self):
        args = self.options() + self.evidence()
        for row, key, wrong in (
            (self.event, "receivedAt", "2020-01-01T00:00:00Z"),
            (self.event["attributes"], "label", "another-label"),
            (self.event["attributes"], "sender_id", "202"),
            (self.fire, "triggerId", OTHER),
            (self.fire, "status", "refused"),
            (self.fire, "resultRef", OTHER),
            (self.agent["appliedConfig"], "templateId", OTHER),
            (self.agent, "phase", "error"),
            (self.fires, "nextCursor", PRIVATE),
            (self.agents, "totalCount", 2),
            (self.agents, "agents", [self.agent, {"id": OTHER}]),
        ):
            with self.subTest(key=key):
                with patch.dict(row, {key: wrong}):
                    self.invoke(args, 1)

    def test_marker_from_another_fire_cannot_prove_event_file(self):
        self.body["fire_id"] = OTHER
        text = self.invoke(self.options() + self.evidence(), 1)
        self.assertIn("Marker stimmt nicht", text)

    def test_probe_rejects_unverified_event_file_without_disclosing_payload(self):
        self.body["external_payload"]["verified"] = "unverified"
        result = self.run_probe()
        self.assertEqual(result.returncode, 1)
        self.assertEqual(result.stdout, b"")
        self.assertEqual(result.stderr, b"EVENT_FILE_CHECK_FAILED\n")

    def test_redirect_is_never_followed(self):
        self.responses[f"/triggers/{TRIGGER}"] = (302, {"token": PRIVATE})
        text = self.invoke(self.options() + ["--preflight"], 1)
        self.assertIn("HTTP 302", text)
        self.assertEqual(self.calls, [f"/triggers/{TRIGGER}"])

    def test_pending_event_times_out_without_success(self):
        self.event["status"] = "pending"
        text = self.invoke(self.options() + self.evidence() + ["--timeout", "1"], 1)
        self.assertIn("Zeitlimit erreicht", text)
        self.assertNotIn("/trigger-fires", self.calls)

    def test_processed_event_waits_for_a_visible_and_terminal_fire(self):
        args = self.options() + self.evidence()
        self.responses["/trigger-fires"] = (200, {"fires": [], "totalCount": 0})
        next_replies = iter((
            (200, {"fires": [dict(self.fire, status="waiting")], "totalCount": 1}),
            (200, self.fires),
        ))

        def advance(_seconds):
            self.responses["/trigger-fires"] = next(next_replies)

        with patch("verify.time.sleep", side_effect=advance):
            self.invoke(args, 0)
        self.assertEqual(self.calls.count("/trigger-fires"), 3)

    def test_processed_event_with_no_fire_times_out_and_multiple_fires_abort(self):
        args = self.options() + self.evidence() + ["--timeout", "1"]
        self.responses["/trigger-fires"] = (200, {"fires": [], "totalCount": 0})
        text = self.invoke(args, 1)
        self.assertIn("Zeitlimit erreicht", text)
        self.assertNotIn(f"/agents/{AGENT}", self.calls)

        fires = [self.fire, dict(self.fire, id=OTHER)]
        self.responses["/trigger-fires"] = (200, {"fires": fires, "totalCount": 2})
        text = self.invoke(args, 1)
        self.assertIn("mehr als einen Fire", text)
        self.assertNotIn(f"/agents/{AGENT}", self.calls)


if __name__ == "__main__":
    unittest.main()

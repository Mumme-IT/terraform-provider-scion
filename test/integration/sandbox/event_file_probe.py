#!/usr/bin/env python3
"""Read only the broker-injected event file. Run inside the approved agent."""

import hashlib
import json
import os
from pathlib import Path
import re
import stat
import sys


EVENT_TYPE = "github.pull_request.labeled"
VERIFICATION = "github-hmac-sha256+projected"
MARKER = "SCION_T07_EVENT_FILE_V1"
MAX_EVENT_FILE_BYTES = 64 * 1024
ATTRIBUTE_KEYS = (
    "action", "delivery", "event", "installation_id", "is_fork",
    "is_pull_request", "label", "number", "repo", "sender_id", "sender_type",
)
UUID_PATTERN = re.compile(
    r"[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}"
)


def is_uuid(value):
    return (
        isinstance(value, str)
        and UUID_PATTERN.fullmatch(value) is not None
        and value != "00000000-0000-0000-0000-000000000000"
    )


def projection_digest(event_type, subject, source, attributes):
    projection = [
        event_type, subject, source["kind"], source["id"],
        [attributes[key] for key in ATTRIBUTE_KEYS],
    ]
    return hashlib.sha256(json.dumps(projection, separators=(",", ":")).encode()).hexdigest()


def read_event_file():
    path = Path(os.environ["SCION_TRIGGER_EVENT_FILE"])
    if not path.is_absolute() or path != Path.home() / ".scion" / "trigger-event.json":
        raise ValueError("unexpected event path")
    fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    with os.fdopen(fd, "rb") as stream:
        if not stat.S_ISREG(os.fstat(stream.fileno()).st_mode):
            raise ValueError("event file is not regular")
        raw = stream.read(MAX_EVENT_FILE_BYTES + 1)
    if len(raw) > MAX_EVENT_FILE_BYTES:
        raise ValueError("oversized event file")
    return json.loads(raw)


def main():
    try:
        body = read_event_file()
        project_id = os.environ["SCION_PROJECT_ID"]
        agent_id = os.environ["SCION_AGENT_ID"]
        trigger_id = os.environ["SCION_TRIGGER_ID"]
        event_id = os.environ["SCION_TRIGGER_EVENT_ID"]
        fire_id = body["fire_id"]
        if not all(map(is_uuid, (project_id, agent_id, trigger_id, event_id, fire_id))):
            raise ValueError("invalid identifiers")
        if (
            body["type"] != "trigger.fired"
            or body["event_type"] != EVENT_TYPE
            or body["event_id"] != event_id
            or body["trigger"]["id"] != trigger_id
            or body["source"]["kind"] != "github"
            or body["external_payload"]["verified"] != VERIFICATION
        ):
            raise ValueError("event file does not match trigger context")
        digest = projection_digest(
            body["event_type"], body["subject"], body["source"], body["attributes"]
        )
    except (OSError, KeyError, TypeError, ValueError, RecursionError):
        print("EVENT_FILE_CHECK_FAILED", file=sys.stderr)
        return 1
    print(MARKER, project_id, agent_id, trigger_id, event_id, fire_id, digest)
    return 0


if __name__ == "__main__":
    sys.exit(main())

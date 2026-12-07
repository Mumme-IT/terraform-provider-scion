#!/usr/bin/env python3
"""Verify one operator-initiated T07 GitHub delivery in an approved sandbox."""

import argparse
from datetime import datetime, timedelta, timezone
import http.client
import json
import os
import re
import signal
import ssl
import stat
import sys
import time
from urllib.parse import urlencode, urlsplit

from event_file_probe import EVENT_TYPE, MARKER, is_uuid, projection_digest


BUILD = "8333e761f381d4baa0ea8019712aa76ec97ea03d"
LABEL = "agent:review"
PROBE_TASK = (
    "Run python3 -I /opt/scion-t07/event_file_probe.py once. "
    "Do not run other commands, print the event file, or change anything."
)
LABEL_RULE = (
    "event.attributes.label == 'agent:review' && event.attributes.is_pull_request == 'true'"
    " && event.attributes.is_fork == 'false' && event.attributes.sender_type != 'Bot'"
)
SCOPE_FIELDS = {
    "hub", "hub_build", "project_id", "trigger_id", "template_id", "broker_id",
    "installation_id", "repository", "pr_number", "sender_id", "run_started_at",
}
MAX_REPLY = 4 * 1024 * 1024
MAX_LOCAL_INPUT = 16 * 1024
TOKEN_ENV = "SCION_T07_READ_TOKEN"


class Abort(Exception):
    """A fixed diagnostic safe for protected logs."""


def require(condition, reason):
    if not condition:
        raise Abort(reason)


def read_private(path):
    fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    with os.fdopen(fd, "rb") as stream:
        info = os.fstat(stream.fileno())
        require(
            stat.S_ISREG(info.st_mode) and info.st_uid == os.geteuid()
            and not info.st_mode & 0o077,
            "Lokale Eingabe muss regulär, privat und im Besitz des ausführenden Nutzers sein.",
        )
        data = stream.read(MAX_LOCAL_INPUT + 1)
    require(len(data) <= MAX_LOCAL_INPUT, "Lokale Eingabe ist zu groß.")
    return data


def read_object(path):
    data = json.loads(read_private(path))
    require(isinstance(data, dict), "Lokale Eingabe ist kein JSON-Objekt.")
    return data


def timestamp(value):
    require(isinstance(value, str), "Zeitstempel fehlt oder hat falschen Typ.")
    parsed = datetime.fromisoformat(value.replace("Z", "+00:00"))
    require(parsed.utcoffset() is not None, "Zeitstempel hat keine Zeitzone.")
    return parsed.astimezone(timezone.utc)


def now():
    return datetime.now(timezone.utc)


def origin(value):
    require(
        isinstance(value, str)
        and re.fullmatch(r"https://[A-Za-z0-9.-]+(?::[0-9]{1,5})?(?:/api/v1)?/?", value),
        "Hub muss eine HTTPS-Origin sein, optional mit /api/v1.",
    )
    parts = urlsplit(value)
    require(parts.port is None or parts.port > 0, "Ungültiger Hub-Port.")
    return parts.hostname, parts.port


def read_scope(path):
    scope = read_object(path)
    require(set(scope) == SCOPE_FIELDS, "Scope-Felder stimmen nicht mit T07 überein.")
    require(scope["hub_build"] == BUILD, "Betreiberbestätigung des gepinnten Hub-Builds fehlt.")
    origin(scope["hub"])
    for field in ("project_id", "trigger_id", "template_id", "broker_id"):
        require(is_uuid(scope[field]), f"Ungültige UUID: {field}.")
    for field in ("installation_id", "pr_number", "sender_id"):
        require(
            isinstance(scope[field], str) and re.fullmatch(r"[1-9][0-9]{0,19}", scope[field]),
            f"Ungültiger Dezimalstring: {field}.",
        )
    require(
        isinstance(scope["repository"], str)
        and re.fullmatch(r"[a-z0-9][a-z0-9-]{0,38}/[a-z0-9_.-]{1,100}", scope["repository"]),
        "Repository muss owner/repo in Kleinbuchstaben sein.",
    )
    started = timestamp(scope["run_started_at"])
    current_time = now()
    require(
        current_time - timedelta(hours=24) <= started <= current_time,
        "Laufbeginn muss innerhalb der letzten 24 Stunden liegen.",
    )
    return scope


def delivery_receipt(path, project_id, status):
    receipt = read_object(path)
    require(receipt.get("http_status") == 202, "GitHub zeigt keinen HTTP-202-Beleg.")
    delivery = receipt.get("request_delivery")
    require(is_uuid(delivery), "GitHub-Request-Delivery ist keine kanonische UUID.")
    body = receipt["response"]
    require(
        body.get("delivery") == delivery and body.get("status") == status,
        f"GitHub-Response korreliert nicht oder hat nicht den erwarteten Status {status}.",
    )
    require(not body.get("skipped_projects", []), "Ingress meldet übersprungene Projekte.")
    rows = body.get("events")
    require(isinstance(rows, list) and len(rows) == 1, "Ingress muss genau ein Projekt routen.")
    row = rows[0]
    require(
        row.get("project_id") == project_id and row.get("status") == status
        and is_uuid(row.get("event_id")),
        "Ingress liefert keine gültige Event-ID im erwarteten Projekt.",
    )
    return delivery, row["event_id"]


class SandboxReads:
    def __init__(self, scope, token):
        self.host, self.port = origin(scope["hub"])
        self.prefix = f"/api/v1/projects/{scope['project_id']}"
        self.token = token
        self.tls = ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT)
        self.tls.load_default_certs()

    def get(self, path, purpose, query=None, missing_is_pending=False):
        connection = http.client.HTTPSConnection(self.host, self.port, timeout=5, context=self.tls)
        target = self.prefix + path
        if query:
            target += "?" + urlencode(query)
        try:
            connection.request("GET", target, headers={
                "Authorization": "Bearer " + self.token,
                "Accept": "application/json",
                "Connection": "close",
            })
            with connection.getresponse() as response:
                status = response.status
                if status == 404 and missing_is_pending:
                    return None
                require(status == 200, f"{purpose}: HTTP {status}; Abbruch ohne Weiterleitung.")
                require(
                    response.headers.get_content_type() == "application/json",
                    f"{purpose}: Keine JSON-Antwort.",
                )
                data = response.read(MAX_REPLY + 1)
        finally:
            connection.close()
        require(len(data) <= MAX_REPLY, f"{purpose}: Antwort überschreitet das Größenlimit.")
        result = json.loads(data)
        require(isinstance(result, dict), f"{purpose}: Unerwartete Antwortstruktur.")
        return result


def check_trigger(hub, scope):
    row = hub.get(f"/triggers/{scope['trigger_id']}", "Trigger")
    require(
        row.get("id") == scope["trigger_id"] and row.get("projectId") == scope["project_id"]
        and row.get("source") == {"kind": "github", "id": ""}
        and row.get("status") == "active" and row.get("subject", {}).get("mode") == "new",
        "Trigger-Scope, Quelle, Status oder Subject-Modus weicht ab.",
    )
    rules = [
        {"dialect": "cel", "expr": LABEL_RULE},
        {"dialect": "cel", "expr": (
            "('sender_id' in event.attributes) && event.attributes.sender_id == "
            f"'{scope['sender_id']}'"
        )},
    ]
    match = row["match"]
    require(
        match.get("types") == [EVENT_TYPE] and match.get("rules") == rules
        and not match.get("rulesBroken") and match.get("form") is None,
        "Trigger-Regeln weichen von der freigegebenen Definition ab.",
    )
    actions = row["actions"]
    require(
        not row.get("actionsBroken") and isinstance(actions, list) and len(actions) == 1,
        "Trigger enthält nicht genau eine lesbare Aktion.",
    )
    action = actions[0]
    require(
        action.get("type") == "dispatch_agent" and action.get("template") == scope["template_id"]
        and action.get("githubToken") == "installation" and action.get("task") == PROBE_TASK
        and not any(action.get(key) for key in (
            "branch", "ackComment", "ephemeral", "untrustedVars", "noAuth",
        )),
        "Trigger-Aktion weicht von der freigegebenen Testaktion ab.",
    )
    revision = row.get("authorizationRevision")
    require(type(revision) is int and revision >= 0, "Trigger-Autorisierungsrevision fehlt.")
    return revision


def event_details(scope, delivery):
    source = {"kind": "github", "id": scope["installation_id"]}
    subject = f"github:{scope['repository']}#{scope['pr_number']}"
    attrs = {
        "action": "labeled", "delivery": delivery, "event": "pull_request",
        "installation_id": scope["installation_id"], "is_fork": "false", "is_pull_request": "true",
        "label": LABEL, "number": scope["pr_number"], "repo": scope["repository"],
        "sender_id": scope["sender_id"], "sender_type": "User",
    }
    return source, subject, attrs


def check_event(row, scope, delivery, event_id):
    source, subject, attrs = event_details(scope, delivery)
    require(
        row.get("id") == event_id and row.get("projectId") == scope["project_id"]
        and row.get("source") == source and row.get("type") == EVENT_TYPE
        and row.get("subject") == subject and row.get("dedupKey") == f"{delivery}/{scope['project_id']}"
        and all(row.get("attributes", {}).get(key) == value for key, value in attrs.items()),
        "Event passt nicht zu Delivery, Projekt, Installation, PR, Label oder Sender.",
    )
    received = timestamp(row.get("receivedAt"))
    require(
        timestamp(scope["run_started_at"]) <= received <= now() + timedelta(minutes=1),
        "Event liegt außerhalb des frischen Laufzeitfensters.",
    )
    status = row.get("status")
    if status == "pending":
        return None
    require(status != "failed", "Event-Verarbeitung ist fehlgeschlagen (failed).")
    require(status == "processed", "Event-Verarbeitung hat unbekannten Status.")
    require(timestamp(row.get("processedAt")) >= received, "Abschlusszeit des Events ist ungültig.")
    return received


def complete_rows(result, key):
    rows = result[key]
    require(
        not result.get("scope") and not result.get("nextCursor")
        and not result.get("totalCountApproximate") and isinstance(rows, list)
        and type(result.get("totalCount")) is int and result["totalCount"] == len(rows),
        "Fire- oder Agent-Liste ist unvollständig, eingeschränkt oder nicht eindeutig lesbar.",
    )
    return rows


def check_fire(hub, scope, event_id, received):
    result = hub.get("/trigger-fires", "Fire-Liste", {
        "triggerId": scope["trigger_id"], "eventId": event_id, "limit": 2,
    })
    rows = complete_rows(result, "fires")
    if not rows:
        return None
    require(len(rows) == 1, "Verarbeitetes Event hat mehr als einen Fire für diesen Trigger.")
    row = rows[0]
    require(
        row.get("triggerId") == scope["trigger_id"] and row.get("eventId") == event_id
        and row.get("projectId") == scope["project_id"] and is_uuid(row.get("id"))
        and row.get("actionType") == "dispatch_agent"
        and type(row.get("actionIndex")) is int and row["actionIndex"] == 0,
        "Fire gehört nicht zur exakten Trigger-Aktion dieses Events.",
    )
    status = row.get("status")
    if status in ("coalescing", "deferred", "firing", "waiting"):
        return None
    if status in ("failed", "refused", "skipped", "expired"):
        raise Abort(f"Fire ist terminal ohne Erfolg ({status}).")
    require(status == "fired", "Fire hat unbekannten Status.")
    agent_id = row.get("targetAgentId")
    require(
        is_uuid(agent_id) and row.get("resultRef") == agent_id,
        "Fire verweist nicht eindeutig auf einen Agenten.",
    )
    started = timestamp(row.get("startedAt"))
    require(received <= started <= timestamp(row.get("finishedAt")), "Fire-Zeiten sind ungültig.")
    return row["id"], agent_id


def check_agent(row, scope, agent_id, event_id, received):
    require(
        row.get("id") == agent_id and row.get("projectId") == scope["project_id"]
        and row.get("runtimeBrokerId") == scope["broker_id"]
        and row.get("appliedConfig", {}).get("templateId") == scope["template_id"]
        and row.get("appliedConfig", {}).get("githubTokenPreference") == "installation"
        and all(row.get("labels", {}).get(key) == value for key, value in (
            ("trigger", scope["trigger_id"]), ("trigger_event", event_id), ("trigger_source", "github"),
        )),
        "Agent passt nicht zu Projekt, Broker, Template, Token-Präferenz oder Trigger-Labels.",
    )
    created = timestamp(row.get("created"))
    require(
        created >= received and type(row.get("generation")) is int and row["generation"] == 1
        and not row.get("reincarnationState"),
        "Agent ist kein neuer Dispatch.",
    )
    phase = row.get("phase")
    if phase in ("created", "provisioning", "cloning", "starting"):
        return False
    if phase in ("suspended", "stopping", "stopped", "error", "halted"):
        raise Abort(f"Agent ist nicht mehr in der erwarteten Laufzeitphase ({phase}).")
    require(phase == "running", "Agent hat unbekannte Laufzeitphase.")
    return timestamp(row.get("lastSeen")) >= created


def check_inventory(hub, scope, event_id, agent_id):
    result = hub.get("/agents", "Agent-Liste", {
        "label": f"trigger_event={event_id}", "includeDeleted": "true", "limit": 2,
    })
    rows = complete_rows(result, "agents")
    require(
        len(rows) == 1 and rows[0].get("id") == agent_id
        and rows[0].get("projectId") == scope["project_id"],
        "Agent-Inventar für das Event enthält nicht genau den erwarteten Agenten.",
    )


def expected_marker(scope, delivery, event_id, fire_id, agent_id):
    source, subject, attrs = event_details(scope, delivery)
    digest = projection_digest(EVENT_TYPE, subject, source, attrs)
    return " ".join((MARKER, scope["project_id"], agent_id, scope["trigger_id"], event_id, fire_id, digest))


def wait_for_dispatch(hub, scope, delivery, event_id):
    pending = "Event ist nicht sichtbar oder nicht verarbeitet."
    try:
        while True:
            row = hub.get(f"/trigger-events/{event_id}", "Event", missing_is_pending=True)
            received = check_event(row, scope, delivery, event_id) if row is not None else None
            if received is not None:
                pending = "Kein sichtbarer terminaler Fire für Trigger und Event."
                fire = check_fire(hub, scope, event_id, received)
                if fire is not None:
                    fire_id, agent_id = fire
                    pending = "Agentstart ist noch nicht sichtbar."
                    agent = hub.get(f"/agents/{agent_id}", "Agent", missing_is_pending=True)
                    if agent is not None and check_agent(agent, scope, agent_id, event_id, received):
                        return fire_id, agent_id
            time.sleep(2)
    except Deadline:
        raise Abort(f"Zeitlimit erreicht: {pending}") from None


def verify(hub, scope, receipt, redelivery, marker, protected):
    delivery, event_id = receipt
    revision = check_trigger(hub, scope)
    fire_id, agent_id = wait_for_dispatch(hub, scope, delivery, event_id)
    check_inventory(hub, scope, event_id, agent_id)
    require(check_trigger(hub, scope) == revision, "Trigger-Autorisierungsrevision hat sich geändert.")
    if marker is not None:
        require(
            marker == expected_marker(scope, delivery, event_id, fire_id, agent_id).encode() + b"\n",
            "Event-Datei-Marker stimmt nicht mit Event, Fire, Agent oder Metadaten überein.",
        )
    if protected:
        print(
            f"T07_EVIDENZ build={BUILD} credential=project-read "
            f"project={scope['project_id']} trigger={scope['trigger_id']} delivery={delivery} "
            f"event={event_id} fire={fire_id} agent={agent_id} "
            f"event_status=processed action=dispatch_agent fire_status=fired phase=running "
            f"redelivery={'duplicate' if redelivery else 'offen'} agent_count=1 "
            f"event_file={'validiert' if marker is not None else 'offen'}",
            flush=True,
        )
    if not redelivery or marker is None:
        print("T07 OFFEN: Laufzeitstart sichtbar; Redelivery und vertrauenswürdiger Event-Datei-Beleg sind Pflicht.")
        return 2
    print(
        "T07 POSITIVPFAD BESTANDEN: Event verarbeitet, Fire erfolgreich, "
        "Agent gestartet, Event-Datei und Redelivery bestätigt."
    )
    return 0


def run(args):
    scope = read_scope(args.scope)
    if args.preflight:
        require(not (args.receipt or args.redelivery or args.runtime_marker), "Preflight akzeptiert keine Belege.")
    else:
        require(args.receipt, "Erstbeleg aus GitHub fehlt.")
        receipt = delivery_receipt(args.receipt, scope["project_id"], "queued")
        if args.redelivery:
            require(
                delivery_receipt(args.redelivery, scope["project_id"], "duplicate") == receipt,
                "Redelivery liefert nicht dieselbe Delivery- und Event-ID.",
            )
    marker = read_private(args.runtime_marker) if args.runtime_marker else None
    token = os.environ.get(TOKEN_ENV, "")
    require(
        re.fullmatch(r"[A-Za-z0-9._~+/-]{1,8192}=*", token) and len(token) <= 8192,
        f"Dedizierter Bearer in {TOKEN_ENV} fehlt oder ist ungültig.",
    )
    hub = SandboxReads(scope, token)
    if args.preflight:
        check_trigger(hub, scope)
        print("T07 VORBEREITET: Trigger-Vertrag lesbar. Keine Delivery und kein Laufzeitnachweis geprüft.")
        return 0
    return verify(hub, scope, receipt, bool(args.redelivery), marker, args.protected_evidence)


class Deadline(Exception):
    pass


def deadline_expired(_signal, _frame):
    raise Deadline()


class ArgumentParser(argparse.ArgumentParser):
    def error(self, _message):
        self.exit(1, "T07 ABBRUCH: Ungültige Argumente. Siehe --help.\n")


def main(argv=None):
    parser = ArgumentParser(description=__doc__, allow_abbrev=False)
    parser.add_argument("--authorized-sandbox", action="store_true")
    parser.add_argument("--scope")
    parser.add_argument("--preflight", action="store_true")
    parser.add_argument("--receipt")
    parser.add_argument("--redelivery")
    parser.add_argument("--runtime-marker")
    parser.add_argument("--protected-evidence", action="store_true")
    parser.add_argument("--timeout", type=int, default=120, metavar="SECONDS")
    args = parser.parse_args(argv)
    if not args.authorized_sandbox:
        print("T07 ÜBERSPRUNGEN: Betreiberfreigabe fehlt; keine Verbindung geöffnet.")
        return 2
    try:
        require(args.scope and 1 <= args.timeout <= 300, "Scope und Timeout zwischen 1 und 300 Sekunden erforderlich.")
        signal.signal(signal.SIGALRM, deadline_expired)
        signal.setitimer(signal.ITIMER_REAL, args.timeout)
        return run(args)
    except Deadline:
        print("T07 ABBRUCH: Zeitlimit erreicht; Verarbeitung oder Agentstart nicht vollständig belegt.", file=sys.stderr)
    except Abort as error:
        print(f"T07 ABBRUCH: {error}", file=sys.stderr)
    except (OSError, http.client.HTTPException):
        print("T07 ABBRUCH: Lokale Datei, TLS oder Hub-Verbindung nicht lesbar.", file=sys.stderr)
    except (AttributeError, KeyError, TypeError, ValueError, RecursionError):
        print("T07 ABBRUCH: Eingabe oder Hub-Antwort hat ungültige Daten.", file=sys.stderr)
    except KeyboardInterrupt:
        print("T07 ABBRUCH: Durch Bediener unterbrochen.", file=sys.stderr)
    finally:
        signal.setitimer(signal.ITIMER_REAL, 0)
    return 1


if __name__ == "__main__":
    sys.exit(main())

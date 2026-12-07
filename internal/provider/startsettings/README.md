# F04: Pre-start-Hooks und Injected Skills

Maßgeblich sind [Scion `8333e761`][baseline] und die
[API-Recherche](../../../docs/research/scion-api.md). Dieses Paket enthält
noch keine Registrierungen im Provider.

## Pre-start-Hooks

`NewPreStartHooksDataSource` liefert die Liste `scion_pre_start_hooks`.
`NewPreStartHookDataSource` liefert den Einzelabruf `scion_pre_start_hook`.
Beide verlangen `scope = "hub"` oder `scope = "project"`. Nur im Projekt-Scope
ist `project_id` erforderlich. Der Einzelabruf verlangt zusätzlich `id`.
Beide IDs sind kanonische, kleingeschriebene UUIDs.

| Scope | Liste | Einzelabruf |
| --- | --- | --- |
| Hub | `GET /api/v1/pre-start-hooks` | `GET /api/v1/pre-start-hooks/{id}` |
| Projekt | `GET /api/v1/projects/{projectId}/pre-start-hooks` | `GET /api/v1/projects/{projectId}/pre-start-hooks/{id}` |

Der Hub registriert [eigene Routen für Hub-Hooks][hub-routes] und leitet
[Projekt-Hooks separat weiter][project-routes]. Eine leere Projektliste wird
nicht durch die Hub-Liste ersetzt. Bei Agenten kann der Hub zur Laufzeit auf
einen aktiven Hub-Hook [zurückfallen][fallback]. Die Datenquellen zeigen nur
Einträge im angefragten Scope, keinen effektiv geerbten Hook.
Die [administrativen Lifecycle-Hooks][admin-routes] gehören zu O01.

Der State enthält Scope, gegebenenfalls Projekt-ID, Hook-ID, Name, Slug und
Status. Namen und Slugs dürfen keine Secrets enthalten. Der Client übernimmt
Script, Beschreibung und Autoridentitäten nicht aus der Hub-Antwort. Die
Projektantwort und privilegierte Hub-Antworten können den Scripttext trotzdem
über TLS übertragen. Fehlerdiagnosen verwenden die bereinigten Fehler des
gemeinsamen `hub.Client`. Es gibt keinen verwalteten State, der mit
`EndpointFingerprint()` an einen Hub gebunden werden muss.

### Warum kein Ressourcen-Lebenszyklus auf dieser Baseline?

- [Create][create] setzt neue Hooks immer auf `active` und archiviert den
  bisherigen aktiven Hook desselben Scopes atomar. Ein archivierter Create
  und ein späterer expliziter Aktivierungsschritt sind nicht möglich.
- [Hub-Redaktion][hub-redaction] entfernt das Script auch für User Access
  Tokens mit Schreibrecht. Der [Hub-PUT][hub-put] und der [Projekt-PUT][project-put]
  kopieren bei ausgelassenem Script den vorher gelesenen Wert in das Update.
  Der [Store][update] schreibt dieses Script ohne Vergleichsrevision.
  Damit kann auch ein Metadaten-PUT ein konkurrierendes Script-Update
  überschreiben. Projekt-Mutationen sind zudem auf [Session- oder
  Dev-Credentials][project-auth] mit passendem Projektrecht beschränkt.
- [Aktivierung][activate] archiviert andere aktive Hooks im selben Scope.
  [Delete][delete] verweigert das Löschen eines aktiven Hooks, solange weitere
  Hooks existieren. Das Löschen des letzten aktiven Projekt-Hooks kann den
  Hub-Fallback wieder wirksam machen.

Das Paket bietet daher keine Ressourcen, keinen Terraform-Import und keine
Actions für Hooks. Bestehende Hub- und Projekt-Hooks lassen sich per UUID
getrennt nachschlagen. Keine Provider-Operation schreibt, löscht oder
aktiviert einen Hook.

## Injected Skills

Die JSON-Typen und Fixtures beschreiben nur die Übertragungsform des
[Baseline-DTOs][injection-types]. Projekt- und Benutzerlisten liefern
`entries` mit einer Eintrags-ID. Für den Einzelabruf ist die jeweilige Liste
maßgeblich; die Item-Route des [Projekts][injection-project] und des
[Benutzers][injection-user] unterstützt nur `DELETE`. Benutzerpfade unter
`/users/me` beziehen sich auf das aktuelle Credential. `allowProgeny` gilt
nur für [Benutzereinträge][injection-progeny].

Das [Hub-Aggregat][injection-hub] hat eigene Felder: Das API-Update ersetzt
`user_defined` und erhält `system`. Eine spätere Action muss den gewünschten
vollständigen Satz ausdrücklich erhalten, da der Hub einen fehlenden Wert
als leere Liste behandelt. Das Paket führt keine
Injected-Skills-Requests aus. Die Auswahl und Auflösung von Skill-Referenzen
wartet auf den Vertrag aus F03.

[baseline]: https://github.com/GoogleCloudPlatform/scion/tree/8333e761f381d4baa0ea8019712aa76ec97ea03d
[hub-routes]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/server.go#L9218-L9221
[project-routes]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_projects_core.go#L3070-L3080
[admin-routes]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/server.go#L9358-L9359
[fallback]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_agent_create_helpers.go#L907-L950
[create]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/store/entadapter/project_pre_start_hook_store.go#L117-L169
[hub-redaction]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/hub_pre_start_hook_handlers.go#L31-L52
[hub-put]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/hub_pre_start_hook_handlers.go#L323-L387
[project-put]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/project_pre_start_hook_handlers.go#L253-L318
[project-auth]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/project_pre_start_hook_handlers.go#L344-L362
[update]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/store/entadapter/project_pre_start_hook_store.go#L204-L237
[activate]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/store/entadapter/project_pre_start_hook_store.go#L240-L284
[delete]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/store/entadapter/project_pre_start_hook_store.go#L287-L347
[injection-types]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/api/types.go#L963-L1004
[injection-project]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_skills_injection.go#L41-L109
[injection-user]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_skills_injection.go#L430-L475
[injection-progeny]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_skills_injection.go#L186-L203
[injection-hub]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_skills_injection.go#L688-L826

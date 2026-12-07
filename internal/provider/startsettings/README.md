# F04: Pre-start-Hooks und Injected Skills

Maßgeblich sind [Scion `8333e761`][baseline] und die
[API-Recherche](../../../docs/research/scion-api.md).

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

### Einzelne Projekt- und Benutzereinträge

- `NewInjectedSkillResource` stellt `scion_injected_skill` bereit.
- `NewInjectedSkillDataSource` liest `scion_injected_skill` anhand der
  Eintrags-UUID `id`. `NewInjectedSkillsDataSource` liest die Liste
  `scion_injected_skills` im selben Scope.

Mit `scope = "project"` ist `project_id` erforderlich. Mit `scope = "user"`
ist `user_id` erforderlich und muss zur [über `/auth/me` bestätigten
Identität][injection-auth-me] passen. Die User-Route `/users/me` kann keine
fremde Benutzerliste adressieren. Für die Ressourcenoperationen müssen
Hub-Basis und Principal zum State passen. Eine Token-Rotation derselben
Identität ändert die Bindung nicht. Für Benutzer-POST und -DELETE benötigt
ein User Access Token die [Hub-Grenze und den Scope
`user_skill_injection:update`][injection-user-write]. Projektzugriffe
prüft der Hub anhand des jeweiligen Projektrechts.

Die [Baseline][injection-types] unterscheidet die Eintrags-UUID von der
referenzierten Skill-UUID in F03. `skill_uri` nimmt nicht geheime
[`skill://`-Referenzen oder Bank-Slugs][injection-uri] entgegen. Eine nackte
F03-UUID hat beim Hub keine Lookup-Semantik als ID. Der Provider übergibt die
Bankreferenz unverändert und publiziert, lädt oder prüft keine Skill-Inhalte.
Externe URLs, Querys, Fragmente und Credential-URLs werden nicht
verwaltet. Die Datenquellen lassen solche URIs weg und setzen
`skill_uri_redacted`. Sie übernehmen keine angereicherten Skill-Namen oder
Slugs aus der Antwort. Verwende keine Secrets als URI-Bestandteile oder
`skill_as`-Alias: Bankreferenzen und gültige Aliase stehen im State.

`POST` auf der jeweiligen Collection erstellt genau einen Eintrag. Der
Hub vergibt die UUID und verhindert doppelte URIs im selben Scope. Der
Provider bestätigt den Eintrag lesend anhand dieser UUID. Bei Konflikt
oder unklarem Create-Ausgang gibt es keine Adoption und kein zweites POST.
Prüfe die Liste und importiere nur den eindeutig bestätigten Eintrag. Eine
UUID, die nur aus einem fehlgeschlagenen Create bekannt ist, belegt kein
Eigentum. Die Import-IDs lauten `project/<project UUID>/<entry UUID>` und
`user/<user UUID>/<entry UUID>`. Ein Eintrag gehört in genau einen
Terraform-Ressourcen-State.

Die autorisierte [Projekt-][injection-project] bzw.
[Benutzerliste][injection-user] enthält alle Einträge
[dieses Scopes][injection-store-list]. Bei fehlender UUID entfernt ein
erfolgreicher vollständiger Listenabruf den Eintrag aus dem State.
Fehler und Teilantworten entscheiden nicht über Abwesenheit. Die
DELETE-Handler prüfen die Eintrags-UUID [im Projekt][injection-project-delete]
bzw. [beim aktuellen Benutzer][injection-user-delete]. Der Provider
bestätigt die Abwesenheit in derselben Liste. Bei einem verlorenen
DELETE-Ergebnis liest er die Liste erneut und sendet kein zweites DELETE.

Die API hat kein Item-Update. Terraform ersetzt bei Änderungen den
einzelnen Eintrag, also können eine Lücke und eine neue UUID entstehen.
`create_before_destroy` kann bei unveränderter URI wegen des
Duplikatlimits scheitern. Ein Collection-PUT würde [alle bestehenden
Einträge löschen und neue UUIDs vergeben][injection-store-replace]. Der
Provider nutzt diesen Pfad nie. `allow_progeny = true` gilt nur für
[Benutzereinträge][injection-progeny]. `optional` und `allow_progeny`
sind standardmäßig `false`. Ohne `sort_order` hängt der Hub den Eintrag an.
[Gleichzeitige POSTs][injection-project-create] können dieselbe Position
erhalten. Setze bei Bedarf explizite Positionen ungleich `0`.

### Hub-Aggregat nur lesbar

`NewHubInjectedSkillsDataSource` liefert `scion_hub_injected_skills`. Sie
liest `system` und `user_defined` getrennt über
[`GET /hub/settings/injected-skills`][injection-hub-get]. Es gibt keine
Ressource und keine `hub_injected_skills_set`-Action. Der
[Hub-PUT][injection-hub-put] ersetzt den gesamten Satz `user_defined` und
behandelt ein fehlendes Feld als leere Liste. Einen Einzeleintrag oder
einen isolierten Reset bietet die Route nicht an. Beim Schreiben liest
der Handler zuerst den alten `system`-Satz und schreibt danach den
gesamten Wert ohne Vergleichsrevision (`expectedRevision = -1`).
Auch das [Platform-Seeding][injection-hub-seed] liest und schreibt den
gesamten Wert ohne Vergleichsrevision. Selbst eine ausdrücklich
angeforderte Action könnte deshalb parallele Änderungen am Hub-Satz
oder am System-Satz überschreiben. Ein vorgelagerter GET kann dieses
Zeitfenster nicht schließen.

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
[injection-auth-me]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_auth.go#L811-L890
[injection-uri]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/api/skill_uri_normalize.go#L36-L119
[injection-user-write]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_skills_injection.go#L405-L428
[injection-project-create]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_skills_injection.go#L159-L215
[injection-project-delete]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_skills_injection.go#L339-L400
[injection-user-delete]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_skills_injection.go#L639-L681
[injection-store-list]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/store/entadapter/skill_injection_store.go#L55-L115
[injection-store-replace]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/store/entadapter/skill_injection_store.go#L160-L200
[injection-hub-get]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_skills_injection.go#L688-L743
[injection-hub-put]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_skills_injection.go#L745-L826
[injection-hub-seed]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/platform_skills_seed.go#L74-L115

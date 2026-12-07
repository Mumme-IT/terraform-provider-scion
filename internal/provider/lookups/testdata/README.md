# Scion-Verträge für T02

Die JSON-Fixtures bilden ausgewählte Felder von [Scion v0.4.0-preview.6 bei
`8333e761f381d4baa0ea8019712aa76ec97ea03d`][pin] ab. Die Werte sind synthetisch.
Alle Pfade sind relativ zu `/api/v1`; `P` steht für `/projects/{projektUUID}`.

| GET | Antwort und Prüfung |
|---|---|
| `P` | Das Projektobjekt liegt auf oberster Ebene (`id`, `name`, `slug`). Der [Handler][project] verlangt `project.read` und kann eine Verweigerung als `404` maskieren. |
| `/templates/{id}` | Das [Templateobjekt][template] liegt auf oberster Ebene. `scopeId` ist für projektspezifische Templates [maßgeblich][scope]. `projectId` ist kein Ersatz. Für die Baseline ist nur `active` mit passendem Projekt-Scope oder globalem Scope verwendbar. `404` kann fehlende Sicht bedeuten. |
| `P/github` | Die [Projektsicht][github] verlangt `project.read`. `association.installation_id` kann `null` sein. `authorized`, `verified` und `write_allowed` sind unabhängig. `permissions.app_granted`, `requested` und `effective` stehen für unterschiedliche Ebenen. `triggers_readiness` fehlt bei geschlossenem GitHub-Trigger-Gate. |
| `P/triggers/dialects` | Die [Dialektliste][dialects] verlangt `trigger.read` und das allgemeine Trigger-Gate. Die Baseline braucht `cel` mit `admitted: true`. Die Liste meldet keine CEL-Version und belegt das GitHub-Gate nicht. |
| `/trigger-presets?source=github` | Die [Presetliste][presets] braucht Authentifizierung und beide Trigger-Gates. T02 erwartet `github.label_added` von `github` in Version `1`. Die Datenquelle kompiliert kein Preset. |
| `P/trigger-sources/github` | Die [Quellensicht][source] verlangt `project.read` und beide Trigger-Gates. `routing.status=none` ist nur bei einem einzelnen Kandidaten eindeutig. Fehlender Status ist kein `none`. `ok` erfordert das Zielprojekt als aktives Primärprojekt. `stale_primary` und Routingwarnungen wie `multi_project_repo` blockieren die Vorprüfung. |

`checked_at` bezeichnet den Zeitpunkt der App-Metadaten im [Hub-Cache][cache].
Der Vertrag liefert für die Assoziation kein eigenes Cache-Alter. Die Anzeige
`verified` kann auf internen Caches beruhen. Ein aktives Projektrouting belegt
keinen Repository-Zugriff: Die [Kandidatenauswahl][routing] ignoriert den
gespeicherten Installationsstatus. Die Vorprüfung blockiert deshalb auch bei
`repo_not_accessible`, wenn das Routing sonst passen würde. Der Erfolg ist
ein Befund über die gelesenen Voraussetzungen. Er bestätigt weder einen
frischen Token-Mint noch die aktuelle Zustellung oder den Agent-Dispatch.

Die Fixtures erlauben nur die benannten GET-Aufrufe und antworten mit
`can.bind=false` und `can.discover=false`. Der Test arbeitet ohne App-Admin.
Das ist ein lokaler Test des Provider-Vertrags, kein Berechtigungsnachweis
gegen einen laufenden Hub. Der Hub kann bei `GET P` fehlende Projektgruppen
aus älteren Datenbeständen selbst nachtragen, ohne Role Bindings zu vergeben.
Für die Baseline sollen die Gruppen des vorbereiteten Projekts schon bestehen.

## Einbindung

Der Provider reicht über `DataSourceData` einen `lookups.Reader` an die vier
Konstruktoren weiter. `Get(ctx, path, out)` dekodiert die Antwort in `out`;
der Hub-Client ergänzt die API-Basis und liefert bereinigte Fehler.

`scion_project` nimmt die UUID als `id` oder die Hosted-Referenz als
`project_ref` entgegen. Verweise auf das Projekt verwenden die kanonische
Ausgabe `id`. Für ein projektspezifisches `scion_template` muss `project_id`
angegeben werden. Die Vorprüfung `scion_project_github_trigger_settings`
erwartet `project_id`, `repository` (`owner/repo`) und `installation_id`.
Die Vorprüfung gibt bei Erfolg die Projekt-UUID als `id` aus. Diese Ausgabe
kann der Trigger als `project_id` referenzieren.

[pin]: https://github.com/GoogleCloudPlatform/scion/tree/8333e761f381d4baa0ea8019712aa76ec97ea03d
[project]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_projects_core.go#L3919-L3979
[template]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/template_handlers.go#L691-L743
[scope]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/authz_capabilities.go#L76-L97
[github]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_project_github.go#L29-L198
[dialects]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/trigger_rules.go#L60-L113
[presets]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_trigger_presets.go#L45-L68
[source]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_github_trigger_settings.go#L314-L434
[cache]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/github_app_identity.go#L602-L666
[routing]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/github_app_repo_routing.go#L140-L165

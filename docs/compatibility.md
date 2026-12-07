# Scion-Versionsmatrix: U01 (Offline)

Die Baseline ist [`8333e761f381d4baa0ea8019712aa76ec97ea03d`][basis] (`v0.4.0-preview.6`).
Der Vergleich gilt ausschließlich für [`121a72072bdd650713b7950f142608e42efd844e`][vergleich], nicht für `main` oder Nightly.
Das Profil unter [`internal/compatibility`](../internal/compatibility) beschreibt Quellbefunde. Der Provider verwendet es nicht.
`P` steht für `/api/v1/projects/{projectId}`.

| Vertrag | Baseline | Vergleichscommit |
|---|---|---|
| CEL-Umgebung | [v2][cel2]: `event` und `trigger` sind `map(string, dyn)`. | [v3][cel3]: `event` ist `trigger.Event`; `trigger` bleibt dynamisch. `event.attributes` und `event.lists` bleiben Maps mit typisierten Werten. |
| Preset-Gate | Liste und Compile benötigen `hub.triggers` und `hub.github_triggers`. Sonst `404 route not found` für angemeldete Aufrufer. [Router][preset2] · [Gate][preset2-gate] | Mindestens eine Preset-Quelle muss ihr Gate erfüllen. Sind alle geschlossen, bleibt es bei `404`. Ist nur Jira offen, gibt `GET …?source=github` `200 []` und GitHub-Compile `400` mit `unknown_preset` im Feldfehler zurück. Compile akzeptiert optional `project_id` und prüft dann den Projektzugriff. [Gate][preset3-gate] · [Handler][preset3] · [Jira-Test][preset-test] |
| Chat-Quelle | Kein Trigger-Quelltyp `chat`. Bereits registrierte Kommunikationsrouten sind kein Beleg dafür. | `hub.triggers` und `hub.chat_triggers`; Gesprächsbindung und Quellautorisierung bleiben erforderlich. Typisierte `event.message`, `event.actor` und `event.target` stammen aus projizierten Chat-Fakten. [Quelle][chat] · [Aktivierung][activation3] |
| `includeAgentMessages` | Kein Feld im Trigger-DTO. | Bool bei Create; `*bool` bei PATCH (`false` explizit, fehlend unverändert); Readback lässt `false` weg. Vor CEL schließt der Chat-Filter standardmäßig alle Ursprünge außer `user` und `bridge` aus, auch leere und unbekannte. [DTO][agent-messages] · [PATCH][agent-messages-patch] · [Readback][agent-messages-response] · [Filter][agent-messages-filter] |
| `message.offline: "start"` | Nur `skip` und `queue`; `start` wird als `400 invalid_value` abgelehnt. [Validierung][offline2] | `start` verlangt ein literales `template` und lehnt `queueTtlSeconds` ungleich `0` ab. Der Trigger-Fallback kann bei fehlendem, gelöschtem oder gestopptem Ziel dispatchen. Laufende Ziele erhalten die normale Nachricht; suspendierte Ziele folgen weiterhin dem Wake-Vertrag. Quell- und Dispatch-Rechte zusätzlich prüfen. [Validierung][offline3] · [Ausführung][offline-action] · [Tests][offline-oracle] |
| Jira-Integration (O03) | Hub-Site, Servicekonten und Link-Übersicht unter `/api/v1/jira`; Projektlink, Bindungen und Verify unter `P/jira`. Gate: `hub.jira_integration`. [Hub-Router][admin2] · [Projekt-Router][jira-project2] | Dieselben Verwaltungsrouten und dasselbe Gate. [Hub-Router][jira-admin3] · [Projekt-Router][jira-project3] |
| Jira-Trigger und -Ingress | Kein Quelltyp `jira`, keine Jira-Presets, keine Route `POST /api/v1/webhooks/jira`. [Quelltypen][source-types2] · [Ingress-Router][jira-no-ingress] | Trigger, Presets und Routing benötigen `hub.triggers`, `hub.jira_integration` und `hub.jira_triggers`. `POST /api/v1/webhooks/jira` ist separat mit dem Integrations-Gate registriert. Das Routing benötigt außerdem Projektlink, geprüfte Bindung und Projektfreigabe über `P/trigger-sources/jira`. [Quelle][jira] · [Ingress][jira-ingress] |
| SCIM | `/api/v1/admin/scim/{config,tokens}` hinter `hub.scim_provisioning`; kein `/scim/v2/*`. [Router][admin2] | Zusätzlich Discovery (`ServiceProviderConfig`, `ResourceTypes`, `Schemas`) und `Users`/`Groups` unter `/scim/v2`. Experiment **und** Betriebskonfiguration müssen aktiv sein. Die Protokollrouten verlangen SCIM-Bearer statt Provider-Credential und liefern SCIM-Fehler. [Router][scim] · [Auth][scim-auth] |
| App-Snapshots | Kein Snapshot-Handler. | `GET /api/v1/apps/snapshots/{digest}` hinter `project.applications` und `project.template_bundles`. Nur berechtigte Runtime-Broker lesen Manifest und Blob-Zugänge; der Handler ist kein allgemeiner Metadaten-Lookup. [Router][snapshot] · [Handler][app] |
| `P/app` | Kein Projektpfad. | Dieselben App-Gates. `GET` verlangt eine Benutzeridentität und Projekt-Leserecht; ohne Bindung `200` mit `binding: null`. `upgrade`, `rollback`, `detach` und `sync` sind eigene Betriebsoperationen. [Handler][app] |
| `P/workspace-migrations` | Kein Projektpfad. | Hinter `hub.workspace_migration`. Start per POST und `GET …/latest` verlangen Projekt-Update. Reincarnate und Admin-Resolve sind Betriebsoperationen. [Dispatcher][workspace-gate] · [Handler][workspace] |
| `P/broadcast` | `POST` sendet Nachrichten an laufende Agents. Der Provider exponiert den Pfad nicht. [Handler][broadcast] | Der Projektpfad fehlt in der [Allowlist][projekt3]. Daraus folgt keine Aussage über andere Messaging-Routen. |

## Jira: Verwaltungsfläche und Trigger getrennt

Preview.6 meldet bereits `webhook_url` und `webhooks_enabled` und registriert eine Route zur Secret-Rotation. Diese Verwaltungsfunktionen belegen keinen Ingress. Der Router enthält keinen Handler für die gemeldete Jira-Webhook-URL. [`JiraConfigResponse` und URL-Bildung][jira-config2] · [Hub-Router][admin2]

Die [O03-Registrierung][o03-registration] bei Provider-Commit `cf70b34a4b8166785be83511e73793753f1ab058` umfasst vier Ressourcen, vier Datenquellen und zwei Verify-Actions für die Verwaltungsfläche. Das Feld `webhooks_enabled` der Site-Ressource speichert nur den Konfigurationswert. Es schaltet in Preview.6 keinen Ingress oder Jira-Trigger frei. [O03-Schema][o03-config]

Reproduzierbarer Quellvergleich mit den unten beschriebenen lokalen Scion-Quellbäumen: Die Suche nach Quelltyp, Gate und **Routerregistrierung** ergibt keine Treffer in der Baseline (Exitcode `1`), aber Treffer im Vergleich (Exitcode `0`). Ein bloßer URL-String im Konfigurationshandler zählt dabei nicht.

```sh
pattern='HandleFunc\("/api/v1/webhooks/jira"|TriggerSourceKindJira|registerJiraTriggerSource|const JiraTriggers'
for tree in "$SCION_U01_BASELINE_SOURCE" "$SCION_U01_COMPARISON_SOURCE"; do
  status=0
  rg -n -g '*.go' -g '!*_test.go' "$pattern" \
    "$tree/pkg/hub" "$tree/pkg/store/trigger_store.go" "$tree/pkg/experiments/registry.go" || status=$?
  printf '%s: rg-Exitcode %s\n' "$tree" "$status"
done
git grep -n 'jira.New' cf70b34a4b8166785be83511e73793753f1ab058 -- internal/provider/registrations.go
```

## CEL-Goldens

Dieselben synthetischen Ereignisse und Ausdrücke laufen gegen beide originalen Scion-Regel-Engines.
Die PR-Label- und Absenderregeln verhalten sich gleich. Fehlende Sender-ID mit Presence-Guard bleibt ein Nichttreffer.
Index, `in`, `size` und Comprehensions direkt auf `event` funktionieren in v2, scheitern in v3 beim Kompilieren.
`event.recipient.kind` scheitert in v2 erst bei der Auswertung, in v3 bereits beim Kompilieren.
Ein fehlender Schlüssel in `event.attributes` ohne Guard bleibt in beiden Versionen ein Auswertungsfehler.
Ein JSON-Array zählt in v2 als vorhandener `payload`, in v3 nicht; ein JSON-Objekt bleibt verfügbar.
Nur v3 projiziert `event.source.name` aus dem nichtleeren `endpoint_name` und hydratisiert typisierte Chat-Fakten.
Beim Schreiben meldet der Hub CEL-Kompilierfehler als `400 invalid_rule`; v3 kann einen `path` im Fehlerdetail liefern. [Aktivierung v2][activation2] · [Aktivierung v3][activation3] · [Fehlerdetail][rule-error] · [PR-Preset][pr-label]

## Erkennung und Freigabegrenze

Falls erreichbar, liefert der geschützte `GET /api/v1/admin/maintenance/update-status` in beiden Pins `current.commit`. Der Wert kann `unknown` sein; auch ein gemeldeter Commit ist keine Deployment-Attestierung. Der Provider fordert dafür keine zusätzlichen Adminrechte an. Ohne belastbare Build-ID muss der Betreiber den tatsächlich ausgerollten Commit für alle Hub-Replikate anhand von Image-Digest und Build- oder Deployment-Nachweis bestätigen. Fehlt diese Zuordnung, bleibt der Build unbekannt. [Update-Status Baseline][build2] · [Update-Status Vergleich][build3] · [Commit-Fallback][commit]

`/api/v1`, Health, ein Dialekt `cel` und ein einzelner erfolgreicher Request identifizieren keinen Build. `GET P/triggers/dialects` meldet die Zulassung, nicht die CEL-Version. `GET /api/v1/experiments` meldet die freigegebene Gate-Sicht des Aufrufers; diese ersetzt weder die Credential-Klasse noch den Projektzugriff. Unvollständige Sicht oder ein mehrdeutiges `404` erlauben keine Mutation oder State-Entfernung. Das Offline-Profil führt keine Requests aus und erteilt auch für bekannte Pins keine Freigabe. [Dialekt-DTO][dialects] · [Experiment-Sicht][experiments] · [Capability-Modell](provider-spec.md#gemeinsamer-provider-vertrag)

## State und Import

Der bestehende Import bleibt ein Scope-geprüfter Read für `projektUUID/triggerUUID`. Er verwendet kanonische Listen und ignoriert deren Einzelspiegelungen. Ein Readback mit **nur** Einzelspiegelungen wird derzeit abgelehnt. Unbekannte oder nicht vollständig lesbare Definitionen werden weder nachgebildet noch überschrieben. Das Offline-Profil ändert weder State-Schema noch Import.

Nach G06 und O03 müssen alte kanonische Definitionen und vorhandener Terraform-State gegen das endgültige Schema geprüft werden: rein lesender Import, stabile IDs, geordnete Regeln und Aktionen, Preset-Form, beobachtete Pause und leerer Folgeplan. Wenn sich das State-Schema ändert, muss die Migration mit gespeichertem State des alten Schemas getestet werden. Für bisher nur skalar gespeicherte Definitionen braucht es einen tatsächlichen Readback-Beleg vor einer Übernahme. V2-Regeln, deren Verhalten unter v3 abweicht, erfordern eine explizite Entscheidung; keine stille CEL-Umschreibung. Prüfe neue oder unbekannte Felder und Start-Varianten auf verlustfreien Readback, bevor ein Profilwechsel erlaubt wird. SCIM-Protokoll, Ingress, Snapshots mit Blob-Zugängen und Workspace-Migrationen erhalten keinen Terraform-Import. Die Live-Abnahme bleibt ausgesetzt. [Importvertrag](provider-spec.md#schema-identit%C3%A4t-und-drift-von-scion_trigger) · [Plan U01](implementation-plan.md#abschluss)

## Offline-Prüfung

`go test ./internal/compatibility` prüft Profil und exakte Pin-Auswahl. Für den CEL-Vergleich werden beide unveränderten Scion-Quellbäume, Go 1.26.11 und ein vorbereiteter Go-Modulcache benötigt. Prüfe die Quell-Pins über `git rev-parse HEAD` oder `git get-tar-commit-id` beim entpackten Git-Tar-Stream. Die vertiefte Prüfung bindet dieselbe lokale Testdatei per Go-Overlay ein und verändert die Quellbäume nicht:

```sh
SCION_U01_BASELINE_SOURCE=/pfad/zur/baseline \
SCION_U01_COMPARISON_SOURCE=/pfad/zum/vergleich \
go test ./internal/compatibility -run '^TestCELGoldensAgainstPinnedScion$' -count=1
```

Ohne beide Quellbäume findet kein CEL-Vergleich statt. Die Vertiefung benutzt keinen Hub und keinen Zugangsschlüssel; sie prüft keinen Trigger-Fire.

[basis]: https://github.com/GoogleCloudPlatform/scion/tree/8333e761f381d4baa0ea8019712aa76ec97ea03d
[vergleich]: https://github.com/GoogleCloudPlatform/scion/tree/121a72072bdd650713b7950f142608e42efd844e
[cel2]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/triggerrule/triggerrule.go#L417-L431
[cel3]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/triggerrule/triggerrule.go#L426-L462
[activation2]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/triggerrule/triggerrule.go#L576-L622
[activation3]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/triggerrule/triggerrule.go#L654-L723
[rule-error]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/trigger_rules.go#L1094-L1113
[pr-label]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/trigger/github/testdata/presets/label_added__on_pr.golden.json#L1-L14
[preset2]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/server.go#L9537-L9540
[preset2-gate]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/github_app_identity.go#L89-L106
[preset3]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/handlers_trigger_presets.go#L36-L220
[preset3-gate]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/trigger_source_registry.go#L310-L341
[preset-test]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/jira_trigger_presets_test.go#L54-L141
[chat]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/chat_source_registration.go#L30-L76
[agent-messages]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/handlers_triggers.go#L407-L425
[agent-messages-patch]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/handlers_triggers.go#L1672-L1680
[agent-messages-response]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/trigger_response.go#L209-L225
[agent-messages-filter]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/trigger/evaluate.go#L492-L502
[offline2]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/authorize_scheduled_message.go#L219-L246
[offline3]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/authorize_scheduled_message.go#L257-L326
[offline-action]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/action_message.go#L69-L105
[offline-oracle]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/trigger_offline_start_oracle_test.go#L86-L301
[admin2]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/server.go#L9542-L9562
[jira-project2]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_jira_links.go#L161-L204
[jira-admin3]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/server.go#L9820-L9831
[jira-project3]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/handlers_jira_links.go#L163-L206
[source-types2]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/store/trigger_store.go#L69-L74
[jira-no-ingress]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/server.go#L9616-L9624
[jira]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/jira_source_registration.go#L43-L134
[jira-ingress]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/server.go#L9912-L9921
[jira-config2]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_jira.go#L56-L114
[o03-registration]: https://github.com/Mumme-IT/scion-terraform-provider/blob/cf70b34a4b8166785be83511e73793753f1ab058/internal/provider/registrations.go
[o03-config]: https://github.com/Mumme-IT/scion-terraform-provider/blob/cf70b34a4b8166785be83511e73793753f1ab058/internal/provider/jira/config.go#L43-L55
[scim]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/server.go#L9833-L9862
[scim-auth]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/scim_auth.go#L379-L415
[snapshot]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/server.go#L9754-L9757
[app]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/app_handlers.go#L75-L254
[workspace-gate]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/handlers_projects_core.go#L3038-L3046
[workspace]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/handlers_workspace_migration.go#L530-L597
[broadcast]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_agent_messaging.go#L4623-L4653
[projekt3]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/project_subroutes.go#L60-L114
[build2]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/update_status.go#L522-L575
[build3]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/update_status.go#L522-L575
[commit]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/version/version.go#L71-L84
[dialects]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/trigger_rules.go#L40-L71
[experiments]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/handlers_experiments.go#L38-L70

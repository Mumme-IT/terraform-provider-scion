# Scion-Versionsmatrix: U01 (Offline)

Die Baseline ist Scion **[`v0.4.0`][stable-release]** bei [`8333e761f381d4baa0ea8019712aa76ec97ea03d`][basis].
Der Vergleich gilt ausschließlich für [`121a72072bdd650713b7950f142608e42efd844e`][vergleich], nicht für `main` oder Nightly.
Das Profil unter [`internal/compatibility`](../internal/compatibility) beschreibt Quellbefunde. Der Provider verwendet es nicht.
`P` steht für `/api/v1/projects/{projectId}`.

## Prüfung der Stable-Version

Scion hat `v0.4.0-preview.6` am 7. Dezember 2026 unverändert als `v0.4.0` veröffentlicht. Beide Git-Tags zeigen auf denselben Commit. Der [GitHub-Vergleich][stable-compare] meldet `identical`, null Commits und null geänderte Dateien. Damit bleiben Router, Handler, DTOs, Autorisierung, Experiment-Defaults und CEL v2 unverändert. Das gilt auch für das GitHub-PR-Label-Preset, den Senderfilter und den Trigger-CRUD. Der Wechsel zwischen beiden Tags erfordert weder eine Provider-Codeänderung noch eine Terraform-State-Migration. [Release Notes][stable-notes]

Das veröffentlichte Linux/amd64-Archiv stimmt mit dem SHA-256-Digest des [Release-Assets][stable-release] überein. `go version -m` weist den erwarteten Scion-Commit, `vcs.modified=false` und den Versionswert `v0.4.0` aus. Die Versionskennung kann den automatisch erkannten [Update-Kanal][version-channel] und den [Standard-Tag für Agent-Images][version-image] ändern. Sie ändert nicht den API-Vertrag des Providers.

Im offiziellen Quellarchiv für `v0.4.0` bestanden die Go-Tests in `pkg/hub/trigger/github`, `pkg/triggerrule` und `pkg/hub/authzop`. Diese Tests prüfen unter anderem GitHub-Presets, CEL-Regeln und die Zuordnung von Routen zu Autorisierungsoperationen. Der Build-Nachweis gilt für das geprüfte Artefakt. Ein konkreter Hub erfordert eine separate Live-Abnahme.

## Vergleich der API-Verträge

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

Die Baseline meldet bereits `webhook_url` und `webhooks_enabled` und registriert eine Route zur Secret-Rotation. Diese Verwaltungsfunktionen belegen keinen Ingress. Der Router enthält keinen Handler für die gemeldete Jira-Webhook-URL. [`JiraConfigResponse` und URL-Bildung][jira-config2] · [Hub-Router][admin2]

Die [O03-Registrierung][o03-registration] bei Provider-Commit `cf70b34a4b8166785be83511e73793753f1ab058` umfasst vier Ressourcen, vier Datenquellen und zwei Verify-Actions für die Verwaltungsfläche. Das Feld `webhooks_enabled` der Site-Ressource speichert nur den Konfigurationswert. Es schaltet in der Baseline keinen Ingress oder Jira-Trigger frei. [O03-Schema][o03-config]

Im Vergleichscommit kann Compile für `jira.asa_mentioned` eine fehlende `account_id` aus dem Projektlink ermitteln. Dazu muss `project_id` ein Projekt benennen, für das der Aufrufer Leserechte hat. Ohne auflösbaren Link beziehungsweise Servicekonto folgen die Feldfehler `jira_not_linked` oder `jira_asa_unavailable`. Der Resolver ändert keine gespeicherte Triggerdefinition; nach einem Kontowechsel muss der Betreiber die bestehende Regel prüfen. [Jira-Resolver][jira-resolver]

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

## Finaler Trigger-Vertrag

Geprüfter Provider-Stand: `39ea714d1e82eb6270b6fa70b3247b934e4b9d54` nach G06 (`25d3eef`, `e303333`) und O03 (`cbeec0f`, `cf70b34`).

- **Schema und State:** `scion_trigger` bleibt bei Schema-Version `0`. G06 ergänzt die geordnete Aktionsliste um `message`, `github.comment` und `exec` sowie zusätzliche Felder für `dispatch_agent`. G06 erweitert auch den Subject-Vertrag und ergänzt Benachrichtigungen. Der Framework-Roundtrip liest den synthetischen State aus dem Schema vor `e303333` auch danach ohne eigenen Upgrader. Er erhält Projekt- und Trigger-ID, Regel- und Aktionsreihenfolge, typisierte Preset-Form, Pause und Revision. Fehlende neue Felder erzeugen dabei weder eine Policy noch eine Agent-Zuordnung. Das belegt die getestete Form von State v0, keine Migration zu einem künftigen v3-Provider-Schema. [Schema][provider-schema] · [State-Fixture](../internal/compatibility/testdata/trigger-state-v0.json)
- **Import und Readback:** Beide Hub-Pins geben für gültige alte skalare Speichereinträge `match.rules` und `actions` als kanonische Listen aus. Einzelspiegelungen sind kein Ersatz für diese Listen. Der Provider importiert `projektUUID/triggerUUID` mit einem Item-GET und bindet bei verifizierbarer Identität den Scope über `GET /auth/me`. Projekt und Trigger müssen übereinstimmen, der numerische ETag muss zu `authorizationRevision` passen. Der Offline-Vertrag erhält Pause, Form und G06-Aktionsreihenfolge. Unveränderte Konfiguration ergibt auf der kanonischen Fixture einen leeren Protokollplan. Readback nur mit Einzelspiegelungen, redigiertem Kommando, `includeAgentMessages`, `message.offline: "start"` oder Chat-/Jira-Quelle liefert Importfehler ohne übernommenen State. Der geprüfte Refresh mit `includeAgentMessages` meldet einen Fehler und erhält den bisherigen State. [DTO Baseline][read2] · [DTO Vergleich][read3] · [Provider-Import][provider-import]
- **Schreibantworten:** v3 kann `warnings[]` bei erfolgreichem Create/PATCH zurückgeben, etwa `dyn_on_declared_object`; Item-GET lässt diese Warnungen weg. Der strikte Baseline-Decoder lehnt die zusätzliche Eigenschaft ab. Eine abgelehnte Schreibantwort bedeutet hier nicht, dass die Hub-Mutation unterblieb. Auch ein erfolgreicher Import der gemeinsamen Teilmenge rechtfertigt daher keine v3-Schreibfreigabe. [Warnung][write3-warnings] · [Provider-Decoder][provider-read]
- **Compile:** `scion_trigger_preset` sendet nur `preset` und ein typisiertes `fields`-Objekt an `POST /api/v1/trigger-presets/compile`. Der Aufruf speichert keine Triggerdefinition. Beide gepinnten GitHub-Compiler liefern dieselben sechs Preset-IDs und bestehen ihre CEL-Goldens. Die Label-Fixture ist in beiden Quellbäumen identisch. Der Provider verlangt `200`, Typen, Regeln, Subject-Modus und Form v1 passend zur angefragten ID. Er exponiert keine `suggested_action(s)` und sendet kein `project_id`. Baseline-Compile lehnt `project_id` als unbekanntes JSON-Feld ab. Die Datenquelle prüft die Antwortform; die Ressource erlaubt nur `github` oder `webhook` und akzeptiert nur Baseline-GitHub-Formen. Ein kompiliertes Jira- oder Chat-Preset belegt keine verwaltbare Triggerdefinition. [Compile Baseline][compile2] · [Compile Vergleich][preset3] · [Provider-Compile][provider-compile] · [Provider-Validierung][provider-definition]

## Migration und Go/No-Go

**Go für den dokumentierten Offline-Vertrag der Baseline. No-Go für den Vergleichscommit als Standardprofil oder Schreibziel.** Ein unbekannter Build bleibt No-Go. Der lokale Nachweis ändert keine Registrierung, State-Version oder Berechtigung. Die Live-Abnahme bleibt ausgesetzt.

Für eine spätere Freigabe:

1. Sichere den State und bestätige Hub-Build und Gates pro Umgebung. Behalte Provider-Adresse, Hub-Namespace, Projekt- und Trigger-UUID bei. Leite weder Besitz noch fehlende Objekte aus einem mehrdeutigen `404` ab.
2. Teile vorhandene Definitionen nach dem kanonischen Item-GET ein. Übernimm nur vollständig lesbare Trigger. Vergleiche Pause, Revision, Form, Subject, Benachrichtigung, Regel- und Aktionsreihenfolge sowie deklarierte und beobachtete Rollen. Entferne keine Vergleichsfelder, um einen Import zu erzwingen. Halte redigierte `exec`-Definitionen und nicht abbildbare Vergleichsdefinitionen von Apply fern.
3. Kompiliere Match- und Subject-CEL mit der Ziel-Engine und vergleiche die Auswertung mit v2. Entscheide über Abweichungen ausdrücklich; schreibe CEL nicht automatisch um. Kompiliere Presets im Zielkontext neu und prüfe Form und Regeln getrennt. Nur bei passenden Kriterien darf die gespeicherte Form ohne erneute Deklaration erhalten bleiben.
4. Verlange vor einem Profilwechsel verlustfreien Readback, einen getesteten Schreibantwortvertrag für den Ziel-Pin und einen leeren Folgeplan für unveränderte Altdefinitionen. Falls sich das State-Schema ändert, teste einen versionierten Upgrader mit einer Fixture aus der Altversion. Unbekannte oder redigierte Inhalte dürfen keinen State ersetzen. Wenn die Auswertung einer Schreibantwort fehlschlägt, kläre die Änderung über den kanonischen Readback und die Revision, bevor ein weiterer Write erfolgt.

Die Jira-Administration der Baseline bleibt getrennt. Es gibt keinen Terraform-Import für den Jira-Ingress, das SCIM-Protokoll, Broker-Snapshots oder Workspace-Migrationen. [Importvertrag](provider-spec.md#schema-identit%C3%A4t-und-drift-von-scion_trigger) · [Plan U01](implementation-plan.md#abschluss)

## Offline-Prüfung

`GOMAXPROCS=2 go test -p 1 ./internal/compatibility` prüft Profil und exakte Pin-Auswahl. Für den CEL-Vergleich werden beide unveränderten Scion-Quellbäume, Go 1.26.11 und ein vorbereiteter Go-Modulcache benötigt. Prüfe die Quell-Pins über `git rev-parse HEAD` oder `git get-tar-commit-id` beim entpackten Git-Tar-Stream. Die vertiefte Prüfung bindet dieselbe lokale Testdatei per Go-Overlay ein und verändert die Quellbäume nicht:

```sh
SCION_U01_BASELINE_SOURCE=/pfad/zur/baseline \
SCION_U01_COMPARISON_SOURCE=/pfad/zum/vergleich \
GOMAXPROCS=2 go test -p 1 ./internal/compatibility -run '^TestCELGoldensAgainstPinnedScion$' -count=1
```

Ohne beide Quellbäume findet kein CEL-Vergleich statt. Die Vertiefung benutzt keinen Hub und keinen Zugangsschlüssel; sie prüft keinen Trigger-Fire.

Die abschließenden Schema-, State-, Import- und Compile-Tests verwenden Archive der gepinnten Provider-Commits. Die synthetische Antwort kommt vom lokalen TLS-Fixture; weder Terraform CLI noch ein Hub wird ausgeführt. Die Testdatei bleibt im Kompatibilitätsmodul.

```sh
set -eu
export GOMAXPROCS=2 GOPROXY=off GOTOOLCHAIN=local
fixtures="$PWD/internal/compatibility/testdata"
export SCION_U01_STATE_FIXTURE="$fixtures/trigger-state-v0.json"
for pin in 25d3eefb1f9b9f9b42f4f24913d8869dbaee20bf 39ea714d1e82eb6270b6fa70b3247b934e4b9d54; do (
  tree=$(mktemp -d)
  trap 'rm -rf -- "$tree"' EXIT
  git archive --output="$tree/provider.tar" "$pin"
  tar -xf "$tree/provider.tar" -C "$tree"
  python3 -c 'import json,sys; print(json.dumps({"Replace": {sys.argv[1]: sys.argv[2]}}))' \
    "$tree/internal/provider/u01_oracle_test.go" "$fixtures/trigger_provider_oracle_test.go" > "$tree/overlay.json"
  case "$pin" in
    25d3eef*) tests='^TestU01StateRoundTrip$' ;;
    *) tests='^TestU01' ;;
  esac
  (cd "$tree" && go test -p 1 -overlay overlay.json ./internal/provider -run "$tests" -count=1)
); done
```

In jedem verifizierten Scion-Quellbaum prüfen die Originaltests die GitHub-Compiler. Im Vergleichsbaum kommt der Jira-Compiler hinzu:

```sh
export GOMAXPROCS=2 GOPROXY=off GOTOOLCHAIN=local
for tree in "$SCION_U01_BASELINE_SOURCE" "$SCION_U01_COMPARISON_SOURCE"; do
  (cd "$tree" && go test -p 1 ./pkg/hub/trigger/github \
    -run '^Test(CompilePreset_GoldenAndCELCompilation|CompilePreset_RuntimeBehaviorAgainstNormalizedSemantics|Presets_RegistryAndSchemaCompleteness)$' -count=1)
done
(cd "$SCION_U01_COMPARISON_SOURCE" && go test -p 1 ./pkg/hub/trigger/jira \
  -run '^Test(CompilePreset_AllFourPresetsAndJSONShape|CompilePreset_EvaluateAgainstGoldenEvents|Normalize_GoldenFixturesAndSupportedEventCoverage)$' -count=1)
```

[basis]: https://github.com/GoogleCloudPlatform/scion/tree/8333e761f381d4baa0ea8019712aa76ec97ea03d
[stable-release]: https://github.com/GoogleCloudPlatform/scion/releases/tag/v0.4.0
[stable-compare]: https://api.github.com/repos/GoogleCloudPlatform/scion/compare/v0.4.0-preview.6...v0.4.0
[stable-notes]: https://googlecloudplatform.github.io/scion/release-notes/v0-4-0/
[version-channel]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/update_status.go#L146-L159
[version-image]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/image_tag.go#L34-L48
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
[jira-resolver]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/jira_webhook_ingress.go#L785-L846
[o03-registration]: ../internal/provider/registrations.go
[o03-config]: ../internal/provider/jira/config.go#L43-L55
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
[provider-schema]: ../internal/provider/trigger/resource_schema.go#L28-L76
[provider-import]: ../internal/provider/trigger/resource.go#L159-L185
[provider-read]: ../internal/provider/trigger/read.go#L100-L149
[provider-compile]: ../internal/provider/preset/data_source.go#L127-L188
[provider-definition]: ../internal/provider/trigger/wire.go#L72-L120
[read2]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/trigger_response.go#L532-L630
[read3]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/trigger_response.go#L567-L665
[write3-warnings]: https://github.com/GoogleCloudPlatform/scion/blob/121a72072bdd650713b7950f142608e42efd844e/pkg/hub/handlers_triggers_test.go#L4313-L4355
[compile2]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_trigger_presets.go#L78-L168

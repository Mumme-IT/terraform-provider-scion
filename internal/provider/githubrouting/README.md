# G05: GitHub-Routing und Projektquellen

| Terraform-Typ | Konstruktor |
|---|---|
| Ressource `scion_github_repo_routing` | `NewRepoRoutingResource` |
| Datenquelle `scion_github_repo_routings` | `NewRepoRoutingsDataSource` |
| Datenquelle `scion_project_github_trigger_source_settings` | `NewProjectTriggerSourceSettingsDataSource` |
| Datenquelle `scion_project_github_options` | `NewProjectOptionsDataSource` |
| Action `scion_project_github_trigger_settings_set` | `NewProjectTriggerSettingsSetAction` |

Der abweichende Name `scion_project_github_trigger_source_settings` lässt die
bestehende T02-Datenquelle `scion_project_github_trigger_settings` für die
blockierende Readiness-Prüfung unverändert.

## Primärrouting

`scion_github_repo_routing` verwaltet ausschließlich das explizite Primärziel
für eine Installation und ein Repository. Die Projektbindung verwaltet G04.
Der Import verwendet `installationID/owner/repo`, etwa `101/testorg/shared`.
Die Installations-ID muss positiv sein; `owner/repo` muss kleingeschrieben sein.

Der Hub liefert Kandidaten auch ohne explizites Ziel. Er ergänzt gespeicherte
Ziele unabhängig von der Kandidatenliste. `stale_primary` behält daher die
gespeicherte Ziel-ID, auch wenn der Hub keinen Kandidaten mehr meldet. Der
Provider übernimmt vorhandene Ziele nicht per Create. Er verweigert Updates
eines stale Primary und löscht nur mit `?installation=…`.

Der Provider prüft Installation, Hub und Identität, bevor bestätigte Abwesenheit
den State entfernt. Ein 404 der Installation, des Routing-Endpunkts oder eines
Projekts reicht dafür nicht. Bei einer extern geänderten Ziel-ID bleibt der alte
State erhalten. Prüfen Sie die Änderung und importieren Sie das Ziel bei Bedarf
ausdrücklich neu. Eine Kandidatenliste kann gecacht oder gekürzt sein.

Der Hub bietet weder Routing-Revision noch bedingtes PUT oder DELETE an.
Vor der Mutation vergleicht der Provider das aktuelle Ziel mit dem State;
danach bestätigt er das Ergebnis per GET. Verwenden Sie für jede Route nur
einen Writer über alle Terraform-States und anderen Clients hinweg.

## Projektquellen

Die Datenquellen und die Action verlangen Projekt-UUID, Installation und
Repository. Sie prüfen diese Zuordnung am projektbezogenen GitHub-Endpunkt.
Die Einstellungs-Datenquelle zeigt Schalter, Textlänge in Bytes und bereinigte
Statuswerte. Sie speichert weder den Antworttext noch rohe Fehlermeldungen.
Die Action setzt beide Felder mit höchstens einem PUT und prüft das Ergebnis
per GET. Sie verwaltet keinen eigenen State und bietet keinen Reset oder
Destroy an. Eingabetext kann in Terraform-Plänen stehen und in GitHub erscheinen.

Die Optionen-Datenquelle unterscheidet leere vollständige Listen, gekürzte
Listen, Fehler und nicht verifizierbare Cache-Daten. Labels und Branches können
private Namen enthalten. Der Hub versieht seine Cache-Einträge weder mit der
Installations-ID noch mit einer Projektversion. `fetched_at` stammt von der
Hub-Uhr am Ende der ursprünglichen Cache-Füllung, auch bei Cache-Treffern.
Ent setzt `updated` beim Schreiben des Projekts per `time.Now()` im
schreibenden Prozess. Der Wert markiert keinen Commit und ist keine Revision.

Der Provider prüft Projektbindung und `updated` vor und nach dem Abruf.
Er gibt Labels und Branches nur aus, wenn die Bindung bestätigt bleibt,
`updated` gleich bleibt und `fetched_at` mehr als 15 Sekunden danach liegt.
15 Sekunden sind der Timeout für die Cache-Füllung. Ändert sich `updated`
oder ist der Abstand zu klein, bleiben die Werte leer. Der Status ist dann
`unverified_cache`.
Diese Heuristik setzt synchronisierte Uhren der beteiligten Hub- und
Schreibprozesse voraus. Sie beweist weder die Herkunft eines Cache-Eintrags
noch ersetzt sie eine atomare Versionsprüfung. `commands_in_use` liest der Hub
direkt aus Projekttriggern.

Der Settings-Handler schreibt im Hub einen vollständigen Projekt-Snapshot.
Die G04-Schreibpfade und die G05-Action teilen eine Sperre pro Projekt im
selben Provider-Prozess. Die G05-Action hält sie von der Vorprüfung bis zum
Rücklesen.
Koordinieren Sie Schreibvorgänge anderer Prozesse oder Clients am selben
Projekt weiterhin separat.

## Gepinnter Scion-Vertrag

Geprüft an `8333e761f381d4baa0ea8019712aa76ec97ea03d`:

- [Router: Rechte und Gates][router], [Kandidaten und gespeicherte Ziele][routes],
  [PUT und DELETE][writes], [Installations-GET][installation].
- [Projektbindung und GitHub-Scope][binding], [Projekt-Snapshot für den Options-Cache][project].
- [Settings-DTO, Rechte und Snapshot-Write][settings], [Snapshot-Felder im Store][store].
- [Ent-Zeitstempel][project-time], [Hub-Uhr][hub-clock].
- [Options-DTO und Cache-Schlüssel][cache], [Options-Gates, Cache und Abruf][options].

[router]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/server.go#L9525-L9538
[routes]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/github_app_repo_routing.go#L141-L442
[writes]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/github_app_repo_routing.go#L444-L640
[installation]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_github_app.go#L546-L565
[binding]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_project_github.go#L142-L193
[project]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/store/models.go#L1243-L1279
[settings]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_github_trigger_settings.go#L80-L335
[store]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/store/entadapter/project_store.go#L376-L442
[project-time]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/ent/schema/project.go#L72-L77
[hub-clock]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_github_app.go#L996
[cache]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_project_github_options.go#L33-L68
[options]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_project_github_options.go#L185-L420

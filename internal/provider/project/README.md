# P01: Projekte und Transfermetadaten

`scion_project` legt ein Hub-Projekt mit `POST /api/v1/projects` an. Die Ressource
verwaltet Projektname, optional den Slug, optional den ganzen Satz
benutzerdefinierter Labels und optional die Projekt-Template-Markierung. Labels
stehen im Terraform-State und dürfen keine Geheimnisse enthalten. Wenn ein
optionales Feld nicht konfiguriert ist, dient es nur der Beobachtung. Die
Ressource ändert keine Eigentümer, Broker-Zuordnungen, Projekt-Einstellungen oder
registrierten Verzeichnisse. `git_remote` zeigt den normalisierten Remote eines
vorhandenen Projekts. Die erste Version legt nur Projekte ohne Git-Remote an.

`terraform import scion_project.example PROJEKT_UUID` übernimmt ein vorhandenes
Projekt. Das Terraform-Kommando sendet keine Mutation und benötigt weder einen
Broker noch die Transferfreigabe. `/projects/register` verknüpft bestehende
Checkouts und Broker; `/projects/import` liest ein Bundle und kann mehrere neue
Objekte erzeugen. Beide Abläufe bleiben beim Betreiber, ebenso Klonen und das
Übertragen von Dateien und Bundles.

Anlage und Import speichern den Fingerabdruck der normalisierten Hub-API-Basis.
Bei einer anderen Basis bricht die Ressource vor ihrem ersten HTTP-Aufruf ab.
Das gilt auch, wenn der andere Hub dieselbe Projekt-UUID kennt. State aus einem
früheren Entwicklungsstand ohne diese Bindung muss nach unabhängiger Prüfung
des Hubs und der UUID neu importiert werden.

`GET /api/v1/auth/me` bestätigt den Verwaltungsprincipal. Der Provider speichert
nur den Fingerabdruck von Principal-Typ und Benutzer-UUID. Ein erneuertes Token
desselben Benutzers bleibt zulässig, sofern seine Projektgrenze passt. Der
geprüfte Scion-Stand lässt die Abfrage für Hub- und projektgebundene User Access
Tokens unabhängig von ihren Berechtigungsselektoren zu. CI benötigt dafür keine
zusätzlichen Rechte. Die Projektoperationen prüft der Hub weiterhin einzeln.

Wenn das Profil `403` oder `404` liefert oder keinen unterstützten Principal
ausweist, kann der Provider zunächst nur die API-Basis binden. Bis zur ersten
positiven Bestätigung kann er einen Principal-Wechsel an derselben Basis nicht
erkennen. Nach bestätigter Principal-Bindung blockieren ein anderer Principal
und ein nicht bestätigbares Profil alle Projektanfragen. Die API-Basis-Bindung
erkennt keinen Austausch des Hub-Backends hinter derselben Basis.

`is_template` markiert ein Projekt als Quelle für Projektklone. Es erzeugt kein
Agent-Template. Der separate POST benötigt sowohl `project.update` als auch
`project.clone` mit Benutzeridentität und kann das Markieren verweigern, wenn
Agenten existieren. Labels in den Namensräumen `scion.io/` und `scion.dev/` sind
nicht konfigurierbar. Bei einem Label-PATCH reicht der Provider vorhandene
reservierte Labels unverändert mit, weil der Hub die gesamte Map ersetzt. Die
Hub-Baseline bietet für Projekt-PATCH, Markierung und Delete keinen
Revisionsvergleich. Änderungen durch mehrere Schreiber müssen koordiniert werden.

Wenn das Projekt angelegt wurde, aber eine spätere Prüfung oder Markierung
scheitert, meldet Terraform die UUID und speichert `creation_incomplete`.
Terraform kann die Instanz als fehlerhaft markieren. Der Provider blockiert ihre
automatische Ersetzung. Prüfen Sie die UUID auf dem Hub, entfernen Sie bei Bedarf
nur den Terraform-State-Eintrag, und importieren Sie dieselbe UUID erneut.

Destroy sendet einen Projekt-DELETE ohne `force`. `204` bestätigt die
Hub-Kaskade ohne gemeldeten Speicherrest. `200` mit `storageKept` bestätigt die
Kaskade und meldet übrig gebliebenen Speicher als Warnung. Der Provider räumt
diesen Speicher nicht selbst auf. Bei einer mehrdeutigen Antwort erfolgt ein
lesender Abgleich; `deletion_unconfirmed` blockiert weitere Mutationen. Der
Betreiber prüft Projekt und Speicher und importiert das Projekt nur erneut, wenn
es nachweislich noch vorhanden ist. Die gemeinsame Client-API unterscheidet die
beiden 404-Signaturen des Projekt-GET nicht. Der Provider behält deshalb den
State bei 404, auch wenn das Projekt außerhalb von Terraform entfernt wurde.

`scion_projects` zeigt die sichtbaren Projekte der gewählten Template-Kategorie
und folgt den Hub-Cursorn. Die Datenquelle bestätigt keine Abwesenheit auf dem
Hub. `scion_project_export_inventory` und `scion_project_import_checklist`
liefern ausgewählte Metadaten unter `project.template_bundles`. Sie laden keine
Dateien herunter und speichern keine Secret-Werte. Export-Inventar benötigt
`project.update`, Benutzeridentität und die Token-Grenze `project.export`.
Die Import-Checkliste benötigt `project.read`. Die einzelne
`scion_project`-Datenquelle gehört zu T02.

P02, P03 und F05 können `scion_project.example.id` für die jeweilige
Projekt-UUID verwenden. Mitgliedschaft und Eigentum, Settings und
Messaging-Richtlinien sowie Shared-Directory-Registrierungen haben eigene
Verträge und Schreibpfade. Der Projekt-DELETE kann diese Daten auf dem Hub
kaskadieren; Terraform-Abhängigkeiten sollten die UUID direkt referenzieren.

Der Vertrag ist anhand des Scion-Commits
`8333e761f381d4baa0ea8019712aa76ec97ea03d` geprüft. Relevante Stellen sind
`pkg/hub/handlers_projects_core.go`, `project_template_handlers.go`,
`project_delete_storage_kept.go`, `project_export_handlers.go` und
`project_import_handlers.go`. `handlers_auth.go` und
`identity_governance_token_test.go` belegen den Profilvertrag. Die lokalen
Terraform-Vertragstests verwenden TLS-Fixture-Server und keinen laufenden
Scion-Hub.

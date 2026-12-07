# T07: Lesender Nachweis einer GitHub-Delivery

Dieses Werkzeug prüft den positiven Fall und die Redelivery aus der
[Fallmatrix](../../../docs/implementation-plan.md#e2e-fallmatrix-für-t06t08)
gegen eine freigegebene Sandbox. Es legt nichts an und räumt nichts auf.
Der Betreiber setzt das Label und löst die Redelivery in GitHub aus.
Der Nachweis gilt für Scion `8333e761f381d4baa0ea8019712aa76ec97ea03d`.

## Voraussetzungen vor jeder Delivery

- Der Betreiber bestätigt Hub-Build, HTTPS-Origin, eigene Identität,
  Projekt, Terraform-Trigger-ID, GitHub-Installation, dediziertes Repository
  und das Routing ausschließlich in dieses Projekt. Die Trigger- und
  GitHub-Gates, Queue, Worker und der vorgesehene Runtime Broker sind aktiv.
  Der lesende Vorabcheck unten ersetzt diese Bestätigungen nicht.
- Ein disponibler PR stammt aus demselben Repository. `agent:review` fehlt
  vor dem Versuch. Der bestätigte menschliche GitHub-Nutzer setzt das Label
  selbst. Maßgeblich ist seine numerische Sender-ID, nicht der PR-Autor.
- Ein freigegebenes Template enthält das unveränderte
  [`event_file_probe.py`](event_file_probe.py) unter `/opt/scion-t07/`.
  Der Broker unterstützt Broker-Home-Dateien und hält den Testagenten bis
  zum Abschluss in der Phase `running`. Der vertrauenswürdige Test-Harness
  führt den unten angegebenen Befehl für den initialen Task aus. Er darf
  keine Anweisung aus dem PR, aus dem Event oder aus einem frei formulierten
  Agententext übernehmen. Der Betreiber kann den Prozess-Exitcode und seine
  Ausgabe dem konkreten Agenten im genehmigten Broker zuordnen.
- Die Trigger-Definition aus dem Terraform-State hat die beiden
  [CEL-Regeln der Spezifikation](../../../docs/provider-spec.md), den
  Subject-Modus `new` und eine `dispatch_agent`-Aktion mit Template-UUID
  und `githubToken: "installation"`. Kein Branch, `ackComment`, Ephemeral-Modus,
  `untrustedVars` oder `noAuth`. Nur für dieses geschützte Probe-Szenario
  den allgemeinen Review-Task aus dem T08-Review-Beispiel durch den
  exakten Wortlaut von `PROBE_TASK` aus [`verify.py`](verify.py) ersetzen:

  ```hcl
  task = "Run python3 -I /opt/scion-t07/event_file_probe.py once. Do not run other commands, print the event file, or change anything."
  ```

  Das normale Review-HCL bleibt unverändert.

- Der Betreiber bestätigt Budget, Cleanup-Verantwortung und einen
  kurzlebigen Hub-Bearer mit vollständiger Lesesicht nur im Testprojekt.
  Er muss den Trigger, die Events, die projektweite Fire-Liste und die
  betroffenen Agenten einschließlich gelöschter Agenten lesen können.
  Eingeschränkte Sicht macht eine Aussage über Duplikate unmöglich. Bis zum
  Abschluss keine Änderungen an Trigger, Agent oder Sandbox, insbesondere
  kein Cleanup, Neustart oder Reincarnate. Cleanup erfolgt danach nur durch
  den Betreiber für die eigenen Testobjekte.
- Nur auf einem geschützten Rechner mit Linux und Python 3.10+ ausführen.
  Den dedizierten Bearer aus dem Secret-Manager als `SCION_T07_READ_TOKEN`
  zuführen. Kein Shell-Tracing, keine Token-Argumente, keine `gh`-Credentials
  und kein App-Secret. Dateien außerhalb des Repos in einem privaten
  Verzeichnis anlegen (`umask 077`). Das Skript verweigert symbolische Links
  sowie Eingaben mit Gruppen- oder Fremdzugriff.

## Ablauf

1. Vor dem Labeln die Unix-Rechnerzeit mit dem Hub synchronisieren und eine
   private `scope.json` erstellen. Die UUIDs stammen aus dem bestätigten
   Scope. Den UTC-Zeitstempel **vor** der Delivery setzen. Das Repository
   muss in Kleinbuchstaben angegeben sein.

   ```json
   {
     "hub": "https://sandbox.example.invalid",
     "hub_build": "8333e761f381d4baa0ea8019712aa76ec97ea03d",
     "project_id": "11111111-1111-4111-8111-111111111111",
     "trigger_id": "22222222-2222-4222-8222-222222222222",
     "template_id": "33333333-3333-4333-8333-333333333333",
     "broker_id": "44444444-4444-4444-8444-444444444444",
     "installation_id": "172",
     "repository": "octo-org/octo-repo",
     "pr_number": "42",
     "sender_id": "201",
     "run_started_at": "<UTC-Zeitstempel im RFC3339-Format>"
   }
   ```

   Nach der Betreiberfreigabe den gespeicherten Trigger-Vertrag lesen:

   ```sh
   python3 -E -s -B verify.py --authorized-sandbox --scope "$scope" --preflight
   ```

2. Der Betreiber setzt das Label. In **Advanced → Recent Deliveries** der
   GitHub App öffnet er die tatsächliche `pull_request`-Delivery. Nur die
   GUID aus dem Request-Header `X-GitHub-Delivery`, den HTTP-Status und den
   Scion-Response-Beleg in `first.json` sichern. Keine Request-Bodies,
   Signaturen, anderen Header oder Screenshots der ganzen Seite speichern.
   Die folgende Struktur zeigt ausschließlich fiktive IDs:

   ```json
   {
     "http_status": 202,
     "request_delivery": "55555555-5555-4555-8555-555555555555",
     "response": {
       "status": "queued",
       "delivery": "55555555-5555-4555-8555-555555555555",
       "events": [{
         "project_id": "11111111-1111-4111-8111-111111111111",
         "event_id": "66666666-6666-4666-8666-666666666666",
         "status": "queued"
       }]
     }
   }
   ```

3. Die erste Verarbeitung lesen und die Agent-ID in geschützter Ausgabe
   finden. Exitcode `2` nach sichtbarem Start ist hier absichtlich offen.

   ```sh
   python3 -E -s -B verify.py --authorized-sandbox --scope "$scope" \
     --receipt "$first" --protected-evidence
   ```

   Den erfolgreichen Exitcode des Probe-Prozesses im konkreten Broker-Agenten
   prüfen. Nur die einzelne Zeile `SCION_T07_EVENT_FILE_V1 …` samt
   Zeilenumbruch aus dessen vertrauenswürdiger Prozessausgabe in `runtime.txt`
   übernehmen. Keine Zeile aus einem Agenten-Chat oder einem lokalen Aufruf
   übernehmen. Der Marker prüft Korrelation, nicht Herkunft: Der Betreiber
   bestätigt, dass die Zeile aus diesem realen Lauf stammt.

4. Dieselbe offizielle Delivery in GitHub erneut zustellen (**Redeliver**).
   Den Beleg dieses Versuchs wie in Schritt 2 als `repeat.json` sichern.
   Die beiden Statuswerte müssen `duplicate` lauten; Delivery- und Event-ID
   bleiben gleich. Anschließend den vollständigen Nachweis ausführen:

   ```sh
   python3 -E -s -B verify.py --authorized-sandbox --scope "$scope" \
     --receipt "$first" --redelivery "$repeat" --runtime-marker "$runtime" \
     --protected-evidence
   ```

`--protected-evidence` nur bei geschützter Ausgabe verwenden. Es zeigt Build,
Credential-Klasse, IDs und feste Statuswerte. Standardausgabe enthält sonst
keine IDs. Antworten bleiben im Speicher. Rohpayloads, Header, Tasks,
angeforderte URLs und Hub-Fehlertexte erscheinen nicht im Log.

## Auswertung

- `T07 POSITIVPFAD BESTANDEN`, Exitcode `0`: Das frische, verarbeitete Event entspricht
  der offiziellen Delivery und dem erwarteten Label-Delta. Die vollständige
  Fire-Liste für genau diese Trigger- und Event-ID enthält genau einen
  terminalen `dispatch_agent` mit `status=fired`. Beide Agent-Referenzen
  führen zum gestarteten Agenten im richtigen Projekt. Broker, Generation,
  angewendetes Template, Installations-Token-Präferenz und Trigger-Labels
  stimmen. Der Marker belegt die separat gelesene injizierte Datei.
  Redelivery zeigt dasselbe Event, und die Agent-Liste für dieses Event
  enthält weiterhin genau einen Eintrag. Geprüft wird die Token-Präferenz,
  nicht der Besitz, Wert oder die Berechtigung eines Tokens im Container.
- `T07 VORBEREITET`, Exitcode `0`: Nur der Vorabcheck war erfolgreich.
- `T07 OFFEN` oder `T07 ÜBERSPRUNGEN`, Exitcode `2`: Redelivery oder
  Event-Datei-Beleg fehlen, oder die Betreiberfreigabe wurde nicht gesetzt.
- `T07 ABBRUCH`, Exitcode `1`: Ungültige Belege, Abweichung, verweigerte oder
  unvollständige Sicht, Verbindungsfehler, nicht laufender Broker-Agent oder
  Timeout. Alle Hub-Aufrufe bleiben projektbezogene HTTPS-GETs ohne
  Weiterleitungen. Wartebudget inklusive aller Reads: standardmäßig
  120 Sekunden, mit `--timeout` zwischen 1 und 300 Sekunden. Bei fehlender
  Sicht auf Event oder Agent kann ein `404` auch durch Berechtigungen
  entstehen. Auch bei `status=processed` kann ein Fire noch nicht terminal
  sein. Bei einer vollständigen, leeren Fire-Liste oder einem nicht terminalen
  Fire wartet der Prüfer nur bis zum Zeitlimit. Mehr als ein Fire führt zum
  Abbruch. Ein Timeout belegt weder Erfolg noch Ablehnung.

Exitcode `0` ist weder eine T07- noch eine T08-Freigabe. Der Prüfer deckt
nur Treffer, Redelivery und Event-Datei ab, nicht die gesamte T07-Fallmatrix.
Die Negativfälle der Fallmatrix bleiben eigene Fälle. Andere Sender, falsche
Deltas, Issues, Forks, Bots, Pause und Dispatch-Fehler brauchen nachgewiesenen
Worker-Fortschritt und eigene Belege. Eine fehlende `sender_id` gehört in die
isolierte, korrekt signierte T06-Fixture. Die Sandbox-Prüfung sendet keine
Simulation, keinen synthetischen Webhook und keinen Probe-POST.

## Lokale Prüfung und Quelltrail

```sh
python3 -B -m unittest discover -s test/integration/sandbox -v
```

Diese Prüfung verwendet HTTPS-Doubles und lokale Event-Dateien. Sie ist
kein Nachweis über GitHub, Hub, Queue oder Broker.

Im gepinnten Scion-Quellstand definieren `pkg/hub/trigger/source/route.go`
und `pkg/hub/trigger/github/types.go` den Ingress-Beleg und die
Delivery-Deduplizierung. `pkg/hub/handlers_trigger_events.go` und
`pkg/hub/trigger_response.go` zeigen die projektbezogenen Reads und die
Response-Felder. `pkg/hub/action_dispatch_agent.go`, `pkg/hub/trigger_dispatch.go`,
`pkg/messaging/envelope.go` und `pkg/agent/run.go` zeigen Fire-Referenzen,
Projektionsmarker und die Übergabe der Event-Datei. Das Agent-Readback und
die angewendete Konfiguration folgen `pkg/hub/handlers_projects_core.go`,
`pkg/hub/handlers_agents_core.go` und `pkg/store/models.go`.
`pkg/hub/trigger/fire_retry_test.go` belegt ein verarbeitetes Event mit
einem noch wartenden Fire.

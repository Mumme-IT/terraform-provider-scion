# Scion: Review-Agent bei einem neuen PR-Label

Das Beispiel verwaltet den Trigger `pr-label-review` in einem vorhandenen Scion-Projekt. Er startet einen Agenten, wenn der festgelegte GitHub-Sender einem PR das Label `agent:review` hinzufügt. Ein bereits vorhandenes Ziellabel genügt nicht, wenn das Ereignis ein anderes Label hinzufügt. Fork-PRs und Bots sind über die Preset-Regeln ausgeschlossen. Die zusätzliche CEL-Regel vergleicht `sender_id` als Dezimalstring und lehnt Ereignisse ohne dieses Attribut ab. PR-Autor, Login und Installations-ID ersetzen die Sender-ID nicht.

Der Agent verwendet die literale ID des vorhandenen Templates und ein GitHub-Token der Installation. Der feste Task liest den Kontext aus `SCION_TRIGGER_EVENT_FILE`. Die Definition enthält weder einen Checkout des PR-Branches noch einen Kommentar. Weil die Sender-Regel die Preset-Regeln ergänzt, bleibt `match.form` ungesetzt. GitHub App, Installation, Projekt, Routing und Template bleiben beim Betreiber.

**Stand:** Das Beispiel nutzt die integrierten Lookups aus T02 und das Preset aus T03. Die abschließende Prüfung mit `terraform validate` folgt nach der Integration von T04. Automatisierte E2E-Tests sind zunächst zurückgestellt; der Betreiber prüft den Trigger selbst an einem Projekt. Dieses Beispiel belegt keinen Live-Lauf und erteilt keine Freigabe nach T08.

## Voraussetzungen

- Terraform Core ≥ 1.11 und ein Build von `mumme-it/scion`, der die Datenquellen und `scion_trigger` aus dem Beispiel bereitstellt. Das Beispiel benötigt keine Terraform Actions. Optionale Terraform Actions für Pause und Resume setzen Core ≥ 1.14 voraus. Für die Abnahme den Provider-Build und den Ziel-Hub gegen die [Scion-Baseline](../../docs/provider-spec.md) prüfen.
- Ein vorhandenes Projekt mit dem erwarteten GitHub-Remote und ein aktives globales oder projektgebundenes Agent-Template. Der Template-Lookup verwendet die Projekt-ID in beiden Fällen. Ein namensgleiches Template in einem anderen Scope ist kein Ersatz. Der Runtime Broker muss die Event-Datei für den Agenten bereitstellen.
- Der Betreiber aktiviert `hub.triggers` und `hub.github_triggers`. Er richtet die GitHub App mit erreichbarem HTTPS-Ingress ein und gibt das Repository in der Installation frei.
- `scion_project_github_trigger_settings` prüft lesend CEL, Preset, Projektbindung, Repository, Installation, Berechtigungsmetadaten und Routing. Der Trigger bezieht seine Projekt-ID aus diesem Lookup. Ein Fehler im Lookup blockiert den Plan. Die Prüfung belegt weder Trigger-Schreibrechte noch Token-Ausstellung, Webhook-Zustellung oder einen Laufzeitstart.
- Das Benutzer-Credential für CI hat die erforderlichen Leserechte sowie `trigger.list`, `trigger.read`, `trigger.create`, `trigger.update` und `trigger.delete`. Der Dispatch braucht `agent.create` und das Recht, die wirksame Agent-Rolle zu delegieren. App-Adminrechte sind dafür nicht vorausgesetzt.

## Lokalen Build validieren

Solange kein veröffentlichter Provider verfügbar ist, vom Stammverzeichnis des Repositorys aus einen lokalen Build validieren:

```sh
build_dir="$(mktemp -d)"
go build -o "$build_dir/terraform-provider-scion" .
cat > "$build_dir/terraform.rc" <<EOF
provider_installation {
  dev_overrides {
    "registry.terraform.io/mumme-it/scion" = "$build_dir"
  }
  direct {}
}
EOF
TF_CLI_CONFIG_FILE="$build_dir/terraform.rc" terraform -chdir=examples/github-pr-label validate
```

In diesem Modus `terraform init` auslassen. `terraform validate` benötigt weder Hub-Zugang noch Credentials und prüft das Beispiel gegen das lokale Provider-Schema. Die nachfolgenden Schritte für die geschützte Umgebung setzen eine freigegebene Installationsquelle voraus.

## Plan, Apply und Refresh

Im Verzeichnis `examples/github-pr-label` arbeiten. `SCION_ENDPOINT` auf die HTTPS-Basis des Hub ohne `/api/v1` setzen. `SCION_TOKEN` aus der geschützten Umgebung beziehen. Das Token weder in Terraform-Variablen noch in `*.tfvars`, Ausgaben oder Logs übernehmen. So enthält die Konfiguration kein Provider-Secret für Plan oder State.

| Terraform-Eingabe | Wert |
|---|---|
| `TF_VAR_project_id` | UUID des geprüften Zielprojekts |
| `TF_VAR_template_id` | UUID des aktiven globalen oder projektgebundenen Agent-Templates |
| `TF_VAR_repository` | Erwartetes GitHub-Repository als `owner/repo`, ohne URL |
| `TF_VAR_installation_id` | Erwartete GitHub-App-Installations-ID als positive Ganzzahl bis `9223372036854775807` |
| `TF_VAR_sender_id` | Positive numerische GitHub-Benutzer-ID des freigegebenen Senders, z. B. `12345678` |

Die folgenden Schritte sind für die geschützte Umgebung vorgesehen. Provider und Version müssen dort aus der freigegebenen Quelle verfügbar sein. State verschlüsselt und zugriffsbeschränkt ablegen. Gespeicherte Pläne im geschützten Arbeitsbereich behalten.

```sh
terraform init
terraform validate
terraform plan -out=create.tfplan
```

**Die Anlage ist sofort aktiv.** Die Baseline kann keinen pausierten Trigger anlegen. Ein nachträgliches Pausieren schließt das aktive Zeitfenster nicht. Wenn bereits das erste aktive Zeitfenster unzulässig ist, den Create nicht anwenden.

Den gespeicherten Plan prüfen: Für die Neuanlage muss er genau einen Add für `scion_trigger.review` zeigen. Prüfen, dass `match.types` nur `github.pull_request.labeled` enthält, die erste Regel das Label-Delta sowie PR-, Fork- und Bot-Merkmale prüft und die zweite Regel nur die freigegebene Sender-ID zulässt. Außerdem Template-ID, Projekt und die einzelne Dispatch-Aktion prüfen. Erst nach Freigabe exakt diesen Plan mit State-Lock und derselben Hub- und Berechtigungsgrenze anwenden. Ein gespeicherter Plan garantiert keine erneute Readiness-Abfrage beim Apply. Wenn sich Bindung, Routing oder Rechte seit dem Plan geändert haben, neu planen und erneut freigeben.

```sh
terraform apply create.tfplan
```

Nach erfolgreicher Anlage die gelesene Trigger-ID und den Status im erwarteten Projekt prüfen. Dann einen zweiten regulären Plan und einen Refresh-only-Plan erstellen:

```sh
terraform plan -detailed-exitcode
terraform plan -refresh-only -out=refresh.tfplan
```

Der zweite reguläre Plan muss leer sein (Exitcode `0`; `2` bedeutet Änderungen, `1` einen Fehler). Der Refresh-only-Plan zeigt externe Änderungen am gelesenen Zustand. Nur wenn geprüfte Änderungen in den State übernommen werden sollen, `terraform apply refresh.tfplan` ausführen. Ein Refresh-only-Apply ändert die Trigger-Definition im Hub nicht. Ein nachfolgender regulärer Plan zeigt, ob die Definition vom Soll abweicht.

## Unklare Anlage und Import

Ein Timeout, Abbruch oder `5xx` nach dem POST beweist nicht, dass die Anlage fehlgeschlagen ist. Auch bei einem Namenskonflikt den Apply nicht wiederholen und keinen Ersatznamen wählen.

1. Schreibende Läufe anhalten. Falls die Antwort oder Diagnose eine Trigger-UUID enthält, das Item im bestätigten Hub und Zielprojekt lesend prüfen. Sonst die Trigger-Liste im Zielprojekt vollständig über alle Seiten lesen und exakt nach `pr-label-review` suchen. Die Definition jedes Kandidaten über den Item-Read prüfen.
2. Projekt, Quelle, Regeln, Aktionen und Template mit der geplanten Definition vergleichen. Gleiche Konfiguration beweist kein Eigentum. Eine leere, eingeschränkte oder unvollständige Sicht beweist keine Abwesenheit. Bei unklarer Sicht Anlage und Übernahme blockiert lassen, bis der Betreiber die Existenz und das Eigentum geklärt hat.
3. Nur eine ausdrücklich zur Übernahme freigegebene, geprüfte Definition importieren. Wenn der Ziel-State die geprüfte UUID bereits unter `scion_trigger.review` führt, genügt der Readback. Erst nach belastbar bestätigter Abwesenheit einen neuen Create planen.

Mit denselben Eingaben und derselben Hub-Identität importieren. Im isolierten Import-Test den bisherigen schreibenden Lauf sperren. Zu jedem Zeitpunkt darf nur ein State als schreibender Eigentümer desselben Triggers dienen.

```sh
terraform import scion_trigger.review 'PROJEKT_UUID/TRIGGER_UUID'
terraform plan -detailed-exitcode
```

Beide Platzhalter durch kanonische UUIDs ersetzen. Triggername, Delivery-GUID und Event-ID sind keine Trigger-UUIDs. Der Import liest die Definition und aktualisiert den State; er legt nichts an und schaltet den Trigger nicht um. Bei Abweichungen erst den Plan prüfen, bevor eine bewusste Korrektur freigegeben wird.

## Externe Pause und konkurrierende Änderungen

`status` und `status_reason` sind beobachtete Werte. Eine externe Pause bleibt bei Import, Refresh und Definitionsänderung erhalten. Bei einem Revisionskonflikt nicht erneut anwenden: neu lesen, neu planen und erneut freigeben. Ein veralteter Plan darf die neuere Definition nicht überschreiben.

Ein Entzug des Repository-Zugriffs kann den Trigger als `paused` mit Grund `source_deleted` zurücklassen. Den Zugriff außerhalb von Terraform klären. Die Wiederherstellung des Zugriffs hebt die Pause nicht auf. Resume ist ein eigener, ausdrücklich freizugebender Betriebsschritt mit erneuter Quellen- und Rechteprüfung.

## Manueller Projektcheck und spätere Sandbox-Abnahme

Den manuellen Projektcheck nur in einem freigegebenen Projekt ausführen. Unprivilegierte PR-Jobs verwenden nur lokale Fixtures. Für die spätere T08-Abnahme bleiben T05 und T07 sowie eine getrennte Sandbox mit dediziertem Repository und geschütztem Job erforderlich. Nur kurzlebige, begrenzte Credentials verwenden. Die folgenden Prüfschritte beschreiben diese spätere Abnahme; sie wurden hier nicht ausgeführt.

1. Create, Readback und einen zweiten leeren Plan nachweisen. Den Trigger in einen isolierten State importieren und den bisherigen schreibenden Lauf gesperrt halten.
2. Eine externe CEL-Änderung im regulären Plan nachweisen. Die Korrektur mit der zum Plan gehörenden Revision anwenden. Mit einem veralteten Plan separat nachweisen, dass keine neuere Definition überschrieben wird.
3. Den Trigger extern pausieren. Nach Import, Refresh und Definitionsänderung den Status `paused` prüfen. Repository-Entzug nur in einer separaten, dafür freigegebenen Fixture testen: `source_deleted`, verweigertes Resume und nach Wiederherstellung ausschließlich explizites Resume.
4. Den echten GitHub-Label-Fall und die Gegenproben aus der [E2E-Fallmatrix](../../docs/implementation-plan.md#e2e-fallmatrix-für-t06t08) nachweisen. Delivery, Event-ID und Terraform-Trigger-ID bis zum terminalen Fire korrelieren. Für den Treffer `dispatch_agent`, `status=fired` und den gestarteten Agenten samt Template und Event-Datei prüfen. `202` und Simulation bestätigen keinen Laufzeitstart.
5. Das Löschen der Trigger-Definition nur nach gesonderter Freigabe prüfen. Bereits gestartete Agenten separat abschließen. Die bereitgestellten Elternobjekte nicht löschen.

Bereinigte CI-Evidenz enthält Build und Versionen, Credential-Klasse, IDs, Zähler und Status. Keine Secrets, Task-Inhalte, Payloads, rohen Pläne oder State-Dumps veröffentlichen. Ohne T05, T07 und den geschützten Sandbox-Nachweis bleibt T08 offen.

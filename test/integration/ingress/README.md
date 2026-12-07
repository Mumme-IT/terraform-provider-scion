# T06: isolierte Scion-Ingress-Baseline

```sh
mise exec go@1.26.10 -- test/integration/ingress/run.sh /pfad/zum/lokalen/scion-checkout
```

Der Lauf benötigt Linux mit unprivilegierten Benutzer- und Netzwerk-Namespaces, `ip`, Git, Bash und Python 3. Scion ist auf `8333e761f381d4baa0ea8019712aa76ec97ea03d` gepinnt und benötigt Go 1.26.11. Der Runner wählt dieses Toolchain-Release, auch wenn `mise` Go 1.26.10 startet. Toolchain und Go-Module müssen bereits lokal verfügbar sein. Der Test lädt keine Abhängigkeiten herunter.

Der Runner liest den Commit aus dem lokalen Checkout und baut eine temporäre Kopie mit einem Go-Overlay. Der Checkout bleibt unverändert. Der Test startet Scions echten Hub mit einer temporären SQLite-Datei, der produktiven HTTP-Router-Konfiguration und den echten Queue-Workern. Er verwendet eingerichtete lokale Installations- und Bindungsdaten, eine synthetische App-Identität und einen separaten Loopback-Endpunkt als GitHub-Gegenstelle. Der Namespace hat nur Loopback und keinen Zugang zum Hostnetz. Kann der Runner die Isolation nicht herstellen, bricht er ab.

Der Hub kompiliert das Preset `github.label_added` und legt den Trigger per HTTP an. Die Fixture ergänzt die Senderregel und setzt eine eigene `dispatch_agent`-Aktion. Die Fixture verwendet für jeden Fall eine neue Delivery-GUID und andere signierte Bytes. Nur die Redelivery wiederholt beides.

Die Ausgabe trennt lokal signierte Zustellungen, Worker-Ergebnisse und Simulation. Sie enthält HTTP-Status, IDs, Zähler und Fehlerklassen, aber keine Signaturen, Tokens, Payloads oder gerenderten Tasks. Für jede angenommene und eingereihte Zustellung wartet der Test begrenzt auf `processed`. Die Fire-Liste muss vollständig und ohne caller-spezifischen Filter lesbar sein. Der Test prüft `simulate` mit `includeValues:false`, rendert den gespeicherten Treffer und vergleicht die Fire-Liste vor und nach der Diagnose.

Bei einem gültigen Match versucht die echte Aktion einen Dispatch. Absichtlich ist kein Broker eingerichtet. Der erwartete Nachweis ist ein korrelierter Fire mit `status=failed` und fehlendem Broker als Ursache. Scion zählt in `event.fireCount` nur erfolgreiche Fires. Deshalb kann `fireCount` auch bei einem vorhandenen fehlgeschlagenen Fire `0` sein. Die Baseline trifft keine Aussage über einen erfolgreichen Agentenstart.

Diese Baseline erstellt den Trigger ohne Terraform und benötigt T04 nicht. Ein vollständig bestandener Lauf ist noch nicht belegt. Die integrierte Abnahme mit einem über T04 angelegten Trigger und die Prüfung mit echter GitHub-App und ausführendem Broker bleiben offen.

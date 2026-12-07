# T04: Wire-Fixtures

Die JSON-Dateien enthalten synthetische IDs und Aufgaben. Sie wurden gegen den
Quellcode von Scion `8333e761f381d4baa0ea8019712aa76ec97ea03d` geprüft.
Sie stammen aus keinem Live-Lauf.

- [`create.json`](create.json) folgt
  [`CreateTriggerRequest` und dem Create-Handler][create]. Die GitHub-Quell-ID
  ist leer. Der Handler setzt `active`; der Request enthält weder Status noch
  Revision.
- [`read.json`](read.json) folgt [`TriggerResponse`][response] und der
  [Projektion kanonischer Listen][projection]. Die gepinnte Preset-Fixture
  [für ein PR-Label][preset] ist die Referenz für Typ, Regel und Form.
  Einzelspiegelungen sind nicht Teil der Definition.
- [`patch-metadata.json`](patch-metadata.json) und
  [`patch-rules.json`](patch-rules.json) folgen
  [`UpdateTriggerRequest`][create] und der [Anwendung des Match-PATCH][match].
  Leere Werte können explizit sein. Regeln oder Typen ohne mitgeschickte Form
  entfernen die gespeicherte Form. Ein PATCH für Name, Beschreibung oder
  Grenzen lässt sie stehen.
- Der [ETag-Ausgeber][etag] liefert die in Anführungszeichen gesetzte Revision.
  Der [If-Match-Parser][if-match] akzeptiert nur positive Revisionen.
  Der [Update-Handler][revision] akzeptiert `expectedRevision: 0` im Body.
- Ein [echter Handler-Test][roles] belegt, dass ein Echo der gespeicherten
  Default-Rolle bei gepaarten Aktionen die Rolle erhält. Weglassen löst
  die Rolle neu auf. `effectiveAgentRole` ist kein Schreibargument.

[`resource.tf`](resource.tf) verwendet die gepinnte Preset-Fixture über einen
lokalen HTTPS-Stub. Der Terraform-Adapter zeigt beim Ändern der Kriterien die
Entfernung einer nicht deklarierten Form im Plan. Bei unveränderten Kriterien
erhält er die importierte Form. Der Wire-Vertrag prüft Struktur und Version,
kompiliert aber kein Preset und leitet keine Form aus CEL ab.

Bestätigte Abwesenheit erfordert den exakten [Item-404][item], dieselbe HTTPS-
API-Basis, denselben Benutzer laut [`auth/me`][identity] und eine erfolgreiche
Antwort für das kanonische [Elternprojekt][project]. Ohne diesen Nachweis
bleibt der Zustand erhalten. Die Vor- und Nachprüfung meldet sichtbare
Konkurrenz, kann jedoch gleichzeitige Änderungen bei Revision `0`, reine
Metadatenänderungen oder Änderungen zwischen GET und DELETE nicht verhindern.

[create]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_triggers.go#L385-L500
[response]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/trigger_response.go#L107-L218
[projection]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/trigger_response.go#L532-L633
[preset]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/trigger/github/testdata/presets/label_added__on_pr.golden.json#L1-L54
[match]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_triggers.go#L1496-L1590
[etag]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_triggers.go#L748-L750
[if-match]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_access_constraints.go#L2063-L2079
[revision]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_triggers.go#L1380-L1404
[roles]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/trigger_installation_default_role_test.go#L532-L639
[item]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_triggers.go#L1262-L1289
[identity]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_auth.go#L811-L891
[project]: https://github.com/GoogleCloudPlatform/scion/blob/8333e761f381d4baa0ea8019712aa76ec97ea03d/pkg/hub/handlers_projects_core.go#L3928-L3984

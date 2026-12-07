terraform {
  required_providers {
    scion = { source = "local/scion" }
  }
}

variable "template" {
  type    = string
  default = "pr-review"
}

data "scion_trigger_preset" "pr_label" {
  preset = "github.label_added"
  fields = {
    on            = "pull_request"
    label         = "agent:review"
    include_forks = false
    allow_bots    = false
    subject_mode  = "new"
  }
}

resource "scion_trigger" "review" {
  match = {
    types = data.scion_trigger_preset.pr_label.types
    rules = concat(data.scion_trigger_preset.pr_label.rules, [{
      dialect = "cel"
      expr    = "('sender_id' in event.attributes) && event.attributes.sender_id == '12345'"
    }])
  }
  subject = { mode = "new" }
  actions = [{
    type         = "dispatch_agent"
    template     = var.template
    task         = "Prüfe den Pull Request. Lies Repository und PR-Nummer aus der Datei unter SCION_TRIGGER_EVENT_FILE."
    github_token = "installation"
  }]
}

output "compiled_form" {
  value = data.scion_trigger_preset.pr_label.form
}

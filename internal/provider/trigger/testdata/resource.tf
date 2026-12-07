terraform {
  required_providers {
    scion = { source = "local/scion" }
  }
}

variable "sender_id" {
  type     = string
  nullable = false
  default  = "12345"

  validation {
    condition     = can(regex("^[1-9][0-9]*$", var.sender_id))
    error_message = "sender_id must be a positive decimal GitHub user ID."
  }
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
  project_id = "628217eb-77ca-4563-8576-5e39e8cd399e"
  name       = "pr-review"
  source     = { kind = "github" }

  match = {
    types = data.scion_trigger_preset.pr_label.types
    rules = concat(data.scion_trigger_preset.pr_label.rules, [{
      dialect = "cel"
      expr    = "('sender_id' in event.attributes) && event.attributes.sender_id == '${var.sender_id}'"
    }])
  }
  subject = { mode = "new" }
  actions = [{
    type         = "dispatch_agent"
    template     = "pr-review"
    task         = "Review the pull request."
    github_token = "installation"
  }]
}

terraform {
  required_version = ">= 1.11"

  required_providers {
    scion = {
      source = "mumme-it/scion"
    }
  }
}

provider "scion" {}

variable "project_id" {
  description = "UUID des vorhandenen Scion-Projekts."
  type        = string
  nullable    = false
}

variable "template_id" {
  description = "ID des vorhandenen, im Zielprojekt nutzbaren Agent-Templates."
  type        = string
  nullable    = false
}

variable "sender_id" {
  description = "Numerische GitHub-Benutzer-ID des einzigen zugelassenen Senders, als Dezimalstring."
  type        = string
  nullable    = false

  validation {
    condition     = can(regex("^[1-9][0-9]*$", var.sender_id))
    error_message = "sender_id muss eine positive dezimale GitHub-Benutzer-ID sein."
  }
}

data "scion_project" "target" {
  id = var.project_id
}

data "scion_template" "review" {
  id = var.template_id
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
  project_id = data.scion_project.target.id
  name       = "pr-label-review"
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
    template     = data.scion_template.review.id
    task         = "Prüfe den Pull Request. Lies Repository und PR-Nummer aus der Datei unter SCION_TRIGGER_EVENT_FILE."
    github_token = "installation"
  }]
}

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
  description = "UUID des vorhandenen globalen oder projektgebundenen Agent-Templates."
  type        = string
  nullable    = false
}

variable "repository" {
  description = "Erwartetes GitHub-Repository im Format owner/repo."
  type        = string
  nullable    = false
}

variable "installation_id" {
  description = "Numerische ID der erwarteten GitHub-App-Installation."
  type        = number
  nullable    = false

  validation {
    condition     = var.installation_id > 0 && var.installation_id <= 9223372036854775807 && floor(var.installation_id) == var.installation_id
    error_message = "installation_id muss eine ganze Zahl zwischen 1 und 9223372036854775807 sein."
  }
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
  id         = var.template_id
  project_id = data.scion_project.target.id
}

data "scion_project_github_trigger_settings" "target" {
  project_id      = data.scion_project.target.id
  repository      = var.repository
  installation_id = var.installation_id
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
  project_id = data.scion_project_github_trigger_settings.target.id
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

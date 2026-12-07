package triggerextensions_test

import (
	"testing"

	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/triggerextensions"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
)

func TestExtensionSchema(t *testing.T) {
	actions := triggerextensions.ActionsAttribute()
	attrs := actions.NestedObject.Attributes
	if !attrs["command"].IsSensitive() || !attrs["effective_agent_role"].IsComputed() ||
		attrs["effective_agent_role"].IsOptional() {
		t.Fatal("Exec arguments must be sensitive and effective role must be read-only")
	}
	s := schema.Schema{Attributes: map[string]schema.Attribute{
		"actions": actions,
		"subject": triggerextensions.SubjectAttribute(),
		"notify":  triggerextensions.NotifyAttribute(),
		"form":    triggerextensions.PresetFormAttribute(),
	}}
	if diagnostics := s.ValidateImplementation(t.Context()); diagnostics.HasError() {
		t.Fatal(diagnostics)
	}
}

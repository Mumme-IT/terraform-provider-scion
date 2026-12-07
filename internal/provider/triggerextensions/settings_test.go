package triggerextensions_test

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/triggerextensions"
)

func TestSubjectAndNotifyBaselineDefaults(t *testing.T) {
	subject, err := (triggerextensions.Subject{CoalesceWindow: "2m"}).Normalized()
	if err != nil {
		t.Fatal(err)
	}
	if subject.Mode != "new" || subject.Dialect != "cel" || subject.CoalesceWindow != "2m0s" {
		t.Fatalf("Unexpected resolved subject: %#v", subject)
	}
	if _, err := (triggerextensions.Subject{CoalesceWindow: "600.5s"}).Normalized(); err == nil {
		t.Fatal("Accepted out-of-range fractional coalescing window")
	}
	outcomes, err := (triggerextensions.Notify{}).Normalized()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(outcomes.OnOutcomes, []string{"failed", "refused", "expired"}) ||
		outcomes.UserNotice == nil || !*outcomes.UserNotice {
		t.Fatalf("Unexpected notification defaults: %#v", outcomes)
	}
}

func TestPresetFormPatchPresence(t *testing.T) {
	form, err := triggerextensions.DecodePresetForm(json.RawMessage(`{"preset":"github.pr_updated","version":1,"fields":{"allow_bots":false}}`))
	if err != nil {
		t.Fatal(err)
	}
	patch, detach, err := triggerextensions.PlanPresetFormPatch(form, form, false)
	if err != nil || detach || patch != nil {
		t.Fatalf("Metadata change must preserve form: %s %v %v", patch, detach, err)
	}
	patch, detach, err = triggerextensions.PlanPresetFormPatch(form, nil, true)
	if err != nil || !detach || patch != nil {
		t.Fatalf("Rule change without form must predict detachment: %s %v %v", patch, detach, err)
	}
	patch, detach, err = triggerextensions.PlanPresetFormPatch(form, nil, false)
	if err != nil || !detach || patch == nil || string(*patch) != "null" {
		t.Fatalf("A form-only removal must set explicit null: %s %v %v", patch, detach, err)
	}
}

func TestSubjectNotifyAndPresetFormFixture(t *testing.T) {
	raw := fixture(t, "subject_notify_form.json")
	var read struct {
		Match struct {
			Form json.RawMessage `json:"form"`
		} `json:"match"`
	}
	if err := json.Unmarshal(raw, &read); err != nil {
		t.Fatal(err)
	}
	subject, notify, err := triggerextensions.DecodeSettings(raw)
	if err != nil || subject.Mode != "reuse" || subject.CoalesceWindow != "30s" {
		t.Fatalf("Unexpected subject: %#v, %v", subject, err)
	}
	if err := (triggerextensions.Subject{Dialect: "cel"}).ValidateCreate(); err == nil {
		t.Fatal("Accepted an explicitly authored dialect without an expression")
	}
	form, err := triggerextensions.DecodePresetForm(read.Match.Form)
	if err != nil || form.Preset != "github.pr_updated" || form.Version != 1 {
		t.Fatalf("Unexpected form: %#v, %v", form, err)
	}
	assertJSON(t, form.Fields, `{"allow_bots":false,"allowed_associations":["OWNER","MEMBER","COLLABORATOR"],
		"base_branches":["default"],"coalesce_window":"30s","include_drafts":false,"include_forks":false,"subject_mode":"reuse"}`)
	patch, detach, err := triggerextensions.PlanPresetFormPatch(nil, form, true)
	if err != nil || detach || patch == nil {
		t.Fatalf("Did not send the specified form with new rules: %s, %v, %v", patch, detach, err)
	}
	assertJSON(t, *patch, string(read.Match.Form))

	if notify == nil || notify.AgentID != "agent-1" || notify.AgentName != "lead" ||
		notify.UserNotice == nil || !*notify.UserNotice {
		t.Fatalf("Unexpected notification target or settings: %#v", notify)
	}
	disabled := false
	notifyPatch := triggerextensions.NotifyPatch{UserNotice: &disabled}
	encoded, err := json.Marshal(notifyPatch)
	if err != nil {
		t.Fatal(err)
	}
	assertJSON(t, encoded, `{"userNotice":false}`)
	notifyPatch.AgentID = new(string)
	notifyPatch.OnOutcomes = &[]string{}
	encoded, err = json.Marshal(notifyPatch)
	if err != nil {
		t.Fatal(err)
	}
	assertJSON(t, encoded, `{"userNotice":false,"onOutcomes":[],"agentId":""}`)
}

func TestSettingsReadbackRejectsUnknownFields(t *testing.T) {
	for _, invalid := range []string{
		`{"subject":{"mode":"reuse","scope":"custom"}}`,
		`{"notify":{"target":"future-routing-policy"}}`,
	} {
		if _, _, err := triggerextensions.DecodeSettings(json.RawMessage(invalid)); err == nil {
			t.Errorf("Accepted unknown subject or notify fields: %s", invalid)
		}
	}
}

func TestUnsupportedPresetFormFailsClosed(t *testing.T) {
	for _, form := range []string{
		`{"preset":"github.command","version":2,"fields":{}}`,
		`{"preset":"github.command","version":1,"extra":true,"fields":{}}`,
		`{"preset":"github.command","version":1,"fields":[]}`,
	} {
		if _, err := triggerextensions.DecodePresetForm(json.RawMessage(form)); err == nil {
			t.Errorf("Accepted unsupported form %s", form)
		}
	}
}

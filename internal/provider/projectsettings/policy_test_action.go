package projectsettings

import (
	"context"
	"fmt"
	"net/http"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/action"
	"github.com/hashicorp/terraform-plugin-framework/action/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type policyTestAction struct{ connection }

// NewProjectMessagePolicyTestAction runs a content-free test of an observed CEL policy.
func NewProjectMessagePolicyTestAction() action.Action { return &policyTestAction{} }

func (*policyTestAction) Metadata(_ context.Context, req action.MetadataRequest, resp *action.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_project_message_policy_test"
}

func (*policyTestAction) Schema(_ context.Context, _ action.SchemaRequest, resp *action.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Explicitly rehearses a saved CEL policy's observed definition against synthetic message facts and an empty body. Does not send a message, write a decision, run System One or change state. Uses the manage_message_policies permission.",
		Attributes: map[string]schema.Attribute{
			"project_id":  schema.StringAttribute{Required: true, Description: "Canonical project UUID."},
			"policy_id":   schema.StringAttribute{Required: true, Description: "Canonical policy UUID."},
			"surface":     schema.StringAttribute{Required: true, Description: "The baseline-covered surface to test."},
			"has_choices": schema.BoolAttribute{Optional: true},
			"urgent":      schema.BoolAttribute{Optional: true},
		},
	}
}

func (a *policyTestAction) Configure(_ context.Context, req action.ConfigureRequest, resp *action.ConfigureResponse) {
	a.configure(req.ProviderData, &resp.Diagnostics)
}

func (a *policyTestAction) Invoke(ctx context.Context, req action.InvokeRequest, resp *action.InvokeResponse) {
	var config struct {
		ProjectID string     `tfsdk:"project_id"`
		PolicyID  string     `tfsdk:"policy_id"`
		Surface   string     `tfsdk:"surface"`
		Choices   types.Bool `tfsdk:"has_choices"`
		Urgent    types.Bool `tfsdk:"urgent"`
	}
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() || !validProject(config.ProjectID, &resp.Diagnostics) {
		return
	}
	if !isUUID(config.PolicyID) || !validSurface(config.Surface) || config.Choices.IsUnknown() || config.Urgent.IsUnknown() {
		resp.Diagnostics.AddError("Invalid message policy test", "Use a canonical policy UUID, a baseline-covered surface and known sample flags.")
		return
	}
	policy, err := a.policy(ctx, config.ProjectID, config.PolicyID)
	if err != nil {
		resp.Diagnostics.AddError("Cannot verify policy for synthetic test", err.Error())
		return
	}
	// Use a checked inline snapshot, not /{id}/test. A concurrent update
	// cannot substitute a System One judgment between the GET and the POST.
	inline := policy.fields()
	delete(inline, "description")
	delete(inline, "enabled")
	body := map[string]any{
		"policy": inline,
		"sample": map[string]any{"surface": config.Surface, "has_choices": config.Choices.ValueBool(), "urgent": config.Urgent.ValueBool(), "body": ""},
	}
	var result struct {
		Mode         string `json:"mode"`
		Surface      string `json:"surface"`
		ScopeMatched *bool  `json:"scope_matched"`
		Class        string `json:"class"`
		Outcome      string `json:"outcome"`
		Action       string `json:"action"`
	}
	err = a.request(ctx, hub.Request{Method: http.MethodPost, Segments: policyRoute(config.ProjectID, "test"), Body: body}, http.StatusOK, &result)
	if err != nil {
		resp.Diagnostics.AddError("Cannot complete synthetic policy test", err.Error())
		return
	}
	if result.Mode != policy.Mode || result.Surface != config.Surface || result.ScopeMatched == nil ||
		!validClass(result.Class) || !validOutcome(result.Outcome) || !validDecisionAction(result.Action) {
		resp.Diagnostics.AddError("Incomplete synthetic policy test result", "The Hub did not confirm the requested synthetic evaluation.")
		return
	}
	if resp.SendProgress != nil {
		resp.SendProgress(action.InvokeProgressEvent{Message: fmt.Sprintf("Tested policy revision %d: scope_matched=%t, class=%s, outcome=%s, action=%s.",
			policy.Revision, *result.ScopeMatched, result.Class, result.Outcome, result.Action)})
	}
}

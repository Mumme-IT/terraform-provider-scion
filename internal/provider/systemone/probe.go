package systemone

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/action"
	"github.com/hashicorp/terraform-plugin-framework/action/schema"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var (
	_ action.ActionWithConfigure      = (*probeAction)(nil)
	_ action.ActionWithValidateConfig = (*probeAction)(nil)
)

type probeAction struct{ connection }

// NewProbeAction explicitly probes a named System One instance.
func NewProbeAction() action.Action { return &probeAction{} }

func (*probeAction) Metadata(_ context.Context, req action.MetadataRequest, resp *action.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_system_one_probe"
}

func (*probeAction) Schema(_ context.Context, _ action.SchemaRequest, resp *action.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Explicitly probes a System One instance. The Hub can contact the external provider and incur charges. Use synthetic, non-secret inputs. Requires the hub.system_one experiment. " + adminAccess,
		Attributes: map[string]schema.Attribute{
			"name":       schema.StringAttribute{Required: true},
			"project_id": schema.StringAttribute{Optional: true, Description: "Project UUID for resolving project-scoped credentials."},
			"confirm":    schema.BoolAttribute{Required: true, Description: "Set to true to allow the Hub to contact the external provider."},
			"models":     schema.BoolAttribute{Optional: true, Description: "List available models instead of supplying a test specification."},
			"spec_json":  schema.StringAttribute{Optional: true, Description: "Synthetic inline specification or rule envelope as a JSON object. Do not include secrets."},
			"probe_text": schema.StringAttribute{Optional: true, Description: "Synthetic text to test. Do not include production input or secrets."},
			"kind":       schema.StringAttribute{Optional: true},
			"rule_id":    schema.StringAttribute{Optional: true},
			"params":     schema.MapAttribute{Optional: true, ElementType: types.StringType, Description: "Synthetic parameters. Do not include secrets."},
		},
	}
}

type probeConfig struct {
	Name      types.String `tfsdk:"name"`
	ProjectID types.String `tfsdk:"project_id"`
	Confirm   types.Bool   `tfsdk:"confirm"`
	Models    types.Bool   `tfsdk:"models"`
	Spec      types.String `tfsdk:"spec_json"`
	Text      types.String `tfsdk:"probe_text"`
	Kind      types.String `tfsdk:"kind"`
	RuleID    types.String `tfsdk:"rule_id"`
	Params    types.Map    `tfsdk:"params"`
}

type probeRequest struct {
	Models  bool              `json:"models,omitempty"`
	Project string            `json:"project,omitempty"`
	Kind    string            `json:"kind,omitempty"`
	RuleID  string            `json:"ruleId,omitempty"`
	Params  map[string]string `json:"params,omitempty"`
	Spec    json.RawMessage   `json:"spec,omitempty"`
	Text    *string           `json:"probeText,omitempty"`
}

func (a *probeAction) Configure(_ context.Context, req action.ConfigureRequest, resp *action.ConfigureResponse) {
	a.configure(req.ProviderData, &resp.Diagnostics)
}

func (*probeAction) ValidateConfig(ctx context.Context, req action.ValidateConfigRequest, resp *action.ValidateConfigResponse) {
	var config probeConfig
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if !resp.Diagnostics.HasError() && !config.hasUnknowns() {
		if _, err := config.request(ctx); err != nil {
			resp.Diagnostics.AddError("Invalid System One probe configuration", err.Error())
		}
	}
}

func (c probeConfig) hasUnknowns() bool {
	for _, value := range []attr.Value{c.Name, c.ProjectID, c.Confirm, c.Models, c.Spec, c.Text, c.Kind, c.RuleID, c.Params} {
		if value.IsUnknown() {
			return true
		}
	}
	for _, value := range c.Params.Elements() {
		if value.IsUnknown() {
			return true
		}
	}
	return false
}

func (c probeConfig) request(ctx context.Context) (probeRequest, error) {
	if c.hasUnknowns() || !c.Confirm.ValueBool() || !validName(c.Name.ValueString()) ||
		(!c.ProjectID.IsNull() && !uuidPattern.MatchString(c.ProjectID.ValueString())) {
		return probeRequest{}, errors.New("set confirm to true and specify an exact instance name and, if needed, a canonical project UUID")
	}
	body := probeRequest{
		Models: c.Models.ValueBool(), Project: c.ProjectID.ValueString(),
		Kind: c.Kind.ValueString(), RuleID: c.RuleID.ValueString(),
	}
	if body.Models {
		if !c.Spec.IsNull() || !c.Text.IsNull() || !c.Kind.IsNull() || !c.RuleID.IsNull() || !c.Params.IsNull() {
			return probeRequest{}, errors.New("models cannot be combined with spec_json, probe_text, kind, rule_id, or params")
		}
		return body, nil
	}
	if c.Text.IsNull() || !validLabel(body.Kind) || !validLabel(body.RuleID) {
		return probeRequest{}, errors.New("spec probes require synthetic probe_text and valid optional kind and rule_id")
	}
	specJSON := []byte(c.Spec.ValueString())
	var specObject map[string]json.RawMessage
	if err := json.Unmarshal(specJSON, &specObject); err != nil || len(specObject) == 0 {
		return probeRequest{}, errors.New("spec_json must be a non-empty JSON object")
	}
	if diags := c.Params.ElementsAs(ctx, &body.Params, false); diags.HasError() {
		return probeRequest{}, errors.New("params must contain strings")
	}
	for key, value := range c.Params.Elements() {
		if key == "" || value.IsNull() {
			return probeRequest{}, errors.New("params must have non-empty names and non-null string values")
		}
	}
	text := c.Text.ValueString()
	body.Spec, body.Text = specJSON, &text
	encoded, err := json.Marshal(body)
	if err != nil || len(encoded) > 256*1024 {
		return probeRequest{}, errors.New("the probe request exceeds the Hub's 256 KiB body limit")
	}
	return body, nil
}

func (a *probeAction) Invoke(ctx context.Context, req action.InvokeRequest, resp *action.InvokeResponse) {
	var config probeConfig
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	body, err := config.request(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Invalid System One probe configuration", err.Error())
		return
	}
	// The probe returns the invocation result synchronously. The baseline
	// has no result ID or read API for a later verification request.
	var result struct {
		Class      string    `json:"class"`
		Decision   *struct{} `json:"decision"`
		Evaluation *struct{} `json:"evaluation"`
		Error      *struct{} `json:"error"`
	}
	reply, err := a.request(ctx, hub.Request{
		Method: http.MethodPost, Segments: instanceRoute(config.Name.ValueString(), "probe"), Body: body,
	}, &result, http.StatusOK)
	reference := ""
	if reply.RequestID != "" {
		reference = " Hub request ID: " + reply.RequestID + "."
	}
	switch {
	case err != nil && !uncertain(reply):
		resp.Diagnostics.AddError("System One probe rejected", err.Error())
	case err != nil:
		resp.Diagnostics.AddError("System One probe outcome unconfirmed", err.Error()+". The Hub has no probe-result read API. Check Hub logs before trying again.")
	case result.Error != nil:
		resp.Diagnostics.AddError("System One probe outcome unconfirmed", "The Hub returned an error in the probe response."+reference)
	case result.Class == "failed" || result.Class == "uncertain":
		resp.Diagnostics.AddError("System One probe did not succeed", fmt.Sprintf("The Hub reported class %q.%s", result.Class, reference))
	case result.Class != "success" || !body.Models && (result.Evaluation == nil || result.Decision == nil):
		resp.Diagnostics.AddError("System One probe outcome unconfirmed", "The Hub returned an incomplete probe result."+reference)
	case resp.SendProgress != nil:
		resp.SendProgress(action.InvokeProgressEvent{Message: "System One probe succeeded." + reference})
	}
}

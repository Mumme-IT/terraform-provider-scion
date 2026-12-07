package githubrouting

import (
	"context"
	"errors"
	"net/http"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/githubproject"
	"github.com/hashicorp/terraform-plugin-framework/action"
	"github.com/hashicorp/terraform-plugin-framework/action/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// NewProjectTriggerSettingsSetAction changes both shared reply settings on explicit invocation.
func NewProjectTriggerSettingsSetAction() action.Action { return &settingsSet{} }

type settingsSet struct{ client *hub.Client }

var _ action.ActionWithConfigure = (*settingsSet)(nil)

type settingsConfig struct {
	projectInput
	Reply types.Bool   `tfsdk:"unmatched_command_reply"`
	Text  types.String `tfsdk:"unmatched_command_text"`
}

func (*settingsSet) Metadata(_ context.Context, req action.MetadataRequest, resp *action.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_project_github_trigger_settings_set"
}

func (*settingsSet) Schema(_ context.Context, _ action.SchemaRequest, resp *action.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Sets both shared GitHub trigger reply settings on explicit invocation and verifies them with a separate read. The Hub has no conditional update. Coordinate with other writers.",
		Attributes: map[string]schema.Attribute{
			"project_id":              schema.StringAttribute{Required: true, Description: projectDescription, Validators: []validator.String{stringCheck{projectDescription, projectUUID.MatchString}}},
			"installation_id":         schema.Int64Attribute{Required: true, Description: installationHelp, Validators: []validator.Int64{positiveInstallation{}}},
			"repository":              schema.StringAttribute{Required: true, Description: repoDescription, Validators: []validator.String{stringCheck{repoDescription, validRepo}}},
			"unmatched_command_reply": schema.BoolAttribute{Required: true, Description: "Whether to reply to unmatched commands."},
			"unmatched_command_text":  schema.StringAttribute{Required: true, Description: textDescription, Validators: []validator.String{stringCheck{textDescription, validReplyText}}},
		},
	}
}

func (a *settingsSet) Configure(_ context.Context, req action.ConfigureRequest, resp *action.ConfigureResponse) {
	a.client = configureClient(req.ProviderData, &resp.Diagnostics)
}

func (a *settingsSet) Invoke(ctx context.Context, req action.InvokeRequest, resp *action.InvokeResponse) {
	var config settingsConfig
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	scope, err := config.projectInput.scope()
	if err != nil {
		resp.Diagnostics.AddError("Invalid project GitHub scope", err.Error())
		return
	}
	if config.Reply.IsNull() || config.Reply.IsUnknown() || config.Text.IsNull() || config.Text.IsUnknown() || !validReplyText(config.Text.ValueString()) {
		resp.Diagnostics.AddError("Invalid GitHub trigger reply settings", "Both settings must be known. "+textDescription)
		return
	}
	want := settingsValues{Reply: config.Reply.ValueBool(), Text: config.Text.ValueString()}
	defer githubproject.LockProjectWrites(scope.project)()
	before, err := scope.readSettings(ctx, a.client)
	if err != nil {
		resp.Diagnostics.AddError("Cannot verify project GitHub trigger settings", err.Error()+". No write was sent.")
		return
	}
	if before.values() == want {
		if resp.SendProgress != nil {
			resp.SendProgress(action.InvokeProgressEvent{Message: "The project already has both requested GitHub trigger settings."})
		}
		return
	}
	ack, writeErr := scope.settingsRequest(ctx, a.client, http.MethodPut, &want)
	if writeErr == nil && ack.values() != want {
		writeErr = errors.New("the write response did not confirm both requested settings")
	}

	current, readErr := scope.readSettings(ctx, a.client)
	if readErr == nil && current.values() != want {
		readErr = errors.New("the subsequent read did not confirm both requested settings")
	}
	if err := errors.Join(writeErr, readErr); err != nil {
		resp.Diagnostics.AddError("Cannot verify GitHub trigger settings change", err.Error()+". Review the current project settings before invoking the action again.")
		return
	}
	if resp.SendProgress != nil {
		resp.SendProgress(action.InvokeProgressEvent{Message: "Both project GitHub trigger settings were saved and verified."})
	}
}

package projectsettings

import (
	"context"
	"errors"
	"math"
	"net/http"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/action"
	aschema "github.com/hashicorp/terraform-plugin-framework/action/schema"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var projectIDPath = path.Root("project_id")

func actionTarget(ctx context.Context, req action.InvokeRequest, resp *action.InvokeResponse) (string, int64, bool) {
	var project types.String
	var revision types.Int64
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, projectIDPath, &project)...)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("expected_revision"), &revision)...)
	if resp.Diagnostics.HasError() || !validProject(project.ValueString(), &resp.Diagnostics) {
		return "", 0, false
	}
	if revision.IsNull() || revision.IsUnknown() || revision.ValueInt64() < 0 || revision.ValueInt64() == math.MaxInt64 {
		resp.Diagnostics.AddError("Invalid expected revision", "Supply the revision observed before deciding to change the setting.")
		return "", 0, false
	}
	return project.ValueString(), revision.ValueInt64(), true
}

func settingArgument(ctx context.Context, req action.InvokeRequest, resp *action.InvokeResponse, name string, boolean bool) (any, error) {
	if boolean {
		var value types.Bool
		resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root(name), &value)...)
		if value.IsUnknown() {
			return nil, errors.New("the value must be known before invocation")
		}
		if value.IsNull() {
			return nil, nil
		}
		return value.ValueBool(), nil
	}
	var value types.Int64
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root(name), &value)...)
	if value.IsUnknown() {
		return nil, errors.New("the value must be known before invocation")
	}
	if value.IsNull() {
		return nil, nil
	}
	return value.ValueInt64(), nil
}

type messagingPolicyDataSource struct{ connection }

// NewProjectMessagingPolicyDataSource reads the project's cross-project inbound policy.
func NewProjectMessagingPolicyDataSource() datasource.DataSource { return &messagingPolicyDataSource{} }

type messagingPolicyResponse struct {
	Configured string `json:"crossProjectInbound"`
	Effective  string `json:"effectiveCrossProjectInbound"`
	HubEnabled *bool  `json:"hubCrossProjectEnabled"`
	Revision   *int64 `json:"revision"`
	Capability *struct {
		Kinds []string `json:"crossProjectConversationKinds"`
	} `json:"capabilities"`
}

func (c connection) messagingPolicy(ctx context.Context, project string) (messagingPolicyResponse, error) {
	var policy messagingPolicyResponse
	if err := c.get(ctx, projectRoute(project, "messaging-policy"), &policy); err != nil {
		return policy, err
	}
	if !policy.valid() {
		return policy, errors.New("the Hub did not return the baseline policy and capability fields")
	}
	return policy, nil
}

func validInbound(value string) bool { return value == "none" || value == "members" || value == "any" }

func (p messagingPolicyResponse) valid() bool {
	if !validInbound(p.Configured) || p.HubEnabled == nil || p.Revision == nil || *p.Revision < 0 ||
		p.Capability == nil || len(p.Capability.Kinds) != 1 || p.Capability.Kinds[0] != "direct" {
		return false
	}
	if *p.HubEnabled {
		return p.Effective == p.Configured
	}
	return p.Effective == "none"
}

func (*messagingPolicyDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_project_messaging_policy"
}

func (*messagingPolicyDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Reads the configured and effective cross-project messaging policy. This is separate from individual message admission policies.",
		Attributes: map[string]schema.Attribute{
			"project_id":                      schema.StringAttribute{Required: true, Description: "Canonical project UUID."},
			"cross_project_inbound":           schema.StringAttribute{Computed: true},
			"effective_cross_project_inbound": schema.StringAttribute{Computed: true},
			"hub_cross_project_enabled":       schema.BoolAttribute{Computed: true},
			"cross_project_conversation_kinds": schema.SetAttribute{
				Computed: true, ElementType: types.StringType,
			},
			"revision": schema.Int64Attribute{Computed: true},
		},
	}
}

func (d *messagingPolicyDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.configure(req.ProviderData, &resp.Diagnostics)
}

func (d *messagingPolicyDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var state struct {
		ProjectID  types.String `tfsdk:"project_id"`
		Configured string       `tfsdk:"cross_project_inbound"`
		Effective  string       `tfsdk:"effective_cross_project_inbound"`
		HubEnabled bool         `tfsdk:"hub_cross_project_enabled"`
		Kinds      []string     `tfsdk:"cross_project_conversation_kinds"`
		Revision   int64        `tfsdk:"revision"`
	}
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, projectIDPath, &state.ProjectID)...)
	if resp.Diagnostics.HasError() || !validProject(state.ProjectID.ValueString(), &resp.Diagnostics) {
		return
	}
	policy, err := d.messagingPolicy(ctx, state.ProjectID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Cannot read project messaging policy", err.Error())
		return
	}
	state.Configured, state.Effective, state.HubEnabled = policy.Configured, policy.Effective, *policy.HubEnabled
	state.Kinds, state.Revision = policy.Capability.Kinds, *policy.Revision
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

type messagingPolicySetAction struct{ connection }

// NewProjectMessagingPolicySetAction explicitly replaces the cross-project inbound setting.
func NewProjectMessagingPolicySetAction() action.Action { return &messagingPolicySetAction{} }

func (*messagingPolicySetAction) Metadata(_ context.Context, req action.MetadataRequest, resp *action.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_project_messaging_policy_set"
}

func (*messagingPolicySetAction) Schema(_ context.Context, _ action.SchemaRequest, resp *action.SchemaResponse) {
	resp.Schema = aschema.Schema{
		Description: "Sets the entire cross-project inbound setting when explicitly invoked. Requires an admitted direct project owner or Hub administrator with project.set_messaging_policy. Does not change individual message policies or the Hub switch.",
		Attributes: map[string]aschema.Attribute{
			"project_id":            aschema.StringAttribute{Required: true, Description: "Canonical project UUID."},
			"expected_revision":     aschema.Int64Attribute{Required: true, Description: "Revision observed before deciding to change the setting."},
			"cross_project_inbound": aschema.StringAttribute{Required: true, Description: "One of none, members, or any."},
			"owns_policy":           aschema.BoolAttribute{Required: true, Description: "Explicitly acknowledge exclusive ownership of this project setting."},
		},
	}
}

func (a *messagingPolicySetAction) Configure(_ context.Context, req action.ConfigureRequest, resp *action.ConfigureResponse) {
	a.configure(req.ProviderData, &resp.Diagnostics)
}

func (a *messagingPolicySetAction) Invoke(ctx context.Context, req action.InvokeRequest, resp *action.InvokeResponse) {
	id, revision, ok := actionTarget(ctx, req, resp)
	if !ok {
		return
	}
	var inbound types.String
	var owns types.Bool
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("cross_project_inbound"), &inbound)...)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("owns_policy"), &owns)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if !owns.ValueBool() || !validInbound(inbound.ValueString()) {
		resp.Diagnostics.AddError("Invalid messaging policy update", "Set owns_policy to true and specify none, members, or any.")
		return
	}
	current, err := a.messagingPolicy(ctx, id)
	if err != nil {
		resp.Diagnostics.AddError("Cannot verify project messaging policy before update", err.Error())
		return
	}
	if *current.Revision != revision {
		resp.Diagnostics.AddError("Project messaging policy revision changed", "Read the policy and confirm the new revision before invoking again.")
		return
	}
	body := struct {
		Inbound  string `json:"crossProjectInbound"`
		Revision int64  `json:"expectedRevision"`
	}{inbound.ValueString(), revision}
	var updated messagingPolicyResponse
	err = a.request(ctx, hub.Request{Method: http.MethodPut, Segments: projectRoute(id, "messaging-policy"), Body: body}, http.StatusOK, &updated)
	if err != nil {
		resp.Diagnostics.AddError("Cannot confirm project messaging policy update", err.Error()+" Read the policy before invoking again.")
		return
	}
	if !updated.valid() || *updated.Revision != revision+1 || updated.Configured != body.Inbound {
		resp.Diagnostics.AddError("Project messaging policy update not confirmed", "Read the policy before invoking again.")
	}
}

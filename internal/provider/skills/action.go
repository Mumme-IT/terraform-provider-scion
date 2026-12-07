package skills

import (
	"context"

	"github.com/Mumme-IT/scion-terraform-provider/internal/signedupload"
	"github.com/hashicorp/terraform-plugin-framework/action"
	"github.com/hashicorp/terraform-plugin-framework/action/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type publishAction struct{ client hubClient }

// NewSkillVersionPublish creates the explicit skill version publication action.
func NewSkillVersionPublish() action.Action { return &publishAction{} }

func (*publishAction) Metadata(_ context.Context, req action.MetadataRequest, resp *action.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_skill_version_publish"
}

func (*publishAction) Schema(_ context.Context, _ action.SchemaRequest, resp *action.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Publishes one new revision for an owned skill and verifies its published manifest. Use one writer per skill revision. An existing version or draft is never resumed.",
		Attributes: map[string]schema.Attribute{
			"skill_id": schema.StringAttribute{Required: true, Description: "Skill UUID."},
			"version":  schema.StringAttribute{Required: true, Description: "New semantic version."},
			"confirm":  schema.BoolAttribute{Required: true, Description: "Set true to allow publication."},
			"files": schema.ListNestedAttribute{Required: true,
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"path":   schema.StringAttribute{Required: true, Description: "Relative manifest path. Include SKILL.md at the root."},
					"source": schema.StringAttribute{Required: true, Description: "Local file path on the Terraform runner."},
					"sha256": schema.StringAttribute{Required: true, Description: "Expected file digest as sha256: followed by lowercase hex."},
					"mode":   schema.StringAttribute{Optional: true, Description: "0644 (default) or 0755."},
				}},
			},
		},
	}
}

func (a *publishAction) Configure(_ context.Context, req action.ConfigureRequest, resp *action.ConfigureResponse) {
	a.client = configureClient(req.ProviderData, &resp.Diagnostics)
}

func (a *publishAction) Invoke(ctx context.Context, req action.InvokeRequest, resp *action.InvokeResponse) {
	var config struct {
		SkillID types.String `tfsdk:"skill_id"`
		Version types.String `tfsdk:"version"`
		Confirm types.Bool   `tfsdk:"confirm"`
		Files   types.List   `tfsdk:"files"`
	}
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if !config.Confirm.ValueBool() {
		resp.Diagnostics.AddError("Scion skill publication requires confirmation", "Set confirm = true to allow publication.")
		return
	}
	var files []struct {
		Path   types.String `tfsdk:"path"`
		Source types.String `tfsdk:"source"`
		SHA256 types.String `tfsdk:"sha256"`
		Mode   types.String `tfsdk:"mode"`
	}
	resp.Diagnostics.Append(config.Files.ElementsAs(ctx, &files, false)...)
	if resp.Diagnostics.HasError() {
		return
	}
	input := make([]publishFileInput, 0, len(files))
	for _, file := range files {
		input = append(input, publishFileInput{file.Path.ValueString(), file.Source.ValueString(), file.SHA256.ValueString(), file.Mode.ValueString()})
	}
	if err := publishRevision(ctx, a.client, signedupload.NewClient(nil), config.SkillID.ValueString(), config.Version.ValueString(), input); err != nil {
		report(&resp.Diagnostics, "skill publication", err)
		return
	}
	if resp.SendProgress != nil {
		resp.SendProgress(action.InvokeProgressEvent{Message: "Scion confirmed the published skill version and its manifest."})
	}
}

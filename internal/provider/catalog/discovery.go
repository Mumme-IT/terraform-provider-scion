package catalog

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// NewCatalogDiscoveryDataSource returns the non-publishing catalog preview.
func NewCatalogDiscoveryDataSource() datasource.DataSource {
	return &discoveryDataSource{}
}

type discoveryDataSource struct {
	client *hub.Client
}

var (
	_ datasource.DataSourceWithConfigure      = (*discoveryDataSource)(nil)
	_ datasource.DataSourceWithValidateConfig = (*discoveryDataSource)(nil)
)

type discoveryModel struct {
	scopeFields
	Kind          types.String `tfsdk:"kind"`
	SourceURL     types.String `tfsdk:"source_url"`
	WorkspacePath types.String `tfsdk:"workspace_path"`
	Resources     types.List   `tfsdk:"resources"`
	Skipped       types.List   `tfsdk:"skipped"`
	ResourceCount types.Int64  `tfsdk:"resource_count"`
}

type remoteDiscovery struct {
	Kind      catalogKind `json:"kind"`
	Scope     string      `json:"scope"`
	ScopeID   string      `json:"scopeId,omitempty"`
	SourceURL string      `json:"sourceUrl"`
}

type workspaceDiscovery struct {
	WorkspacePath string `json:"workspacePath"`
}

func (*discoveryDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_catalog_discovery"
}

func (d *discoveryDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.client = configuredClient(req.ProviderData, &resp.Diagnostics)
}

func (*discoveryDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	attrs := scopeAttributes()
	attrs["kind"] = schema.StringAttribute{Required: true, Description: "Catalog kind: template or harness-config."}
	attrs["source_url"] = schema.StringAttribute{
		Optional: true, Description: "Absolute HTTPS or gs source URL without credentials, query, or fragment.",
	}
	attrs["workspace_path"] = schema.StringAttribute{Optional: true, Description: "Path in the selected project's workspace."}
	attrs["resources"] = schema.ListAttribute{Computed: true, ElementType: types.StringType, Description: "Names discovered at the source."}
	attrs["skipped"] = schema.ListAttribute{Computed: true, ElementType: types.StringType, Description: "Names the Hub skipped."}
	attrs["resource_count"] = schema.Int64Attribute{Computed: true, Description: "Number of resources discovered."}
	resp.Schema = schema.Schema{
		Description: "Previews names at a remote source or project workspace without importing them. " +
			"Hub storage and permission to create the requested kind in the scope are required.",
		Attributes: attrs,
	}
}

func (*discoveryDataSource) ValidateConfig(ctx context.Context, req datasource.ValidateConfigRequest, resp *datasource.ValidateConfigResponse) {
	var model discoveryModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &model)...)
	if !resp.Diagnostics.HasError() {
		model.validate(&resp.Diagnostics)
	}
}

func (model discoveryModel) validate(diags *diag.Diagnostics) {
	validateScope(model.scopeFields, diags)
	kind := catalogKind(model.Kind.ValueString())
	if !model.Kind.IsUnknown() && kind != templateKind && kind != harnessConfigKind {
		diags.AddAttributeError(path.Root("kind"), "Invalid Catalog Kind", "Use template or harness-config.")
	}
	if model.SourceURL.IsUnknown() || model.WorkspacePath.IsUnknown() {
		return
	}
	if model.SourceURL.IsNull() == model.WorkspacePath.IsNull() {
		diags.AddError("Invalid Catalog Discovery Source", "Specify exactly one of source_url and workspace_path.")
		return
	}
	if !model.SourceURL.IsNull() {
		raw := model.SourceURL.ValueString()
		source, err := url.Parse(raw)
		if err != nil || (source.Scheme != "https" && source.Scheme != "gs") ||
			source.Hostname() == "" || source.User != nil || source.ForceQuery || source.RawQuery != "" ||
			strings.Contains(raw, "#") || strings.TrimSpace(raw) != raw {
			diags.AddAttributeError(path.Root("source_url"), "Invalid Catalog Source URL",
				"Use an absolute HTTPS or gs URL without credentials, query, or fragment.")
		}
		return
	}
	workspace := model.WorkspacePath.ValueString()
	if strings.TrimSpace(workspace) == "" || strings.ContainsAny(workspace, "\\\x00") || slices.Contains(strings.Split(workspace, "/"), "..") {
		diags.AddAttributeError(path.Root("workspace_path"), "Invalid Catalog Workspace Path", "Use a path within the project workspace.")
	}
	if !model.Scope.IsUnknown() && model.Scope.ValueString() != "project" {
		diags.AddAttributeError(path.Root("workspace_path"), "Invalid Discovery Scope", "Workspace discovery requires project scope.")
	}
}

func (d *discoveryDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var model discoveryModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &model)...)
	if resp.Diagnostics.HasError() {
		return
	}
	model.validate(&resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	scope, kind := model.catalogScope(), catalogKind(model.Kind.ValueString())
	if err := verifyScope(ctx, d.client, scope, false); err != nil {
		catalogError(&resp.Diagnostics, "Verify scope for discovery of", kind, scope, err)
		return
	}
	// Both routes use POST to receive inputs, but neither publishes catalog
	// objects. Never substitute the /resources/import or clone routes.
	input := hub.Request{
		Method:   http.MethodPost,
		Segments: []string{"resources", "discover"},
		Body:     remoteDiscovery{kind, scope.kind, scope.id, model.SourceURL.ValueString()},
	}
	if !model.WorkspacePath.IsNull() {
		input.Segments = []string{"projects", scope.id, "discover-" + kind.collection()}
		input.Body = workspaceDiscovery{model.WorkspacePath.ValueString()}
	}
	var result struct {
		Resources []string `json:"resources"`
		Skipped   []string `json:"skipped"`
		Count     *int64   `json:"count"`
	}
	err := request(ctx, d.client, input, &result, http.StatusOK)
	if err == nil && (result.Resources == nil || result.Count == nil || *result.Count != int64(len(result.Resources))) {
		err = errors.New("Hub returned an incomplete discovery result")
	}
	if err != nil {
		catalogError(&resp.Diagnostics, "Discover", kind, scope, err)
		return
	}
	slices.Sort(result.Resources)
	slices.Sort(result.Skipped)
	resources, diags := stringList(ctx, result.Resources)
	resp.Diagnostics.Append(diags...)
	skipped, diags := stringList(ctx, result.Skipped)
	resp.Diagnostics.Append(diags...)
	model.Resources, model.Skipped, model.ResourceCount = resources, skipped, types.Int64Value(*result.Count)
	if !resp.Diagnostics.HasError() {
		resp.Diagnostics.Append(resp.State.Set(ctx, model)...)
	}
}

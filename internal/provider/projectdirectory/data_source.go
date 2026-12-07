// Package projectdirectory reads Scion shared directory declarations.
package projectdirectory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var (
	canonicalUUID = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
	directoryName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)
)

// NewProjectSharedDirectoriesDataSource returns the read-only project directory inventory.
func NewProjectSharedDirectoriesDataSource() datasource.DataSource {
	return &projectSharedDirectoriesDataSource{}
}

type projectSharedDirectoriesDataSource struct {
	client *hub.Client
}

var _ datasource.DataSourceWithConfigure = (*projectSharedDirectoriesDataSource)(nil)

type directoryState struct {
	ProjectID         types.String      `tfsdk:"project_id"`
	Name              types.String      `tfsdk:"name"`
	SharedDirectories []sharedDirectory `tfsdk:"shared_directories"`
}

// The list contains declarations plus the response-only container mount target.
type sharedDirectory struct {
	Name        string `json:"name" tfsdk:"name"`
	ReadOnly    bool   `json:"read_only" tfsdk:"read_only"`
	InWorkspace bool   `json:"in_workspace" tfsdk:"in_workspace"`
	Target      string `json:"target" tfsdk:"target"`
}

func (*projectSharedDirectoriesDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_project_shared_directories"
}

func (*projectSharedDirectoriesDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Reads shared directory declarations from one Scion project. Does not read file or archive contents, inspect backing storage, or verify agent mounts.",
		Attributes: map[string]schema.Attribute{
			"project_id": schema.StringAttribute{Required: true, Description: "Canonical lowercase project UUID."},
			"name":       schema.StringAttribute{Optional: true, Description: "Exact directory name. If supplied, the directory must exist in the project."},
			"shared_directories": schema.ListNestedAttribute{
				Computed:    true,
				Description: "Directory metadata returned by the Hub, filtered by name when configured.",
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"name":         schema.StringAttribute{Computed: true},
					"read_only":    schema.BoolAttribute{Computed: true, Description: "Whether the declaration specifies a read-only agent mount."},
					"in_workspace": schema.BoolAttribute{Computed: true, Description: "Whether the declaration places the mount under the agent workspace."},
					"target":       schema.StringAttribute{Computed: true, Description: "Container mount target reported by the Hub."},
				}},
			},
		},
	}
}

func (d *projectSharedDirectoriesDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	client, ok := req.ProviderData.(*hub.Client)
	if !ok || client == nil {
		resp.Diagnostics.AddError("Unexpected Scion provider configuration", "This data source requires a configured Hub client.")
		return
	}
	d.client = client
}

func (d *projectSharedDirectoriesDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var state directoryState
	resp.Diagnostics.Append(req.Config.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	projectID, name := state.ProjectID.ValueString(), state.Name.ValueString()
	if !canonicalUUID.MatchString(projectID) {
		resp.Diagnostics.AddAttributeError(path.Root("project_id"), "Invalid project UUID", "Use a canonical lowercase project UUID.")
		return
	}
	if !state.Name.IsNull() && !directoryName.MatchString(name) {
		resp.Diagnostics.AddAttributeError(path.Root("name"), "Invalid shared directory name", "Use lowercase letters, digits, or interior hyphens.")
		return
	}
	if d.client == nil {
		resp.Diagnostics.AddError("Cannot read project shared directories", "Configure the Scion provider before contacting the Hub.")
		return
	}

	directories, err := d.list(ctx, projectID)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read project shared directories", fmt.Sprintf("Project %s: %s", projectID, err))
		return
	}
	if !state.Name.IsNull() {
		index := slices.IndexFunc(directories, func(directory sharedDirectory) bool {
			return directory.Name == name
		})
		if index < 0 {
			resp.Diagnostics.AddAttributeError(path.Root("name"), "Shared directory not found",
				fmt.Sprintf("No shared directory named %q was returned for project %s.", name, projectID))
			return
		}
		directories = directories[index : index+1]
	}
	state.SharedDirectories = directories
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (d *projectSharedDirectoriesDataSource) list(ctx context.Context, projectID string) ([]sharedDirectory, error) {
	var list struct {
		SharedDirs []sharedDirectory `json:"sharedDirs"`
		Error      json.RawMessage   `json:"error"`
		Warnings   []json.RawMessage `json:"warnings"`
		NextCursor json.RawMessage   `json:"nextCursor"`
		Partial    bool              `json:"partial"`
		Truncated  bool              `json:"truncated"`
	}
	response, err := d.client.Do(ctx, hub.Request{
		Method:   http.MethodGet,
		Segments: []string{"projects", projectID, "shared-dirs"},
	}, &list)
	if response.StatusCode >= 200 && response.StatusCode < 300 {
		if response.StatusCode != http.StatusOK {
			err = fmt.Errorf("unexpected Hub response: HTTP %d, expected 200", response.StatusCode)
		}
		if err != nil && response.RequestID != "" {
			err = fmt.Errorf("%w (request ID: %s)", err, response.RequestID)
		}
	}
	if err != nil {
		return nil, err
	}
	// The baseline loads the parent project before authorizing the list. It
	// returns all declarations in one response, with no row filter or cursor.
	if list.SharedDirs == nil || list.NextCursor != nil || list.Partial || list.Truncated || len(list.Warnings) != 0 ||
		(list.Error != nil && string(list.Error) != "null") {
		return nil, errors.New("Hub returned an incomplete shared directory list")
	}
	names := make(map[string]bool, len(list.SharedDirs))
	for _, directory := range list.SharedDirs {
		// Check the returned container target against the pinned layout. Do
		// not fill in missing targets or accept host storage paths as state.
		targetRoot := "/scion-volumes/"
		if directory.InWorkspace {
			targetRoot = "/workspace/.scion-volumes/"
		}
		if !directoryName.MatchString(directory.Name) || names[directory.Name] || directory.Target != targetRoot+directory.Name {
			return nil, errors.New("Hub returned an invalid or duplicate shared directory declaration")
		}
		names[directory.Name] = true
	}
	return list.SharedDirs, nil
}

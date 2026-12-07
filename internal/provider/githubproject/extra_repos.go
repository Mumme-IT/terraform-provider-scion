package githubproject

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const maxExtraRepos = 20

var repoName = regexp.MustCompile(`^[A-Za-z0-9-]+/[A-Za-z0-9._-]+$`)

// NewExtraReposResource returns the resource for a project's entire extra read-only repository set.
func NewExtraReposResource() resource.Resource { return &extraReposResource{} }

type extraReposResource struct{ scopedResource }

var (
	_ resource.ResourceWithConfigure   = (*extraReposResource)(nil)
	_ resource.ResourceWithImportState = (*extraReposResource)(nil)
)

type extraReposState struct {
	singleton
	Repos    types.Set    `tfsdk:"repos"`
	Version  types.String `tfsdk:"version"`
	Policy   types.String `tfsdk:"policy"`
	Max      types.Int64  `tfsdk:"max"`
	Statuses types.Map    `tfsdk:"statuses"`
}

func (*extraReposResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_project_github_extra_repos"
}

func (*extraReposResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = singletonSchema("Manages the entire nonempty set of extra read-only repositories for a project. " +
		"Import an existing set with the project UUID. Destroy clears the set without changing the primary repository or installation. " +
		"Requires the hub.github_extra_repos experiment and a policy that permits writes.")
	a := resp.Schema.Attributes
	a["repos"] = schema.SetAttribute{
		Required: true, ElementType: types.StringType, Validators: []validator.Set{repoSetValidator{}},
		Description: "One to twenty extra repositories in owner/name form. Names must be unique regardless of case.",
	}
	a["version"] = schema.StringAttribute{Computed: true, Description: "Hub version used as the expected_version for changes."}
	a["policy"] = schema.StringAttribute{Computed: true}
	a["max"] = schema.Int64Attribute{Computed: true}
	a["statuses"] = schema.MapAttribute{Computed: true, ElementType: types.StringType}
}

type repoSetValidator struct{}

func (repoSetValidator) Description(context.Context) string {
	return "Specify one to twenty extra repositories in owner/name form, without case-insensitive duplicates."
}

func (v repoSetValidator) MarkdownDescription(ctx context.Context) string { return v.Description(ctx) }

func (v repoSetValidator) ValidateSet(ctx context.Context, req validator.SetRequest, resp *validator.SetResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	entries := req.ConfigValue.Elements()
	if len(entries) == 0 || len(entries) > maxExtraRepos {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid extra repositories", v.Description(ctx))
		return
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		name := entry.(types.String)
		if !name.IsUnknown() {
			names = append(names, name.ValueString())
		}
	}
	if err := validateRepoNames(names); err != nil {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid extra repositories", err.Error())
	}
}

func validateRepoNames(names []string) error {
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		if !repoName.MatchString(name) {
			return errors.New("each extra repository must have the form owner/name")
		}
		key := strings.ToLower(name)
		if seen[key] {
			return errors.New("extra repository names must be unique regardless of case")
		}
		seen[key] = true
	}
	return nil
}

func validVersion(version string) bool {
	return version != "" && strings.TrimSpace(version) == version
}

func (v extraRepoView) validate() error {
	if !validVersion(v.Version) || v.Repos == nil || v.Max <= 0 ||
		(v.Policy != "project_admin" && v.Policy != "hub_admin" && v.Policy != "off") {
		return errors.New("the Hub did not return a known extra repositories policy, maximum, version and complete repo set")
	}
	names := make([]string, 0, len(v.Repos))
	for _, entry := range v.Repos {
		if entry.Status == "" {
			return errors.New("the Hub did not return a status for each extra repository")
		}
		names = append(names, entry.Repo)
	}
	return validateRepoNames(names)
}

func (r extraReposResource) read(ctx context.Context, project string, diagnostics *diag.Diagnostics) (extraRepoView, bool) {
	view, err := r.github(ctx, project)
	if err != nil {
		diagnostics.AddError("Cannot read extra repositories", err.Error())
		return extraRepoView{}, false
	}
	if view.ExtraRepos == nil {
		diagnostics.AddError("Extra repositories are unavailable", "The project GitHub response does not include extra_repos. Confirm the Hub supports and enables hub.github_extra_repos.")
		return extraRepoView{}, false
	}
	if err := view.ExtraRepos.validate(); err != nil {
		diagnostics.AddError("Cannot read extra repositories", err.Error())
		return extraRepoView{}, false
	}
	return *view.ExtraRepos, true
}

func (r extraReposResource) state(ctx context.Context, project string, v extraRepoView, diagnostics *diag.Diagnostics) extraReposState {
	names := make([]string, 0, len(v.Repos))
	statuses := make(map[string]string, len(v.Repos))
	for _, entry := range v.Repos {
		names = append(names, entry.Repo)
		statuses[entry.Repo] = entry.Status
	}
	repos, repoDiags := types.SetValueFrom(ctx, types.StringType, names)
	statusMap, statusDiags := types.MapValueFrom(ctx, types.StringType, statuses)
	diagnostics.Append(repoDiags...)
	diagnostics.Append(statusDiags...)
	return extraReposState{
		singleton: r.projectState(project), Repos: repos, Version: types.StringValue(v.Version),
		Policy: types.StringValue(v.Policy), Max: types.Int64Value(int64(v.Max)), Statuses: statusMap,
	}
}

func (r *extraReposResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan extraReposState
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if _, ok := r.initializeCreationScope(ctx, req.Plan, resp.Private, &resp.Diagnostics); !ok {
		return
	}
	current, ok := r.read(ctx, plan.ProjectID.ValueString(), &resp.Diagnostics)
	if !ok {
		return
	}
	if len(current.Repos) > 0 {
		resp.Diagnostics.AddError("Import required", "The project already has extra repositories. Import the set with the project UUID.")
		return
	}
	if current.Policy == "off" {
		resp.Diagnostics.AddError("Extra repositories policy is off", "The Hub policy does not permit changes to extra repositories.")
		return
	}
	if state, ok := r.put(ctx, plan, current.Version, &resp.Diagnostics); ok {
		resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
	}
}

func (r *extraReposResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var prior extraReposState
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if _, ok := r.verifyScope(ctx, req.Private, &resp.Diagnostics); !ok {
		return
	}
	project := prior.ProjectID.ValueString()
	current, ok := r.read(ctx, project, &resp.Diagnostics)
	if !ok {
		return
	}
	if len(current.Repos) == 0 {
		resp.State.RemoveResource(ctx)
		return
	}
	state := r.state(ctx, project, current, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *extraReposResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, prior extraReposState
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if _, ok := r.verifyScope(ctx, req.Private, &resp.Diagnostics); !ok {
		return
	}
	// Use the version Terraform planned against, never a new version fetched at apply.
	if state, ok := r.put(ctx, plan, prior.Version.ValueString(), &resp.Diagnostics); ok {
		resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
	}
}

func (r extraReposResource) put(ctx context.Context, plan extraReposState, version string, diagnostics *diag.Diagnostics) (extraReposState, bool) {
	if !validVersion(version) {
		diagnostics.AddError("Missing or invalid extra repositories version", "Refresh the project before planning another change.")
		return extraReposState{}, false
	}
	var names []string
	diagnostics.Append(plan.Repos.ElementsAs(ctx, &names, false)...)
	if diagnostics.HasError() {
		return extraReposState{}, false
	}
	if len(names) == 0 || len(names) > maxExtraRepos {
		diagnostics.AddAttributeError(path.Root("repos"), "Invalid extra repositories", repoSetValidator{}.Description(ctx))
		return extraReposState{}, false
	}
	if err := validateRepoNames(names); err != nil {
		diagnostics.AddAttributeError(path.Root("repos"), "Invalid extra repositories", err.Error())
		return extraReposState{}, false
	}
	slices.Sort(names)
	body := struct {
		Repos           []string `json:"repos"`
		ExpectedVersion string   `json:"expected_version"`
	}{Repos: names, ExpectedVersion: version}
	project := plan.ProjectID.ValueString()
	var result extraRepoView
	err := r.call(ctx, project, "github-extra-repos", http.MethodPut, nil, body, &result, http.StatusOK)
	if err == nil {
		err = result.validate()
	}
	if err != nil {
		diagnostics.AddError("Cannot save extra repositories", err.Error()+". Review the current set and create a new plan before retrying.")
		return extraReposState{}, false
	}
	state := r.state(ctx, project, result, diagnostics)
	if !plan.Repos.Equal(state.Repos) {
		diagnostics.AddError("Unexpected saved extra repositories", "The Hub response did not confirm the requested complete repository set.")
	}
	return state, !diagnostics.HasError()
}

func (r *extraReposResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var prior extraReposState
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if _, ok := r.verifyScope(ctx, req.Private, &resp.Diagnostics); !ok {
		return
	}
	version := prior.Version.ValueString()
	if !validVersion(version) {
		resp.Diagnostics.AddError("Missing or invalid extra repositories version", "Refresh the project before planning another change.")
		return
	}
	query := url.Values{"expected_version": {version}}
	var result extraRepoView
	err := r.call(ctx, prior.ProjectID.ValueString(), "github-extra-repos", http.MethodDelete, query, nil, &result, http.StatusOK)
	if err == nil {
		err = result.validate()
	}
	if err == nil && len(result.Repos) != 0 {
		err = fmt.Errorf("the Hub returned %d extra repositories after clearing the set", len(result.Repos))
	}
	if err != nil {
		resp.Diagnostics.AddError("Cannot clear extra repositories", err.Error()+". Review the current set and create a new plan before retrying.")
	}
}

func (r *extraReposResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if !validateImport(req.ID, &resp.Diagnostics) {
		return
	}
	if _, ok := r.initializeScope(ctx, resp.Private, &resp.Diagnostics); !ok {
		return
	}
	current, ok := r.read(ctx, req.ID, &resp.Diagnostics)
	if !ok {
		return
	}
	if len(current.Repos) == 0 {
		resp.Diagnostics.AddError("Cannot import extra repositories", "The project has no extra repositories configured.")
		return
	}
	state := r.state(ctx, req.ID, current, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

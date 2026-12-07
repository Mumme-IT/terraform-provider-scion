package project

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var (
	_           resource.ResourceWithConfigure        = (*projectResource)(nil)
	_           resource.ResourceWithImportState      = (*projectResource)(nil)
	_           resource.ResourceWithConfigValidators = (*projectResource)(nil)
	projectSlug                                       = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)
)

const (
	incompleteCreate  = "creation_incomplete"
	unconfirmedDelete = "deletion_unconfirmed"
)

type projectResource struct{ client *hub.Client }

// NewResource constructs the scion_project resource.
func NewResource() resource.Resource { return &projectResource{} }

func (*projectResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_project"
}

func (r *projectResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = configuredClient(r.client, req.ProviderData, &resp.Diagnostics)
}

func (*projectResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages a Scion project. Create uses the Hub project collection, not checkout registration, cloning, or bundle import. Terraform import adopts an existing UUID. Destroy cascades through project records on the Hub and never requests force or manual storage cleanup.",
		Attributes: map[string]schema.Attribute{
			"id":   schema.StringAttribute{Computed: true, PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
			"name": schema.StringAttribute{Required: true, Description: "Project display name."},
			"slug": schema.StringAttribute{Optional: true, Computed: true, Description: "Project slug. Omit to keep the Hub-assigned slug. Changing it can migrate Hub workspace paths."},
			"labels": schema.MapAttribute{
				Optional: true, Computed: true, ElementType: types.StringType,
				Description: "All non-secret custom project labels. Omit to observe labels without changing them. If set, Terraform owns all custom labels. The scion.io/ and scion.dev/ namespaces are excluded.",
			},
			"is_template": schema.BoolAttribute{
				Optional: true, Computed: true,
				Description: "Project template marker, not an agent template. Omit to observe it. A change requires a user credential with project.update and project.clone. Marking is refused while agents exist.",
			},
			"git_remote":                schema.StringAttribute{Computed: true, Description: "Normalized Git remote of an existing project. Remote configuration remains with the operator."},
			"owner_id":                  schema.StringAttribute{Computed: true, Description: "Current owner ID. Ownership is not changed by project updates."},
			"default_runtime_broker_id": schema.StringAttribute{Computed: true, Description: "Current default runtime broker. This resource does not change providers or broker assignments."},
			"recovery_status":           schema.StringAttribute{Computed: true, Description: "Local recovery guard after an incomplete create or an unconfirmed delete. Verify the project and import it again before attempting deletion."},
			"hub_fingerprint":           schema.StringAttribute{Computed: true, Description: "Fingerprint of the normalized Hub API base used to identify this project."},
			"principal_fingerprint":     schema.StringAttribute{Computed: true, Description: "Fingerprint of the managing Hub principal when the Hub self profile can confirm it."},
		},
	}
}

type projectState struct {
	projectBinding
	ID                     types.String `tfsdk:"id"`
	Name                   types.String `tfsdk:"name"`
	Slug                   types.String `tfsdk:"slug"`
	Labels                 types.Map    `tfsdk:"labels"`
	IsTemplate             types.Bool   `tfsdk:"is_template"`
	GitRemote              types.String `tfsdk:"git_remote"`
	OwnerID                types.String `tfsdk:"owner_id"`
	DefaultRuntimeBrokerID types.String `tfsdk:"default_runtime_broker_id"`
	RecoveryStatus         types.String `tfsdk:"recovery_status"`
}

type projectConfigValidator struct{}

func (*projectResource) ConfigValidators(context.Context) []resource.ConfigValidator {
	return []resource.ConfigValidator{projectConfigValidator{}}
}

func (projectConfigValidator) Description(context.Context) string {
	return "Validate project names, slugs, and custom labels."
}

func (v projectConfigValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (projectConfigValidator) ValidateResource(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var config projectState
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if !resp.Diagnostics.HasError() {
		validateConfig(config, &resp.Diagnostics)
	}
}

func validateConfig(config projectState, diagnostics *diag.Diagnostics) {
	if !config.Name.IsUnknown() && !config.Name.IsNull() && strings.TrimSpace(config.Name.ValueString()) == "" {
		diagnostics.AddAttributeError(path.Root("name"), "Invalid project name", "Project name must not be blank.")
	}
	if !config.Slug.IsUnknown() && !config.Slug.IsNull() {
		slug := config.Slug.ValueString()
		if len(slug) > 63 || !projectSlug.MatchString(slug) || slug == "global" {
			diagnostics.AddAttributeError(path.Root("slug"), "Invalid project slug",
				"Use at most 63 lowercase letters, digits, and single separating hyphens. The slug global is reserved.")
		}
	}
	for key, value := range config.Labels.Elements() {
		if key == "" || reservedLabel(key) || value.IsNull() {
			diagnostics.AddAttributeError(path.Root("labels"), "Invalid project labels",
				"Use nonempty keys and non-null values. The scion.io/ and scion.dev/ namespaces are reserved; use is_template for the template marker.")
			break
		}
	}
}

func readyConfig(ctx context.Context, source tfsdk.Config, plan projectState, diagnostics *diag.Diagnostics) (projectState, map[string]string) {
	var config projectState
	diagnostics.Append(source.Get(ctx, &config)...)
	if diagnostics.HasError() {
		return config, nil
	}
	// Configuration decides ownership; the apply plan supplies resolved values.
	for _, field := range []struct {
		name       string
		configured validatorValue
		planned    validatorValue
	}{
		{"name", config.Name, plan.Name},
		{"slug", config.Slug, plan.Slug},
		{"labels", config.Labels, plan.Labels},
		{"is_template", config.IsTemplate, plan.IsTemplate},
	} {
		if !field.configured.IsNull() && (field.planned.IsUnknown() || field.planned.IsNull()) {
			diagnostics.AddAttributeError(path.Root(field.name), "Unknown project argument", "Resolve the argument before applying project changes.")
		}
	}
	config.Name = plan.Name
	if !config.Slug.IsNull() {
		config.Slug = plan.Slug
	}
	if !config.Labels.IsNull() {
		config.Labels = plan.Labels
	}
	if !config.IsTemplate.IsNull() {
		config.IsTemplate = plan.IsTemplate
	}
	validateConfig(config, diagnostics)
	var labels map[string]string
	if !diagnostics.HasError() && !config.Labels.IsNull() {
		diagnostics.Append(config.Labels.ElementsAs(ctx, &labels, false)...)
	}
	return config, labels
}

type validatorValue interface {
	IsNull() bool
	IsUnknown() bool
}

func setProjectState(ctx context.Context, state *tfsdk.State, diagnostics *diag.Diagnostics, p projectRecord, binding projectBinding, recovery types.String) {
	labels, labelDiagnostics := types.MapValueFrom(ctx, types.StringType, p.customLabels())
	diagnostics.Append(labelDiagnostics...)
	gitRemote := optionalString(p.GitRemote)
	if strings.ContainsAny(p.GitRemote, "@?#") {
		gitRemote = types.StringNull()
		diagnostics.AddWarning("Scion project Git remote omitted", "The Hub returned a Git remote with possible credentials or URL parameters. The provider did not store it.")
	}
	diagnostics.Append(state.Set(ctx, projectState{
		projectBinding:         binding,
		ID:                     types.StringValue(p.ID),
		Name:                   types.StringValue(p.Name),
		Slug:                   types.StringValue(p.Slug),
		Labels:                 labels,
		IsTemplate:             types.BoolValue(p.isTemplate()),
		GitRemote:              gitRemote,
		OwnerID:                optionalString(p.OwnerID),
		DefaultRuntimeBrokerID: optionalString(p.DefaultRuntimeBrokerID),
		RecoveryStatus:         recovery,
	})...)
}

func newProjectID() string {
	var id [16]byte
	_, _ = rand.Read(id[:])
	id[6] = (id[6] & 0x0f) | 0x40
	id[8] = (id[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:])
}

func (r *projectResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan projectState
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() || !requireClient(r.client, &resp.Diagnostics) {
		return
	}
	config, labels := readyConfig(ctx, req.Config, plan, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	id := newProjectID()
	binding := r.bindProject(ctx, id, nil, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	body := struct {
		ID     string            `json:"id"`
		Name   string            `json:"name"`
		Slug   string            `json:"slug,omitempty"`
		Labels map[string]string `json:"labels,omitempty"`
	}{id, config.Name.ValueString(), config.Slug.ValueString(), labels}
	var project projectRecord
	res, err := r.client.Do(ctx, hub.Request{Method: http.MethodPost, Segments: []string{"projects"}, Body: body}, &project)
	if err == nil {
		err = expectStatus(res, http.StatusCreated)
	}
	if err == nil {
		err = checkProject(project, id)
	}
	if err != nil {
		resp.State.RemoveResource(ctx)
		resp.Diagnostics.AddError("Scion project creation not confirmed",
			fmt.Sprintf("Create project %s: %s. Verify this UUID on the Hub before another apply. Import it only after confirming ownership.", id, err))
		return
	}

	observed, err := readProject(ctx, r.client, id)
	if err == nil {
		project = observed
		// Check create-time metadata before making a second mutation. The Hub
		// can assign a suffixed slug and display name when the slug collides.
		err = checkDesired(config, labels, project)
		if err == nil && !config.IsTemplate.IsNull() && config.IsTemplate.ValueBool() != project.isTemplate() {
			observed, err = r.setTemplate(ctx, project, config.IsTemplate.ValueBool())
			if err == nil {
				project = observed
				err = checkDesired(config, labels, project)
			}
		}
	}
	recovery := types.StringNull()
	if err != nil {
		recovery = types.StringValue(incompleteCreate)
	}
	setProjectState(ctx, &resp.State, &resp.Diagnostics, project, binding, recovery)
	if err != nil {
		resp.Diagnostics.AddError("Scion project exists but creation is incomplete",
			fmt.Sprintf("Project %s was created: %v. Do not retry creation. If Terraform kept a tainted instance, remove only its state entry and import this UUID after verifying it on the Hub.", id, err))
	}
}

func (r *projectResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state projectState
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || !requireClient(r.client, &resp.Diagnostics) {
		return
	}
	id := state.ID.ValueString()
	binding := r.bindProject(ctx, id, &state.projectBinding, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	project, err := readProject(ctx, r.client, id)
	if err != nil {
		resp.Diagnostics.AddError("Cannot confirm Scion project",
			fmt.Sprintf("Read project %s: %s. The Hub can return 404 when project read access is lost. Verify the Hub, credential, and project before changing its state.", id, err))
		return
	}
	setProjectState(ctx, &resp.State, &resp.Diagnostics, project, binding, state.RecoveryStatus)
}

func (r *projectResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if !validID(req.ID) {
		resp.Diagnostics.AddError("Invalid Scion project import ID", "Use the existing project's canonical lowercase UUID.")
		return
	}
	if !requireClient(r.client, &resp.Diagnostics) {
		return
	}
	binding := r.bindProject(ctx, req.ID, nil, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	project, err := readProject(ctx, r.client, req.ID)
	if err != nil {
		resp.Diagnostics.AddError("Cannot import Scion project", fmt.Sprintf("Read project %s: %s.", req.ID, err))
		return
	}
	setProjectState(ctx, &resp.State, &resp.Diagnostics, project, binding, types.StringNull())
}

type projectPatch struct {
	Name   string             `json:"name,omitempty"`
	Slug   string             `json:"slug,omitempty"`
	Labels *map[string]string `json:"labels,omitempty"`
}

func (r *projectResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var prior, plan projectState
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() || !requireClient(r.client, &resp.Diagnostics) {
		return
	}
	if !prior.RecoveryStatus.IsNull() {
		resp.Diagnostics.AddError("Scion project update blocked",
			fmt.Sprintf("Project %s needs operator verification. Import the verified UUID again before applying changes.", prior.ID.ValueString()))
		return
	}
	config, labels := readyConfig(ctx, req.Config, plan, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	id := prior.ID.ValueString()
	binding := r.bindProject(ctx, id, &prior.projectBinding, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	project, err := readProject(ctx, r.client, id)
	if err != nil {
		resp.Diagnostics.AddError("Cannot prepare Scion project update", fmt.Sprintf("Read project %s: %s.", id, err))
		return
	}
	patch, err := preparePatch(ctx, prior, config, labels, project)
	mark := !config.IsTemplate.IsNull() && config.IsTemplate.ValueBool() != project.isTemplate()
	if err == nil && mark {
		if !prior.IsTemplate.IsNull() && prior.IsTemplate.ValueBool() != project.isTemplate() {
			err = errors.New("the template marker changed after planning; refresh and plan again")
		} else {
			err = checkTemplateRights(project)
		}
	}
	if err != nil {
		resp.Diagnostics.AddError("Cannot prepare Scion project update", fmt.Sprintf("Project %s: %s.", id, err))
		return
	}

	if patch != (projectPatch{}) {
		var updated projectRecord
		res, patchErr := r.client.Do(ctx, hub.Request{Method: http.MethodPatch, Segments: []string{"projects", id}, Body: patch}, &updated)
		if patchErr == nil {
			patchErr = expectStatus(res, http.StatusOK)
		}
		if patchErr == nil {
			patchErr = checkProject(updated, id)
		}
		if patchErr != nil {
			resp.Diagnostics.AddError("Scion project PATCH not confirmed",
				fmt.Sprintf("Project %s: %s. Refresh and verify the project before another apply.", id, patchErr))
			return
		}
		project = updated
	}
	err = checkDesired(config, labels, project)
	if err == nil && mark {
		var updated projectRecord
		updated, err = r.setTemplate(ctx, project, config.IsTemplate.ValueBool())
		if err == nil {
			project = updated
			err = checkDesired(config, labels, project)
		}
	}
	if err == nil && !config.IsTemplate.IsNull() && config.IsTemplate.ValueBool() != project.isTemplate() {
		err = errors.New("the observed template marker differs from the plan; refresh and plan again")
	}
	setProjectState(ctx, &resp.State, &resp.Diagnostics, project, binding, prior.RecoveryStatus)
	if err != nil {
		resp.Diagnostics.AddError("Scion project update incomplete",
			fmt.Sprintf("Project %s: %s. A successful metadata PATCH remains applied. Refresh and plan again.", id, err))
	}
}

func preparePatch(ctx context.Context, prior, config projectState, desiredLabels map[string]string, current projectRecord) (projectPatch, error) {
	var patch projectPatch
	if desired := config.Name.ValueString(); desired != current.Name {
		if current.Name != prior.Name.ValueString() {
			return patch, errors.New("the project name changed after planning; refresh and plan again")
		}
		patch.Name = desired
	}
	if !config.Slug.IsNull() && config.Slug.ValueString() != current.Slug {
		if current.Slug != prior.Slug.ValueString() {
			return patch, errors.New("the project slug changed after planning; refresh and plan again")
		}
		patch.Slug = config.Slug.ValueString()
	}
	if !config.Labels.IsNull() && !maps.Equal(current.customLabels(), desiredLabels) {
		var previousLabels map[string]string
		if diagnostics := prior.Labels.ElementsAs(ctx, &previousLabels, false); diagnostics.HasError() ||
			!maps.Equal(current.customLabels(), previousLabels) {
			return patch, errors.New("custom project labels changed after planning; refresh and plan again")
		}
		full := make(map[string]string)
		for key, value := range current.Labels {
			if reservedLabel(key) {
				full[key] = value
			}
		}
		maps.Copy(full, desiredLabels)
		patch.Labels = &full
	}
	return patch, nil
}

func checkDesired(config projectState, labels map[string]string, project projectRecord) error {
	switch {
	case project.Name != config.Name.ValueString():
		return errors.New("the observed project name differs from the plan; check for a Hub-assigned name after a slug collision")
	case !config.Slug.IsNull() && project.Slug != config.Slug.ValueString():
		return errors.New("the observed project slug differs from the plan; check for a Hub-assigned slug after a collision")
	case !config.Labels.IsNull() && !maps.Equal(labels, project.customLabels()):
		return errors.New("the observed custom labels differ from the plan")
	default:
		return nil
	}
}

func checkTemplateRights(project projectRecord) error {
	if project.Capabilities != nil && project.Capabilities.Actions != nil &&
		(!slices.Contains(project.Capabilities.Actions, "update") || !slices.Contains(project.Capabilities.Actions, "clone")) {
		return errors.New("changing is_template requires both project.update and project.clone for the same project")
	}
	return nil
}

func (r *projectResource) setTemplate(ctx context.Context, project projectRecord, desired bool) (projectRecord, error) {
	if err := checkTemplateRights(project); err != nil {
		return projectRecord{}, err
	}
	body := struct {
		IsTemplate bool `json:"isTemplate"`
	}{desired}
	var updated projectRecord
	res, err := r.client.Do(ctx, hub.Request{
		Method: http.MethodPost, Segments: []string{"projects", project.ID, "set-template"}, Body: body,
	}, &updated)
	if err == nil {
		err = expectStatus(res, http.StatusOK)
	}
	if err == nil {
		err = checkProject(updated, project.ID)
	}
	if err != nil {
		return projectRecord{}, fmt.Errorf("set-template failed: %w; it needs project.update and project.clone, and marking is refused while agents exist", err)
	}
	if updated.isTemplate() != desired {
		return projectRecord{}, errors.New("the set-template response did not confirm the requested project marker")
	}
	return updated, nil
}

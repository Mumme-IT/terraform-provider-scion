package broker

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	brokerpath "path"
	"strings"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// NewProjectProviderResource returns the resource for one explicit project-to-broker link.
func NewProjectProviderResource() resource.Resource {
	return &projectProviderResource{}
}

type projectProviderResource struct {
	client *hub.Client
}

var (
	_ resource.ResourceWithConfigure   = (*projectProviderResource)(nil)
	_ resource.ResourceWithImportState = (*projectProviderResource)(nil)
	_ resource.ResourceWithModifyPlan  = (*projectProviderResource)(nil)
)

type projectProviderState struct {
	projectProviderScope
	ID             string       `tfsdk:"id"`
	ProjectID      string       `tfsdk:"project_id"`
	BrokerID       string       `tfsdk:"broker_id"`
	BrokerName     string       `tfsdk:"broker_name"`
	LocalPath      types.String `tfsdk:"local_path"`
	Status         string       `tfsdk:"status"`
	LastSeen       types.String `tfsdk:"last_seen"`
	LinkedBy       string       `tfsdk:"linked_by"`
	LinkedAt       types.String `tfsdk:"linked_at"`
	AdminManaged   bool         `tfsdk:"admin_managed"`
	PolicyEligible types.Bool   `tfsdk:"policy_eligible"`
}

func (r *projectProviderResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_project_provider"
}

func (r *projectProviderResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Links an existing runtime broker to one project. The Hub requires project update rights and broker-side consent to create the link. Creating the first link can set the project's default runtime broker. Destroy unlinks the broker from this project only and does not reset that default. This API has no conditional writes; manage the link with a single writer. The resource uses the authenticated caller's own profile to bind state to the Hub API base and principal. Verify and re-import any link whose prior state lacks this binding.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{Computed: true, Description: "Import identifier in project UUID/broker UUID format."},
			"project_id": schema.StringAttribute{
				Required: true, Validators: []validator.String{uuidValidator{}},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"broker_id": schema.StringAttribute{
				Required: true, Validators: []validator.String{uuidValidator{}},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"local_path": schema.StringAttribute{
				Optional: true, Computed: true, Validators: []validator.String{localPathValidator{}},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplaceIfConfigured()},
				Description:   "Optional absolute path on the broker host. An empty string requests no path. When omitted, Terraform observes the path without managing it. Changing a configured path requires unlinking and relinking. With a path on an embedded broker, the Hub can initialize a .scion directory.",
			},
			"broker_name":      schema.StringAttribute{Computed: true},
			"status":           schema.StringAttribute{Computed: true, Description: "Observed broker status. An offline broker does not imply an absent link."},
			"last_seen":        schema.StringAttribute{Computed: true, Description: "Last recorded contact, in RFC 3339 format when available."},
			"linked_by":        schema.StringAttribute{Computed: true, Description: "Identity that linked the broker, when reported by the Hub."},
			"linked_at":        schema.StringAttribute{Computed: true, Description: "Link time in RFC 3339 format, when reported by the Hub."},
			"admin_managed":    schema.BoolAttribute{Computed: true},
			"policy_eligible":  schema.BoolAttribute{Computed: true, Description: "Observed eligibility under the Hub broker policy. Does not prove consent or dispatch readiness."},
			hubFingerprintAttr: schema.StringAttribute{Computed: true, Description: "Fingerprint of the normalized Hub API base, without credentials."},
			principalFingerprintAttr: schema.StringAttribute{Computed: true,
				Description: "Fingerprint of the authenticated principal's kind and ID, without the token."},
		},
	}
}

func (r *projectProviderResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = configuredClient(req.ProviderData, &resp.Diagnostics)
}

func (r *projectProviderResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var projectID, brokerID string
	var localPath types.String
	scope := plannedProjectProviderScope(ctx, req.Plan, &resp.Diagnostics)
	resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root("project_id"), &projectID)...)
	resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, pathBrokerID, &brokerID)...)
	resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root("local_path"), &localPath)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if scope.HubFingerprint.ValueString() == "" {
		resp.Diagnostics.AddError("Unbound project provider plan", "Create a new plan with the intended Hub and principal before linking.")
		return
	}
	scope, err := r.confirmScope(ctx, scope)
	if err != nil {
		resp.Diagnostics.AddError("Cannot verify project provider plan", err.Error())
		return
	}
	id := projectID + "/" + brokerID
	existing, err := LookupProjectProvider(ctx, r.client, projectID, brokerID)
	if err != nil {
		resp.Diagnostics.AddError("Cannot check project provider before linking", err.Error())
		return
	}
	if existing != nil {
		resp.Diagnostics.AddError("Project provider link already exists",
			fmt.Sprintf("Import %s to manage the existing link. Creating it would overwrite the link.", id))
		return
	}

	body := struct {
		BrokerID  string `json:"brokerId"`
		LocalPath string `json:"localPath,omitempty"`
	}{BrokerID: brokerID, LocalPath: localPath.ValueString()}
	var created struct {
		resultFlags
		Provider *ProjectProvider `json:"provider"`
	}
	err = request(ctx, r.client, hub.Request{
		Method: http.MethodPost, Segments: providerCollection(projectID), Body: body,
	}, http.StatusCreated, &created)
	if err != nil {
		resp.Diagnostics.AddError("Cannot link project provider", linkCreateDiagnostic(id, err))
		return
	}

	link := created.Provider
	if created.incomplete() || link == nil || link.ProjectID != projectID || link.BrokerID != brokerID || link.LocalPath != body.LocalPath {
		resp.Diagnostics.AddError("Unverified project provider creation",
			fmt.Sprintf("The Hub did not confirm the requested link %s. Verify the link before retrying or importing it.", id))
		return
	}
	current, err := LookupProjectProvider(ctx, r.client, projectID, brokerID)
	switch {
	case err != nil:
		resp.Diagnostics.AddError("Cannot verify created project provider",
			fmt.Sprintf("The Hub acknowledged link %s, but readback failed: %s. Verify the link before retrying or importing it.", id, err))
	case current == nil || current.LocalPath != link.LocalPath || (link.LinkedBy != "" && current.LinkedBy != link.LinkedBy):
		resp.Diagnostics.AddError("Created project provider does not match readback",
			fmt.Sprintf("Verify the current link %s before retrying or importing it.", id))
	default:
		// Record the persisted timestamp, which can have less precision than
		// the timestamp in the Hub's create response.
		resp.Diagnostics.Append(resp.State.Set(ctx, providerState(*current, scope))...)
	}
}

func linkCreateDiagnostic(id string, err error) string {
	var apiErr *hub.APIError
	if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusForbidden {
		if apiErr.Code == "broker_policy_admin_managed_only" {
			return fmt.Sprintf("Link %s was refused by the Hub's admin-managed broker policy: %s.", id, err)
		}
		return fmt.Sprintf("Link %s was forbidden: %s. Check the credential, project update rights, and broker-side consent. This response does not establish which requirement failed or whether the broker is offline.", id, err)
	}
	return fmt.Sprintf("Cannot confirm link %s: %s. Verify its state before retrying or importing it.", id, err)
}

func (r *projectProviderResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state projectProviderState
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	link, err := r.readCurrentLink(ctx, state)
	switch {
	case err != nil:
		resp.Diagnostics.AddError("Cannot refresh project provider", err.Error())
	case link == nil:
		resp.State.RemoveResource(ctx)
	default:
		resp.Diagnostics.Append(resp.State.Set(ctx, providerState(*link, state.projectProviderScope))...)
	}
}

func (r *projectProviderResource) Update(_ context.Context, _ resource.UpdateRequest, resp *resource.UpdateResponse) {
	resp.Diagnostics.AddError("Project provider does not support in-place updates",
		"Replace the link to change its project, broker, or configured local path.")
}

func (r *projectProviderResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state projectProviderState
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	link, err := r.readCurrentLink(ctx, state)
	if err != nil {
		resp.Diagnostics.AddError("Cannot verify project provider before unlinking", err.Error())
		return
	}
	if link == nil {
		return
	}
	if link.LocalPath != state.LocalPath.ValueString() {
		resp.Diagnostics.AddError("Project provider changed before unlinking",
			fmt.Sprintf("The path of link %s changed after planning. Refresh and review the plan before unlinking.", state.ID))
		return
	}

	err = request(ctx, r.client, hub.Request{
		Method: http.MethodDelete, Segments: append(providerCollection(state.ProjectID), state.BrokerID),
	}, http.StatusNoContent, nil)
	if err == nil {
		return
	}
	var apiErr *hub.APIError
	if errors.As(err, &apiErr) && apiErr.StatusCode < 500 && apiErr.StatusCode != http.StatusNotFound {
		resp.Diagnostics.AddError("Cannot unlink project provider", fmt.Sprintf("Link %s: %s", state.ID, err))
		return
	}
	remaining, readErr := r.readCurrentLink(ctx, state)
	switch {
	case readErr != nil:
		resp.Diagnostics.AddError("Cannot confirm project provider was unlinked",
			fmt.Sprintf("Unlinking %s returned %s. Readback also failed: %s.", state.ID, err, readErr))
	case remaining != nil:
		resp.Diagnostics.AddError("Project provider link is still present",
			fmt.Sprintf("Unlinking %s returned %s. No second delete was sent.", state.ID, err))
	}
}

func (r *projectProviderResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	projectID, brokerID, ok := strings.Cut(req.ID, "/")
	if !ok || !canonicalUUID.MatchString(projectID) || !canonicalUUID.MatchString(brokerID) {
		resp.Diagnostics.AddError("Invalid project provider import ID", "Use projectUUID/brokerUUID with canonical lowercase UUIDs.")
		return
	}
	scope, err := r.confirmScope(ctx, projectProviderScope{})
	if err != nil {
		resp.Diagnostics.AddError("Cannot verify project provider import scope", err.Error())
		return
	}
	link, err := LookupProjectProvider(ctx, r.client, projectID, brokerID)
	switch {
	case err != nil:
		resp.Diagnostics.AddError("Cannot import project provider", err.Error())
	case link == nil:
		resp.Diagnostics.AddError("Cannot import absent project provider", fmt.Sprintf("The Hub has no explicit link %s.", req.ID))
	default:
		resp.Diagnostics.Append(resp.State.Set(ctx, providerState(*link, scope))...)
	}
}

func (r *projectProviderResource) readCurrentLink(ctx context.Context, state projectProviderState) (*ProjectProvider, error) {
	if state.ID != state.ProjectID+"/"+state.BrokerID {
		return nil, errors.New("the stored project provider ID does not match its project and broker IDs")
	}
	if err := r.verifyStateScope(ctx, state.projectProviderScope); err != nil {
		return nil, err
	}
	link, err := LookupProjectProvider(ctx, r.client, state.ProjectID, state.BrokerID)
	if err != nil || link == nil {
		return link, err
	}
	if state.linkChanged(link) {
		return nil, fmt.Errorf("link %s has a different link time or owner; verify ownership before changing Terraform state or unlinking", state.ID)
	}
	return link, nil
}

func (s projectProviderState) linkChanged(link *ProjectProvider) bool {
	return (s.LinkedBy != "" && s.LinkedBy != link.LinkedBy) ||
		(!s.LinkedAt.IsNull() && !s.LinkedAt.Equal(timestampValue(link.LinkedAt)))
}

func providerState(link ProjectProvider, scope projectProviderScope) projectProviderState {
	return projectProviderState{
		projectProviderScope: scope,
		ID:                   link.ProjectID + "/" + link.BrokerID, ProjectID: link.ProjectID, BrokerID: link.BrokerID,
		BrokerName: link.BrokerName, LocalPath: types.StringValue(link.LocalPath), Status: link.Status,
		LastSeen: timestampValue(link.LastSeen), LinkedBy: link.LinkedBy, LinkedAt: timestampValue(link.LinkedAt),
		AdminManaged: link.AdminManaged, PolicyEligible: types.BoolPointerValue(link.PolicyEligible),
	}
}

type localPathValidator struct{}

func (localPathValidator) Description(context.Context) string {
	return "Must be an empty string or a clean absolute path on the broker host."
}

func (v localPathValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (v localPathValidator) ValidateString(ctx context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	value := req.ConfigValue.ValueString()
	if value != "" && (!brokerpath.IsAbs(value) || brokerpath.Clean(value) != value || strings.ContainsRune(value, 0)) {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid broker local path", v.Description(ctx))
	}
}

package projectsettings

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/url"
	"reflect"
	"strings"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/mapdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/setdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type policyResource struct{ connection }

// NewProjectMessagePolicyResource manages one project's individual CEL admission policy.
func NewProjectMessagePolicyResource() resource.Resource { return &policyResource{} }

func (*policyResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_project_message_policy"
}

func (*policyResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	emptyText := schema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString("")}
	emptySet := schema.SetAttribute{
		Optional: true, Computed: true, ElementType: types.StringType,
		Default: setdefault.StaticValue(types.SetValueMust(types.StringType, nil)),
	}
	resp.Schema = schema.Schema{
		Description: "Manages an individual project message admission policy with one to eight ordered CEL guard or violation steps. Requires the hub.message_policies experiment and a management credential. Import by project UUID/policy UUID. Do not put credentials, message contents or other secrets in policy expressions, selectors or text fields.",
		Attributes: map[string]schema.Attribute{
			"project_id": schema.StringAttribute{Required: true, Description: "Canonical project UUID.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()}},
			"id": schema.StringAttribute{Computed: true, Description: "Server-assigned policy UUID.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
			"revision":    schema.Int64Attribute{Computed: true, Description: "Policy revision observed at refresh."},
			"name":        schema.StringAttribute{Required: true, Description: "Unique lowercase slug within the project."},
			"description": emptyText,
			"enabled":     schema.BoolAttribute{Optional: true, Computed: true, Default: booldefault.StaticBool(true)},
			"mode":        schema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString("shadow"), Description: "shadow or enforce."},
			"surfaces": schema.SetAttribute{Required: true, ElementType: types.StringType,
				Description: "Covered surfaces: agent_to_user, agent_to_conversation, agent_dm, and mention_delivery."},
			"sender_agent_ids":    emptySet,
			"all_senders":         schema.BoolAttribute{Optional: true, Computed: true, Default: booldefault.StaticBool(false)},
			"recipient_agent_ids": emptySet,
			"steps": schema.ListNestedAttribute{
				Required: true,
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"step_id":     schema.StringAttribute{Required: true},
					"role":        schema.StringAttribute{Required: true, Description: "guard or violation."},
					"dialect":     schema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString("cel")},
					"expr":        schema.StringAttribute{Required: true},
					"reason":      emptyText,
					"remediation": emptyText,
				}},
			},
			"on_uncertain": emptyText,
			"on_failed":    schema.StringAttribute{Required: true, Description: "admit or reject."},
			"on_failed_reasons": schema.MapAttribute{
				Optional: true, Computed: true, ElementType: types.StringType,
				Default: mapdefault.StaticValue(types.MapValueMust(types.StringType, nil)),
			},
			"reject_reason":      emptyText,
			"reject_remediation": emptyText,
		},
	}
}

func (r *policyResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.configure(req.ProviderData, &resp.Diagnostics)
}

func policyRoute(project string, rest ...string) []string {
	return projectRoute(project, append([]string{"message-policies"}, rest...)...)
}

func (c connection) policy(ctx context.Context, project, id string) (policySnapshot, error) {
	var raw json.RawMessage
	if err := c.get(ctx, policyRoute(project, id), &raw); err != nil {
		return policySnapshot{}, err
	}
	return decodePolicy(raw, project, id)
}

type privateReader interface {
	GetKey(context.Context, string) ([]byte, diag.Diagnostics)
}

type privateWriter interface {
	SetKey(context.Context, string, []byte) diag.Diagnostics
}

const scopeKey = "project_message_policy_scope_v1"

func (c connection) scope(ctx context.Context, project string) (string, error) {
	var who struct {
		ID         string `json:"id"`
		Principal  string `json:"principalKind"`
		Credential string `json:"credentialKind"`
		Boundary   string `json:"credentialScope"`
	}
	if err := c.get(ctx, []string{"auth", "me"}, &who); err != nil {
		return "", err
	}
	scopedUser := who.Principal == "user" && isUUID(who.ID) &&
		((who.Credential == "uat" && (who.Boundary == "hub" || who.Boundary == "project:"+project)) ||
			(who.Credential == "interactive" && who.Boundary == "hub"))
	dev := who.Principal == "dev" && who.Credential == "dev" && who.Boundary == "hub" && who.ID != ""
	if !scopedUser && !dev {
		return "", errors.New("the Hub did not confirm an admitted local user credential for this project")
	}
	digest := sha256.Sum256([]byte(c.client.Endpoint() + "\n" + project + "\n" + who.Principal + "\n" + who.ID))
	return hex.EncodeToString(digest[:]), nil
}

func (r *policyResource) checkScope(ctx context.Context, project string, private privateReader, diags *diag.Diagnostics) bool {
	raw, ds := private.GetKey(ctx, scopeKey)
	diags.Append(ds...)
	if diags.HasError() {
		return false
	}
	bound, err := r.scope(ctx, project)
	if err != nil {
		diags.AddError("Cannot verify message policy scope", err.Error())
		return false
	}
	var prior string
	if json.Unmarshal(raw, &prior) != nil || bound != prior {
		diags.AddError("Message policy scope changed", "Use the Hub and user bound to this resource's state.")
		return false
	}
	return true
}

func savePolicy(ctx context.Context, result policySnapshot, state *tfsdk.State, diags *diag.Diagnostics) {
	model := result.model(ctx, diags)
	if !diags.HasError() {
		diags.Append(state.Set(ctx, &model)...)
	}
}

func bindPolicy(ctx context.Context, bound string, result policySnapshot, state *tfsdk.State, private privateWriter, diags *diag.Diagnostics) {
	raw, _ := json.Marshal(bound)
	diags.Append(private.SetKey(ctx, scopeKey, raw)...)
	if !diags.HasError() {
		savePolicy(ctx, result, state, diags)
	}
}

func (r *policyResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	resp.State.RemoveResource(ctx)
	var plan policyModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() || !validProject(plan.ProjectID, &resp.Diagnostics) {
		return
	}
	desired := plan.definition(ctx, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	bound, err := r.scope(ctx, plan.ProjectID)
	if err != nil {
		resp.Diagnostics.AddError("Cannot verify message policy scope", err.Error())
		return
	}
	var raw json.RawMessage
	err = r.request(ctx, hub.Request{Method: http.MethodPost, Segments: policyRoute(plan.ProjectID), Body: desired}, http.StatusCreated, &raw)
	if err != nil {
		resp.Diagnostics.AddError("Cannot confirm message policy creation", err.Error()+" Verify existence and ownership in the project before another apply. Import an existing policy by UUID rather than adopting it automatically.")
		return
	}
	var identity policyIdentity
	recovery := "Verify existence and ownership in the project before another apply."
	if json.Unmarshal(raw, &identity) == nil && identity.ProjectID == plan.ProjectID && isUUID(identity.ID) {
		recovery += " If confirmed, import " + identity.ProjectID + "/" + identity.ID + "."
	}
	created, err := decodePolicy(raw, plan.ProjectID, "")
	if err != nil {
		resp.Diagnostics.AddError("Cannot confirm created message policy", err.Error()+" "+recovery)
		return
	}
	current, err := r.policy(ctx, created.ProjectID, created.ID)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read created message policy", err.Error()+" "+recovery)
		return
	}
	if created.Revision != current.Revision || !reflect.DeepEqual(created.policyDefinition, desired) || !reflect.DeepEqual(current.policyDefinition, desired) {
		resp.Diagnostics.AddError("Created message policy differs from the plan", recovery)
		return
	}
	bindPolicy(ctx, bound, current, &resp.State, resp.Private, &resp.Diagnostics)
}

func (r *policyResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	project, id, ok := strings.Cut(req.ID, "/")
	if !ok || !isUUID(project) || !isUUID(id) {
		resp.Diagnostics.AddError("Invalid message policy import ID", "Use project UUID/policy UUID in canonical lowercase form.")
		return
	}
	bound, err := r.scope(ctx, project)
	if err != nil {
		resp.Diagnostics.AddError("Cannot verify message policy scope", err.Error())
		return
	}
	item, err := r.policy(ctx, project, id)
	if err != nil {
		resp.Diagnostics.AddError("Cannot import message policy", err.Error())
		return
	}
	bindPolicy(ctx, bound, item, &resp.State, resp.Private, &resp.Diagnostics)
}

func (m policyModel) validIdentity(diags *diag.Diagnostics) bool {
	if !validProject(m.ProjectID, diags) {
		return false
	}
	if !isUUID(m.ID.ValueString()) || m.Revision.ValueInt64() <= 0 {
		diags.AddError("Invalid message policy state", "The state must contain a canonical policy UUID and positive revision.")
		return false
	}
	return true
}

func (r *policyResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state policyModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || !state.validIdentity(&resp.Diagnostics) || !r.checkScope(ctx, state.ProjectID, req.Private, &resp.Diagnostics) {
		return
	}
	item, err := r.policy(ctx, state.ProjectID, state.ID.ValueString())
	if r.removeIfAbsent(ctx, state, err, &resp.State, &resp.Diagnostics) {
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Cannot read message policy", err.Error())
		return
	}
	savePolicy(ctx, item, &resp.State, &resp.Diagnostics)
}

func (r *policyResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	resp.State = req.State
	var state, plan policyModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() || !state.validIdentity(&resp.Diagnostics) {
		return
	}
	if plan.ProjectID != state.ProjectID {
		resp.Diagnostics.AddError("Cannot move message policy", "Changing the project requires replacement.")
		return
	}
	prior, desired := state.definition(ctx, &resp.Diagnostics), plan.definition(ctx, &resp.Diagnostics)
	if resp.Diagnostics.HasError() || !r.checkScope(ctx, state.ProjectID, req.Private, &resp.Diagnostics) {
		return
	}
	id := state.ID.ValueString()
	item, err := r.policy(ctx, state.ProjectID, id)
	if err != nil {
		resp.Diagnostics.AddError("Cannot verify message policy before update", err.Error())
		return
	}
	if item.Revision != state.Revision.ValueInt64() || !reflect.DeepEqual(item.policyDefinition, prior) {
		resp.Diagnostics.AddError("Message policy changed since planning", "Refresh and create a new plan.")
		return
	}
	body := desired.fields()
	for field, previous := range prior.fields() {
		if reflect.DeepEqual(body[field], previous) {
			delete(body, field)
		}
	}
	if len(body) == 0 {
		savePolicy(ctx, item, &resp.State, &resp.Diagnostics)
		return
	}
	if item.Revision == math.MaxInt64 {
		resp.Diagnostics.AddError("Cannot increment message policy revision", "The policy has reached the maximum supported revision.")
		return
	}
	body["expected_revision"] = item.Revision
	var raw json.RawMessage
	err = r.request(ctx, hub.Request{Method: http.MethodPatch, Segments: policyRoute(state.ProjectID, id), Body: body}, http.StatusOK, &raw)
	if err != nil {
		resp.Diagnostics.AddError("Cannot confirm message policy update", err.Error()+" Refresh and create a new plan.")
		return
	}
	updated, err := decodePolicy(raw, state.ProjectID, id)
	if err != nil || updated.Revision != item.Revision+1 || !reflect.DeepEqual(updated.policyDefinition, desired) {
		resp.Diagnostics.AddError("Message policy update did not confirm the planned definition", "Refresh and create a new plan.")
		return
	}
	savePolicy(ctx, updated, &resp.State, &resp.Diagnostics)
}

func (r *policyResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state policyModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || !state.validIdentity(&resp.Diagnostics) || !r.checkScope(ctx, state.ProjectID, req.Private, &resp.Diagnostics) {
		return
	}
	item, err := r.policy(ctx, state.ProjectID, state.ID.ValueString())
	if r.removeIfAbsent(ctx, state, err, &resp.State, &resp.Diagnostics) {
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Cannot verify message policy before deletion", err.Error())
		return
	}
	prior := state.definition(ctx, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if item.Revision != state.Revision.ValueInt64() || !reflect.DeepEqual(item.policyDefinition, prior) {
		resp.Diagnostics.AddError("Message policy changed since planning", "Refresh and create a new destroy plan.")
		return
	}
	// The DELETE handler does not accept a revision. The check above cannot
	// prevent a concurrent update between the GET and the DELETE.
	err = r.request(ctx, hub.Request{Method: http.MethodDelete, Segments: policyRoute(state.ProjectID, item.ID)}, http.StatusNoContent, nil)
	if err == nil {
		resp.State.RemoveResource(ctx)
		return
	}
	resp.Diagnostics.AddError("Cannot confirm message policy deletion", err.Error()+" Refresh before retrying destroy.")
}

func (r *policyResource) removeIfAbsent(ctx context.Context, state policyModel, err error, target *tfsdk.State, diags *diag.Diagnostics) bool {
	var failure *hub.APIError
	if !errors.As(err, &failure) || failure.StatusCode != http.StatusNotFound || failure.Code != "not_found" {
		return false
	}
	if err := r.confirmAbsence(ctx, state.ProjectID, state.ID.ValueString()); err != nil {
		diags.AddError("Cannot confirm message policy absence", err.Error())
		return true
	}
	target.RemoveResource(ctx)
	return true
}

func (r *policyResource) confirmAbsence(ctx context.Context, project, id string) error {
	if err := r.verifyProject(ctx, project); err != nil {
		return err
	}
	// The item and list share an experiment and a single project-wide read
	// authorization check. The unfiltered list has no per-row masking. The
	// requested page size exceeds the baseline quota of 50 policies.
	var page struct {
		Policies []policyIdentity `json:"policies"`
		Cursor   string           `json:"next_cursor"`
		Total    *int             `json:"total_count"`
	}
	err := r.request(ctx, hub.Request{Method: http.MethodGet, Segments: policyRoute(project), Query: url.Values{"limit": {"200"}}}, http.StatusOK, &page)
	if err != nil {
		return err
	}
	if page.Policies == nil || page.Total == nil || *page.Total != len(page.Policies) || page.Cursor != "" || *page.Total > 200 {
		return errors.New("the Hub did not confirm an exhaustive project policy list")
	}
	seen := make(map[string]bool)
	for _, row := range page.Policies {
		if row.ProjectID != project || !isUUID(row.ID) || seen[row.ID] || row.ID == id {
			return errors.New("the project policy list did not confirm item absence")
		}
		seen[row.ID] = true
	}
	return nil
}

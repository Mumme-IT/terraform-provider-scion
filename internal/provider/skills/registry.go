package skills

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"path"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type registry struct {
	ID          string `json:"id,omitempty"`
	Owner       string `json:"createdBy,omitempty"`
	Name        string `json:"name"`
	Endpoint    string `json:"endpoint"`
	Description string `json:"description"`
	Type        string `json:"type"`
	Trust       string `json:"trustLevel"`
	ResolvePath string `json:"resolvePath"`
	Status      string `json:"status,omitempty"`
}

func (item registry) validSettings() bool {
	u, err := url.Parse(item.ResolvePath)
	return len(item.Name) <= 64 && registryName.MatchString(item.Name) && publicHTTPSURL(item.Endpoint) &&
		(item.Type == "hub" || item.Type == "gcp") &&
		(item.Trust == "trusted" || item.Trust == "pinned") &&
		err == nil && strings.HasPrefix(item.ResolvePath, "/") && !strings.HasPrefix(item.ResolvePath, "//") &&
		u.Host == "" && u.Path == path.Clean(u.Path) && !strings.ContainsAny(u.Path, "\\") &&
		u.RawQuery == "" && !u.ForceQuery && !strings.Contains(item.ResolvePath, "#")
}

func registryRoute(id string, tail ...string) []string {
	return append([]string{"skill-registries", id}, tail...)
}

func readRegistry(ctx context.Context, client hubClient, id string) (registry, error) {
	var item registry
	if !uuid.MatchString(id) {
		return item, errors.New("registry ID must be a canonical lowercase UUID")
	}
	if err := get(ctx, client, registryRoute(id), &item); err != nil {
		return item, err
	}
	if item.ID != id || !item.validSettings() || (item.Status != "active" && item.Status != "disabled") {
		return item, errors.New("the Hub returned a different registry ID or unsupported registry settings")
	}
	return item, nil
}

// registryPresent guards the Hub's fallback from item ID to registry name.
// Only an authorized, complete collection can establish absence.
func registryPresent(ctx context.Context, client hubClient, id string) (bool, error) {
	var page struct {
		Items []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"items"`
		Total *int   `json:"totalCount"`
		Next  string `json:"nextCursor"`
	}
	if err := get(ctx, client, []string{"skill-registries"}, &page); err != nil {
		return false, err
	}
	if page.Items == nil || !completeList(len(page.Items), page.Total, page.Next) {
		return false, errors.New("the Hub did not return a complete registry list")
	}
	present := false
	for _, row := range page.Items {
		if !uuid.MatchString(row.ID) || row.Name == "" {
			return false, errors.New("the Hub returned an invalid registry identity")
		}
		if row.Name == id && row.ID != id {
			return false, errors.New("another registry has a name equal to the requested registry ID")
		}
		if row.ID == id {
			if present {
				return false, errors.New("the Hub returned a duplicate registry ID")
			}
			present = true
		}
	}
	return present, nil
}

type registryModel struct {
	ID          types.String `tfsdk:"id"`
	Owner       types.String `tfsdk:"created_by"`
	Name        types.String `tfsdk:"name"`
	Endpoint    types.String `tfsdk:"endpoint"`
	Description types.String `tfsdk:"description"`
	Type        types.String `tfsdk:"type"`
	Trust       types.String `tfsdk:"trust_level"`
	ResolvePath types.String `tfsdk:"resolve_path"`
	Status      types.String `tfsdk:"status"`
	Hub         types.String `tfsdk:"hub_fingerprint"`
}

func (m registryModel) settings() registry {
	return registry{
		ID: m.ID.ValueString(), Owner: m.Owner.ValueString(), Name: m.Name.ValueString(), Endpoint: m.Endpoint.ValueString(),
		Description: m.Description.ValueString(), Type: m.Type.ValueString(), Trust: m.Trust.ValueString(),
		ResolvePath: m.ResolvePath.ValueString(), Status: m.Status.ValueString(),
	}
}

func registryState(item registry, fingerprint string) registryModel {
	return registryModel{
		ID: types.StringValue(item.ID), Owner: types.StringValue(item.Owner), Name: types.StringValue(item.Name),
		Endpoint: types.StringValue(item.Endpoint), Description: types.StringValue(item.Description), Type: types.StringValue(item.Type),
		Trust: types.StringValue(item.Trust), ResolvePath: types.StringValue(item.ResolvePath),
		Status: types.StringValue(item.Status), Hub: types.StringValue(fingerprint),
	}
}

type registryResource struct{ client hubClient }

// NewSkillRegistryResource manages skill registry metadata by UUID.
func NewSkillRegistryResource() resource.Resource { return &registryResource{} }

func (*registryResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_skill_registry"
}

func (*registryResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages registry metadata. Import uses the registry UUID and requires the original creator's credential. Registry credentials and pins are not managed.",
		Attributes: map[string]schema.Attribute{
			"id": computedIdentity(), "created_by": computedIdentity(), "hub_fingerprint": computedIdentity(),
			"name":         schema.StringAttribute{Required: true, PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()}},
			"endpoint":     schema.StringAttribute{Required: true, Description: "HTTPS registry endpoint. Cannot change in place because the Hub does not disclose registry credentials."},
			"description":  schema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString("")},
			"type":         schema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString("hub"), PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()}},
			"trust_level":  schema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString("pinned")},
			"resolve_path": schema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString("/api/v1/skills/resolve"), Description: "Registry resolve path. Cannot change in place because the Hub does not disclose registry credentials."},
			"status":       schema.StringAttribute{Optional: true, Computed: true, Description: "Registries are created active. Set disabled only on an existing registry.", PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
		},
	}
}

func (r *registryResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = configureClient(req.ProviderData, &resp.Diagnostics)
}

func (r *registryResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var model registryModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &model)...)
	if resp.Diagnostics.HasError() {
		return
	}
	wanted := model.settings()
	if !wanted.validSettings() || uuid.MatchString(wanted.Name) || (wanted.Status != "" && wanted.Status != "active") {
		report(&resp.Diagnostics, "registry create", errors.New("invalid registry settings; creation requires a non-UUID name, safe HTTPS endpoint and path, and active status"))
		return
	}
	owner, err := actor(ctx, r.client)
	if err != nil {
		report(&resp.Diagnostics, "registry create", err)
		return
	}
	wanted.Status = "" // The creation endpoint does not accept a status.
	var item registry
	err = exchange(ctx, r.client, http.MethodPost, []string{"skill-registries"}, nil, wanted, &item, http.StatusCreated)
	if err == nil {
		wanted.ID, wanted.Owner, wanted.Status = item.ID, owner, "active"
		if item != wanted {
			err = errors.New("the write response did not confirm the requested registry and creator; inspect the Hub before retrying")
		}
	}
	if err != nil {
		report(&resp.Diagnostics, "registry create", err)
		return
	}
	r.saveRegistry(ctx, wanted, &resp.Diagnostics, func(state registryModel) {
		resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
	})
}

func (r *registryResource) saveRegistry(ctx context.Context, wanted registry, diags *diag.Diagnostics, set func(registryModel)) {
	item, err := readRegistry(ctx, r.client, wanted.ID)
	if err == nil && item != wanted {
		err = errors.New("read-back did not confirm the requested registry and creator; inspect the Hub before retrying")
	}
	if err != nil {
		report(diags, "registry read-back", err)
		return
	}
	set(registryState(item, r.client.EndpointFingerprint()))
}

func (r *registryResource) storedRegistry(ctx context.Context, state registryModel, mutate bool) (item registry, absent bool, err error) {
	prior := state.settings()
	if r.client == nil || state.Hub.ValueString() != r.client.EndpointFingerprint() || !uuid.MatchString(prior.ID) || !uuid.MatchString(prior.Owner) {
		return item, false, errors.New("the Hub or registry identity does not match state")
	}
	owner, err := actor(ctx, r.client)
	if err != nil {
		return item, false, err
	}
	if owner != prior.Owner {
		return item, false, errors.New("the credential does not own this registry")
	}
	item, err = readRegistry(ctx, r.client, prior.ID)
	if (mutate && err == nil) || missing(err) {
		present, verifyErr := registryPresent(ctx, r.client, prior.ID)
		if verifyErr != nil {
			return item, false, verifyErr
		}
		if missing(err) && !present {
			return item, true, nil
		}
		if present != (err == nil) {
			return item, false, errors.New("registry item and collection disagree about its identity")
		}
	}
	if err == nil && (item.Owner != prior.Owner || item.Name != prior.Name || item.Type != prior.Type) {
		err = errors.New("the registry ownership or immutable identity differs from state")
	}
	return item, false, err
}

func (r *registryResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state registryModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	item, absent, err := r.storedRegistry(ctx, state, false)
	switch {
	case err != nil:
		report(&resp.Diagnostics, "registry refresh", err)
	case absent:
		resp.State.RemoveResource(ctx)
	default:
		resp.Diagnostics.Append(resp.State.Set(ctx, registryState(item, r.client.EndpointFingerprint()))...)
	}
}

func (r *registryResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var state, plan registryModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	item, absent, err := r.storedRegistry(ctx, state, true)
	wanted := plan.settings()
	if err == nil && (absent || item != state.settings()) {
		err = errors.New("the registry has changed since planning")
	}
	if err == nil && (wanted.Endpoint != item.Endpoint || wanted.ResolvePath != item.ResolvePath) {
		err = errors.New("the Hub does not reveal registry credentials; endpoint and resolve path cannot change in place")
	}
	if err == nil && (!wanted.validSettings() || (wanted.Status != "active" && wanted.Status != "disabled")) {
		err = errors.New("invalid registry metadata or status")
	}
	if err != nil {
		report(&resp.Diagnostics, "registry update", err)
		return
	}
	body := struct {
		Description string `json:"description"`
		Trust       string `json:"trustLevel"`
		Status      string `json:"status"`
	}{wanted.Description, wanted.Trust, wanted.Status}
	if item != wanted {
		err = exchange(ctx, r.client, http.MethodPatch, registryRoute(item.ID), nil, body, nil, http.StatusOK)
	}
	if err != nil {
		report(&resp.Diagnostics, "registry update", err)
		return
	}
	r.saveRegistry(ctx, wanted, &resp.Diagnostics, func(state registryModel) {
		resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
	})
}

func (r *registryResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state registryModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	item, absent, err := r.storedRegistry(ctx, state, true)
	if err == nil && absent {
		return
	}
	if err == nil && item != state.settings() {
		err = errors.New("the registry has changed since planning")
	}
	if err == nil {
		var pins struct {
			Items *[]struct{} `json:"pins"`
		}
		err = get(ctx, r.client, registryRoute(item.ID, "pins"), &pins)
		if err == nil && (pins.Items == nil || len(*pins.Items) != 0) {
			err = errors.New("cannot delete a registry with pins or an unverifiable pin list")
		}
	}
	if err == nil {
		var reply struct {
			Status string `json:"status"`
		}
		err = exchange(ctx, r.client, http.MethodDelete, registryRoute(item.ID), nil, nil, &reply, http.StatusOK)
		if err == nil && reply.Status != "deleted" {
			err = errors.New("the Hub did not confirm registry deletion")
		}
	}
	if err == nil {
		_, absent, err = r.storedRegistry(ctx, state, false)
		if err == nil && !absent {
			err = errors.New("the registry still exists after deletion")
		}
	}
	if err != nil {
		report(&resp.Diagnostics, "registry delete", err)
	}
}

func (r *registryResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	owner, err := actor(ctx, r.client)
	if err == nil {
		var item registry
		item, err = readRegistry(ctx, r.client, req.ID)
		if err == nil && item.Owner != owner {
			err = errors.New("only a registry created by the authenticated user can be imported")
		}
		if err == nil {
			resp.Diagnostics.Append(resp.State.Set(ctx, registryState(item, r.client.EndpointFingerprint()))...)
		}
	}
	if err != nil {
		report(&resp.Diagnostics, "registry import", err)
	}
}

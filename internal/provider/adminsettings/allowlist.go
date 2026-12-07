package adminsettings

import (
	"context"
	"errors"
	"net/http"
	"net/mail"
	"net/url"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var allowListRoute = []string{"admin", "allow-list"}

// NewAllowListEntryResource returns the resource for one invited-user entry.
func NewAllowListEntryResource() resource.Resource { return &allowListResource{} }

type allowListResource struct{ resourceConnection }

var _ resource.ResourceWithImportState = (*allowListResource)(nil)

type allowListModel struct {
	ID       types.String `tfsdk:"id"`
	Email    types.String `tfsdk:"email"`
	Operator types.String `tfsdk:"operator_id"`
}

func (*allowListResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_allow_list_entry"
}

func (*allowListResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages one invited-user entry through the pinned Hub's deprecated allow-list API. This does not send an invitation. Import by the invited user UUID. Do not manage the same invited user as a separate user resource. Destroy deletes the invited user and its associated access; serialize it with admin changes and the user's first sign-in because the API deletes by email without an identity precondition.",
		Attributes: map[string]schema.Attribute{
			"id": itemIDAttribute(), "operator_id": operatorAttribute(),
			"email": schema.StringAttribute{Required: true, Validators: []validator.String{stringRule{
				description: "Use a lowercase email address with no display name or unsafe URL characters.", accept: validAllowListEmail,
			}}, PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()}},
		},
	}
}

func validAllowListEmail(email string) bool {
	if len(email) > 254 || email != strings.ToLower(email) || strings.ContainsAny(email, "/\\%?# \t\r\n") {
		return false
	}
	address, err := mail.ParseAddress(email)
	return err == nil && address.Address == email && address.Name == ""
}

type allowListEntry struct {
	ID    string `json:"id"`
	Email string `json:"email"`
}

func (e allowListEntry) model(operator types.String) allowListModel {
	return allowListModel{ID: types.StringValue(e.ID), Email: types.StringValue(e.Email), Operator: operator}
}

type allowListIndex struct {
	byID    map[string]allowListEntry
	byEmail map[string]string
}

func (i allowListIndex) contains(model allowListModel) (bool, error) {
	id, email := model.ID.ValueString(), model.Email.ValueString()
	entry, found := i.byID[id]
	if (found && entry.Email != email) || (i.byEmail[email] != "" && i.byEmail[email] != id) {
		return false, errors.New("the invited-user UUID and email no longer identify the same entry")
	}
	return found, nil
}

func (r *allowListResource) entries(ctx context.Context) (allowListIndex, error) {
	index := allowListIndex{byID: make(map[string]allowListEntry), byEmail: make(map[string]string)}
	seenCursors := make(map[string]bool)
	const maxPages = 1000
	var cursor string
	var total int
	for page := range maxPages {
		query := url.Values{}
		if cursor != "" {
			query.Set("cursor", cursor)
		}
		var body struct {
			Items      []allowListEntry `json:"items"`
			TotalCount *int             `json:"totalCount"`
			NextCursor string           `json:"nextCursor"`
		}
		if err := r.call(ctx, http.MethodGet, allowListRoute, query, nil, &body, http.StatusOK); err != nil {
			return allowListIndex{}, err
		}
		if body.Items == nil || body.TotalCount == nil || len(body.Items) > 50 ||
			(page != 0 && *body.TotalCount != total) {
			return allowListIndex{}, errors.New("the Hub did not return a consistent invited-user page")
		}
		total = *body.TotalCount
		for _, entry := range body.Items {
			email := strings.ToLower(entry.Email)
			if !canonicalUUID.MatchString(entry.ID) || email == "" ||
				index.byID[entry.ID].ID != "" || index.byEmail[email] != "" {
				return allowListIndex{}, errors.New("the invited-user list contains an invalid or repeated identity")
			}
			index.byID[entry.ID] = entry
			index.byEmail[email] = entry.ID
		}
		cursor = body.NextCursor
		if cursor == "" && len(index.byID) == total {
			return index, nil
		}
		if cursor == "" || seenCursors[cursor] || len(body.Items) != 50 || len(index.byID) >= total {
			return allowListIndex{}, errors.New("the invited-user list is incomplete or its cursor does not advance")
		}
		seenCursors[cursor] = true
	}
	return allowListIndex{}, errors.New("the invited-user list exceeds the supported page limit")
}

func checkAllowListState(model allowListModel, diags *diag.Diagnostics) bool {
	if canonicalUUID.MatchString(model.ID.ValueString()) && canonicalUUID.MatchString(model.Operator.ValueString()) &&
		validAllowListEmail(model.Email.ValueString()) {
		return true
	}
	diags.AddError("Invalid allow-list state", "Expected an invited-user UUID, Hub user UUID and canonical email address.")
	return false
}

func (r *allowListResource) observed(ctx context.Context, prior allowListModel) (bool, error) {
	if _, err := r.operator(ctx, prior.Operator); err != nil {
		return false, err
	}
	index, err := r.entries(ctx)
	if err != nil {
		return false, err
	}
	return index.contains(prior)
}

func (r *allowListResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan allowListModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	email := plan.Email.ValueString()
	if !validAllowListEmail(email) {
		resp.Diagnostics.AddError("Invalid allow-list email", "Use a lowercase email address with no display name or unsafe URL characters.")
		return
	}
	operator, err := r.operator(ctx, types.StringNull())
	if err != nil {
		resp.Diagnostics.AddError("Cannot verify Hub user for allow-list create", err.Error())
		return
	}
	index, err := r.entries(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Cannot check invited users before create", err.Error())
		return
	}
	if index.byEmail[email] != "" {
		resp.Diagnostics.AddError("Allow-list entry already exists", "Import the invited-user UUID to manage this entry.")
		return
	}
	body := struct {
		Email string `json:"email"`
	}{Email: email}
	var result allowListEntry
	if err := r.call(ctx, http.MethodPost, allowListRoute, nil, body, &result, http.StatusCreated); err != nil {
		writeError(&resp.Diagnostics, "Cannot create allow-list entry", err)
		return
	}
	if !canonicalUUID.MatchString(result.ID) || result.Email != email {
		writeError(&resp.Diagnostics, "Cannot confirm allow-list create", errors.New("the Hub did not return matching invited-user identity"))
		return
	}
	model := result.model(operator)
	found, err := r.observed(ctx, model)
	if err != nil {
		writeError(&resp.Diagnostics, "Cannot verify allow-list create", err)
		return
	}
	if !found {
		writeError(&resp.Diagnostics, "Cannot verify allow-list create", errors.New("the Hub did not list the created invited user"))
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, model)...)
}

func (r *allowListResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var prior allowListModel
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() || !checkAllowListState(prior, &resp.Diagnostics) {
		return
	}
	found, err := r.observed(ctx, prior)
	if err != nil {
		resp.Diagnostics.AddError("Cannot refresh allow-list entry", err.Error())
	} else if !found {
		resp.State.RemoveResource(ctx)
	}
}

func (r *allowListResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, prior allowListModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() || !checkAllowListState(prior, &resp.Diagnostics) {
		return
	}
	if !plan.Email.Equal(prior.Email) {
		resp.Diagnostics.AddError("Cannot update allow-list email", "Changing email requires replacement.")
		return
	}
	found, err := r.observed(ctx, prior)
	if err != nil {
		resp.Diagnostics.AddError("Cannot verify allow-list entry", err.Error())
	} else if !found {
		resp.Diagnostics.AddError("Allow-list entry is absent", "Refresh and plan again before managing this entry.")
	} else {
		resp.Diagnostics.Append(resp.State.Set(ctx, prior)...)
	}
}

func (r *allowListResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var prior allowListModel
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() || !checkAllowListState(prior, &resp.Diagnostics) {
		return
	}
	found, err := r.observed(ctx, prior)
	if err != nil {
		resp.Diagnostics.AddError("Cannot verify allow-list entry before removal", err.Error())
		return
	}
	if !found {
		return
	}
	var result struct {
		Status string `json:"status"`
	}
	err = r.call(ctx, http.MethodDelete, []string{"admin", "allow-list", prior.Email.ValueString()}, nil, nil, &result, http.StatusOK)
	if err != nil {
		writeError(&resp.Diagnostics, "Cannot remove allow-list entry", err)
		return
	}
	if result.Status != "removed" {
		writeError(&resp.Diagnostics, "Cannot confirm allow-list removal", errors.New("the Hub did not acknowledge removal"))
		return
	}
	found, err = r.observed(ctx, prior)
	if err != nil {
		writeError(&resp.Diagnostics, "Cannot verify allow-list removal", err)
	} else if found {
		writeError(&resp.Diagnostics, "Cannot verify allow-list removal", errors.New("the Hub still lists the invited user"))
	}
}

func (r *allowListResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if !canonicalUUID.MatchString(req.ID) {
		resp.Diagnostics.AddError("Invalid allow-list import ID", "Use the invited-user UUID, not an email address or invite code.")
		return
	}
	operator, err := r.operator(ctx, types.StringNull())
	if err != nil {
		resp.Diagnostics.AddError("Cannot verify Hub user for allow-list import", err.Error())
		return
	}
	index, err := r.entries(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Cannot import allow-list entry", err.Error())
		return
	}
	entry, found := index.byID[req.ID]
	if !found || !validAllowListEmail(entry.Email) {
		resp.Diagnostics.AddError("Cannot import allow-list entry", "The Hub did not list this UUID with a supported canonical email address.")
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, entry.model(operator))...)
}

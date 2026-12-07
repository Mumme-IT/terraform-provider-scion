package catalog

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"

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

// NewTemplateResource returns the template resource.
func NewTemplateResource() resource.Resource {
	return &metadataResource{kind: templateKind}
}

// NewHarnessConfigResource returns the harness config resource.
func NewHarnessConfigResource() resource.Resource {
	return &metadataResource{kind: harnessConfigKind}
}

type metadataResource struct {
	kind   catalogKind
	client *hub.Client
}

var (
	_ resource.ResourceWithConfigure      = (*metadataResource)(nil)
	_ resource.ResourceWithImportState    = (*metadataResource)(nil)
	_ resource.ResourceWithValidateConfig = (*metadataResource)(nil)
)

type scopeFields struct {
	Scope   types.String `tfsdk:"scope"`
	ScopeID types.String `tfsdk:"scope_id"`
}

func (s scopeFields) catalogScope() catalogScope {
	return catalogScope{s.Scope.ValueString(), s.ScopeID.ValueString()}
}

func (s scopeFields) unknown() bool {
	return s.Scope.IsUnknown() || s.ScopeID.IsUnknown()
}

type itemFields struct {
	scopeFields
	ID               types.String `tfsdk:"id"`
	ObjectID         types.String `tfsdk:"object_id"`
	Name             types.String `tfsdk:"name"`
	Slug             types.String `tfsdk:"slug"`
	DisplayName      types.String `tfsdk:"display_name"`
	Description      types.String `tfsdk:"description"`
	OwnerID          types.String `tfsdk:"owner_id"`
	Status           types.String `tfsdk:"status"`
	Harness          types.String `tfsdk:"harness"`
	ContentHash      types.String `tfsdk:"content_hash"`
	ContentPublished types.Bool   `tfsdk:"content_published"`
	Manifest         types.List   `tfsdk:"manifest"`
}

type templateModel struct {
	itemFields
	DefaultHarnessConfig types.String `tfsdk:"default_harness_config"`
	BaseTemplate         types.String `tfsdk:"base_template"`
}

type resourceStateFields struct {
	contentFields
	EndpointFingerprint types.String `tfsdk:"endpoint_fingerprint"`
}

type resourceFields struct {
	itemFields
	resourceStateFields
}

type templateResourceModel struct {
	templateModel
	resourceStateFields
}

type harnessResourceModel struct {
	resourceFields
	InitialHarness types.String `tfsdk:"initial_harness"`
}

func (r *metadataResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_" + r.kind.typeName()
}

func (r *metadataResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = configuredClient(req.ProviderData, &resp.Diagnostics)
}

func (r *metadataResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	optionalMetadata := func(description string) schema.StringAttribute {
		return schema.StringAttribute{Optional: true, Computed: true, Description: description}
	}
	replace := []planmodifier.String{stringplanmodifier.RequiresReplace()}
	attrs := map[string]schema.Attribute{
		"id":        schema.StringAttribute{Computed: true, Description: scopedIDDescription},
		"object_id": schema.StringAttribute{Computed: true, Description: "Hub catalog object UUID."},
		"endpoint_fingerprint": schema.StringAttribute{
			Computed: true, Description: "Fingerprint of the Hub API endpoint verified on creation or import. Does not include credentials.",
		},
		"scope":        schema.StringAttribute{Required: true, Description: scopeDescription, PlanModifiers: replace},
		"scope_id":     schema.StringAttribute{Optional: true, Description: scopeIDDescription, PlanModifiers: replace},
		"name":         schema.StringAttribute{Required: true, Description: "Exact catalog object name."},
		"slug":         optionalMetadata("Canonical Hub slug. Omit to use the generated slug on creation and preserve it on update."),
		"display_name": optionalMetadata("Display name. Omit to preserve the value, or use an empty string to clear it."),
		"description":  optionalMetadata("Description. Omit to preserve the value, or use an empty string to clear it."),
		"owner_id":     schema.StringAttribute{Computed: true},
		"status":       schema.StringAttribute{Computed: true, Description: statusDescription},
		"harness":      schema.StringAttribute{Computed: true, Description: "Harness reported by the Hub."},
		"content_hash": schema.StringAttribute{Computed: true, Description: contentHashDescription},
		"content_published": schema.BoolAttribute{
			Computed: true, Description: contentPublishedDescription,
		},
		"manifest": schema.ListNestedAttribute{
			Computed: true, Description: manifestDescription,
			NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
				"path": schema.StringAttribute{Computed: true},
				"hash": schema.StringAttribute{Computed: true},
				"size": schema.Int64Attribute{Computed: true},
				"mode": schema.StringAttribute{Computed: true},
			}},
		},
	}
	for name, attribute := range contentAttributes(attrs["manifest"].(schema.ListNestedAttribute)) {
		attrs[name] = attribute
	}
	description := "Manages " + string(r.kind) + " metadata and optionally the complete content manifest. All updates require a single writer. " +
		"Destroy deletes the catalog entry but retains stored files."
	if r.kind == templateKind {
		attrs["default_harness_config"] = schema.StringAttribute{Computed: true}
		attrs["base_template"] = schema.StringAttribute{Computed: true}
		description += " A metadata-only template stays pending until content is published."
	} else {
		attrs["initial_harness"] = schema.StringAttribute{
			Required: true, PlanModifiers: replace,
			Description: "Harness sent on creation. Changing it replaces the object. Import records the current harness.",
		}
	}
	resp.Schema = schema.Schema{Description: description, Attributes: attrs}
}

const (
	scopedIDDescription         = "Scoped identifier: global/UUID, project/PROJECT_UUID/UUID, or user/USER_UUID/UUID."
	scopeDescription            = "Catalog scope: global, project, or user."
	scopeIDDescription          = "Project UUID or authenticated user UUID. Omit for global scope."
	statusDescription           = "Hub lifecycle status: pending, active, or archived."
	manifestDescription         = "File metadata from the Hub, sorted by path. Does not read file contents."
	contentHashDescription      = "Hub content fingerprint for the manifest, empty if the Hub reports none."
	contentPublishedDescription = "True when the Hub reports active status and a content hash."
)

func (r *metadataResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	model, harness := r.load(ctx, req.Config.Get, &resp.Diagnostics)
	if !resp.Diagnostics.HasError() {
		r.validate(model, harness, &resp.Diagnostics)
	}
}

func (r *metadataResource) validate(model resourceFields, harness types.String, diags *diag.Diagnostics) {
	validateScope(model.scopeFields, diags)
	if !model.Name.IsUnknown() && !validName(model.Name.ValueString()) {
		diags.AddAttributeError(path.Root("name"), "Invalid Catalog Name", "Use a nonempty single path component as the name.")
	}
	slug := model.Slug.ValueString()
	if !model.Slug.IsUnknown() && !model.Slug.IsNull() && (len(slug) > 63 || !slugPattern.MatchString(slug)) {
		diags.AddAttributeError(path.Root("slug"), "Invalid Catalog Slug", "Use up to 63 lowercase ASCII letters, digits, and single hyphens between words.")
	}
	if r.kind == harnessConfigKind && !harness.IsUnknown() && harness.ValueString() == "" {
		diags.AddAttributeError(path.Root("initial_harness"), "Missing Initial Harness", "Supply the harness to use at creation.")
	}
	model.contentFields.validate(diags)
}

func validateScope(fields scopeFields, diags *diag.Diagnostics) {
	if !fields.unknown() {
		if fields.Scope.ValueString() == "global" && !fields.ScopeID.IsNull() {
			diags.AddAttributeError(path.Root("scope_id"), "Invalid Catalog Scope", "Omit scope_id for global scope.")
		} else if err := fields.catalogScope().validate(); err != nil {
			diags.AddAttributeError(path.Root("scope"), "Invalid Catalog Scope", err.Error()+".")
		}
	}
}

// load reads the common attributes while keeping family-specific schema fields
// out of resources that cannot populate them.
func (r *metadataResource) load(ctx context.Context, get func(context.Context, any) diag.Diagnostics, diags *diag.Diagnostics) (resourceFields, types.String) {
	if r.kind == templateKind {
		var model templateResourceModel
		diags.Append(get(ctx, &model)...)
		return resourceFields{model.itemFields, model.resourceStateFields}, types.StringNull()
	}
	var model harnessResourceModel
	diags.Append(get(ctx, &model)...)
	return model.resourceFields, model.InitialHarness
}

func (r *metadataResource) save(ctx context.Context, state *tfsdk.State, item catalogItem, initialHarness types.String, stored resourceStateFields, diags *diag.Diagnostics) {
	fields, manifestDiags := item.fields(ctx, r.kind)
	diags.Append(manifestDiags...)
	stored.ManagedFiles = types.ListNull(manifestElementType)
	if !stored.ContentFiles.IsNull() && item.publishedManifest(item.Files) {
		stored.ManagedFiles = fields.Manifest
	}
	stored.NeedsRecovery = types.BoolValue(stored.NeedsRecovery.ValueBool())
	if diags.HasError() {
		return
	}
	if r.kind == templateKind {
		diags.Append(state.Set(ctx, templateResourceModel{
			templateModel: templateModel{
				itemFields: fields, DefaultHarnessConfig: types.StringValue(item.DefaultHarnessConfig),
				BaseTemplate: types.StringValue(item.BaseTemplate),
			},
			resourceStateFields: stored,
		})...)
	} else {
		diags.Append(state.Set(ctx, harnessResourceModel{resourceFields{fields, stored}, initialHarness})...)
	}
}

func (model itemFields) catalogID() (catalogID, error) {
	id, err := parseCatalogID(model.ID.ValueString())
	if err != nil || id.scope != model.catalogScope() || id.object != model.ObjectID.ValueString() {
		return catalogID{}, errors.New("state catalog ID does not match the stored scope and object UUID")
	}
	return id, nil
}

func (model itemFields) metadata() metadataFields {
	return metadataFields{
		Name: model.Name.ValueString(), Slug: model.Slug.ValueString(),
		DisplayName: model.DisplayName.ValueString(), Description: model.Description.ValueString(),
	}
}

func (item catalogItem) fields(ctx context.Context, kind catalogKind) (itemFields, diag.Diagnostics) {
	id := item.catalogID(kind)
	scopeID := types.StringNull()
	if id.scope.id != "" {
		scopeID = types.StringValue(id.scope.id)
	}
	var diags diag.Diagnostics
	manifest := manifestList(ctx, item.Files, &diags)
	return itemFields{
		scopeFields: scopeFields{types.StringValue(id.scope.kind), scopeID},
		ID:          types.StringValue(id.String()), ObjectID: types.StringValue(id.object),
		Name: types.StringValue(item.Name), Slug: types.StringValue(item.Slug),
		DisplayName: types.StringValue(item.DisplayName), Description: types.StringValue(item.Description),
		OwnerID: types.StringValue(item.OwnerID), Status: types.StringValue(item.Status),
		Harness: types.StringValue(item.Harness), ContentHash: types.StringValue(item.ContentHash),
		ContentPublished: types.BoolValue(item.Status == "active" && item.ContentHash != ""), Manifest: manifest,
	}, diags
}

func (r *metadataResource) checkedID(ctx context.Context, model resourceFields, write bool, diags *diag.Diagnostics) (catalogID, bool) {
	if diags.HasError() {
		return catalogID{}, false
	}
	storedEndpoint := model.EndpointFingerprint.ValueString()
	if storedEndpoint == "" {
		diags.AddError("Catalog Hub Endpoint Missing",
			"State has no verified Hub endpoint. Verify the original Hub and scoped object ID, then remove the state binding and import that object from the original Hub.")
		return catalogID{}, false
	}
	if r.client == nil {
		diags.AddError("Missing Hub Client", "Provider configuration did not supply a Hub client.")
		return catalogID{}, false
	}
	if storedEndpoint != r.client.EndpointFingerprint() {
		diags.AddError("Catalog Hub Endpoint Mismatch",
			"The configured Hub API endpoint does not match the endpoint verified for this resource. Restore the original endpoint before continuing.")
		return catalogID{}, false
	}
	id, err := model.catalogID()
	if err != nil {
		diags.AddError("Invalid Catalog State", err.Error()+".")
		return catalogID{}, false
	}
	if err := verifyScope(ctx, r.client, id.scope, write); err != nil {
		catalogError(diags, "Verify scope for", r.kind, id.scope, err)
		return catalogID{}, false
	}
	return id, true
}

func (r *metadataResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	model, harness := r.load(ctx, req.Plan.Get, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	r.validate(model, harness, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	files := model.applyManifest(ctx, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	scope := model.catalogScope()
	if err := verifyScope(ctx, r.client, scope, true); err != nil {
		catalogError(&resp.Diagnostics, "Verify scope for", r.kind, scope, err)
		return
	}
	input := createRequest{model.metadata(), scope.kind, scope.id, harness.ValueString()}
	var result struct {
		Template      catalogItem `json:"template"`
		HarnessConfig catalogItem `json:"harnessConfig"`
	}
	err := request(ctx, r.client, hub.Request{
		Method: http.MethodPost, Segments: []string{r.kind.collection()}, Body: input,
	}, &result, http.StatusCreated)
	if err != nil {
		var failure *hub.APIError
		if len(files) > 0 && errors.As(err, &failure) && failure.StatusCode == http.StatusConflict {
			err = fmt.Errorf("Hub rejected catalog creation: %w. If a previous apply retained the entry, untaint it and plan again. To manage an untracked entry, import its scoped ID and explicitly assume content ownership", failure)
		}
		catalogError(&resp.Diagnostics, "Create", r.kind, scope, err)
		return
	}
	created := result.Template
	if r.kind == harnessConfigKind {
		created = result.HarnessConfig
	}
	id := catalogID{scope, created.ID}
	if !uuidPattern.MatchString(id.object) || created.catalogID(r.kind) != id {
		catalogError(&resp.Diagnostics, "Verify creation of", r.kind, scope, errors.New("Hub did not return the new object UUID in the requested scope"))
		return
	}
	model.EndpointFingerprint = types.StringValue(r.client.EndpointFingerprint())
	api := catalogAPI{r.client, r.kind}
	item, err := api.read(ctx, id)
	if err == nil {
		err = checkWriteResult(item, input.metadataFields, input.Slug == "")
	}
	if err != nil {
		if len(files) > 0 && created.validate(r.kind, scope, id.object) == nil {
			model.NeedsRecovery = types.BoolValue(true)
			r.save(ctx, &resp.State, created, harness, model.resourceStateFields, &resp.Diagnostics)
		}
		catalogError(&resp.Diagnostics, "Verify creation of", r.kind, scope, fmt.Errorf("%w; use import ID %s to recover the existing entry", err, id))
		return
	}
	if len(files) > 0 {
		published, err := api.publish(ctx, id, item, files, model.contentFields)
		if err != nil {
			model.NeedsRecovery = types.BoolValue(true)
			r.save(ctx, &resp.State, item, harness, model.resourceStateFields, &resp.Diagnostics)
			catalogError(&resp.Diagnostics, "Publish", r.kind, scope, fmt.Errorf("%w; Terraform retained %s. Untaint the resource and plan again to resume with the same object", err, id))
			return
		}
		item = published
	}
	r.save(ctx, &resp.State, item, harness, model.resourceStateFields, &resp.Diagnostics)
}

func (r *metadataResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	model, harness := r.load(ctx, req.State.Get, &resp.Diagnostics)
	id, ok := r.checkedID(ctx, model, false, &resp.Diagnostics)
	if !ok {
		return
	}
	item, err := (catalogAPI{r.client, r.kind}).read(ctx, id)
	if err != nil {
		catalogError(&resp.Diagnostics, "Read", r.kind, id.scope, err)
		return
	}
	r.save(ctx, &resp.State, item, harness, model.resourceStateFields, &resp.Diagnostics)
}

func (r *metadataResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	prior, harness := r.load(ctx, req.State.Get, &resp.Diagnostics)
	model, _ := r.load(ctx, req.Plan.Get, &resp.Diagnostics)
	id, ok := r.checkedID(ctx, prior, true, &resp.Diagnostics)
	if !ok {
		return
	}
	r.validate(model, harness, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if id.scope != model.catalogScope() {
		catalogError(&resp.Diagnostics, "Update", r.kind, id.scope, errors.New("cannot update an object outside its stored scope"))
		return
	}
	files := model.applyManifest(ctx, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	api := catalogAPI{r.client, r.kind}
	item, err := api.read(ctx, id)
	if err != nil {
		catalogError(&resp.Diagnostics, "Read before updating", r.kind, id.scope, err)
		return
	}
	if item.metadataFields != prior.metadata() {
		catalogError(&resp.Diagnostics, "Update", r.kind, id.scope, errors.New("Hub metadata changed after planning; refresh and plan again"))
		return
	}
	if len(files) > 0 {
		if !item.contentMatchesState(ctx, prior.itemFields, &resp.Diagnostics) {
			catalogError(&resp.Diagnostics, "Update", r.kind, id.scope, errors.New("Hub content changed after planning; refresh and plan again"))
			return
		}
		if err := model.checkTakeover(prior, item); err != nil {
			catalogError(&resp.Diagnostics, "Update", r.kind, id.scope, err)
			return
		}
	}
	desired := model.metadata()
	if model.Slug.IsUnknown() || model.Slug.IsNull() {
		desired.Slug = item.Slug
	}
	if model.DisplayName.IsUnknown() || model.DisplayName.IsNull() {
		desired.DisplayName = item.DisplayName
	}
	if model.Description.IsUnknown() || model.Description.IsNull() {
		desired.Description = item.Description
	}
	if desired != item.metadataFields {
		err = request(ctx, r.client, hub.Request{
			Method: http.MethodPut, Segments: []string{r.kind.collection(), id.object}, Body: desired,
		}, nil, http.StatusOK)
		if err == nil {
			item, err = api.read(ctx, id)
		}
		if err == nil {
			err = checkWriteResult(item, desired, false)
		}
		if err != nil {
			catalogError(&resp.Diagnostics, "Update", r.kind, id.scope, err)
			return
		}
	}
	if len(files) > 0 {
		// Metadata may already have changed successfully. Preserve that readback
		// but do not record a content takeover until publication succeeds.
		r.save(ctx, &resp.State, item, harness, prior.resourceStateFields, &resp.Diagnostics)
		if !item.contentMatchesState(ctx, prior.itemFields, &resp.Diagnostics) {
			catalogError(&resp.Diagnostics, "Publish", r.kind, id.scope, errors.New("Hub content changed during the metadata update; refresh and plan again"))
			return
		}
		if !item.publishedManifest(files) {
			published, err := api.publish(ctx, id, item, files, model.contentFields)
			if err != nil {
				catalogError(&resp.Diagnostics, "Publish", r.kind, id.scope, err)
				return
			}
			item = published
		}
	}
	model.NeedsRecovery = types.BoolValue(false)
	model.EndpointFingerprint = prior.EndpointFingerprint
	r.save(ctx, &resp.State, item, harness, model.resourceStateFields, &resp.Diagnostics)
}

func checkWriteResult(item catalogItem, expected metadataFields, generatedSlug bool) error {
	if generatedSlug {
		expected.Slug = item.Slug
	}
	if item.metadataFields != expected {
		return errors.New("Hub readback does not match the requested metadata")
	}
	return nil
}

func (r *metadataResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	model, _ := r.load(ctx, req.State.Get, &resp.Diagnostics)
	checkContentRecovery(model.NeedsRecovery, &resp.Diagnostics)
	id, ok := r.checkedID(ctx, model, true, &resp.Diagnostics)
	if !ok {
		return
	}
	if _, err := (catalogAPI{r.client, r.kind}).read(ctx, id); err != nil {
		catalogError(&resp.Diagnostics, "Read before deleting", r.kind, id.scope, err)
		return
	}
	err := request(ctx, r.client, hub.Request{
		Method: http.MethodDelete, Segments: []string{r.kind.collection(), id.object},
		Query: url.Values{"deleteFiles": {"false"}},
	}, nil, http.StatusNoContent)
	if err != nil {
		catalogError(&resp.Diagnostics, "Delete", r.kind, id.scope, err)
	}
}

func (r *metadataResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	id, err := parseCatalogID(req.ID)
	if err != nil {
		resp.Diagnostics.AddError("Invalid Catalog Import ID", err.Error()+".")
		return
	}
	if err = verifyScope(ctx, r.client, id.scope, false); err != nil {
		catalogError(&resp.Diagnostics, "Verify scope for importing", r.kind, id.scope, err)
		return
	}
	item, err := (catalogAPI{r.client, r.kind}).read(ctx, id)
	if err != nil {
		catalogError(&resp.Diagnostics, "Import", r.kind, id.scope, err)
		return
	}
	r.save(ctx, &resp.State, item, types.StringValue(item.Harness), resourceStateFields{
		EndpointFingerprint: types.StringValue(r.client.EndpointFingerprint()),
		contentFields:       contentFields{ContentFiles: types.MapNull(types.StringType)},
	}, &resp.Diagnostics)
}

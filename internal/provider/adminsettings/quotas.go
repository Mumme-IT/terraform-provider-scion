package adminsettings

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const (
	quotaName = "quotas"
	quotaID   = "hub/quotas"
	quotaKey  = "enforce_broker_quotas"
	quotaPath = "quotas.enforce_broker_quotas"
)

// NewServerConfigSectionResource returns the resource for the one writable settings section.
func NewServerConfigSectionResource() resource.Resource { return &quotaResource{} }

type quotaResource struct{ resourceConnection }

var _ resource.ResourceWithImportState = (*quotaResource)(nil)

type quotaModel struct {
	ID       types.String `tfsdk:"id"`
	Name     types.String `tfsdk:"name"`
	Enforce  types.Bool   `tfsdk:"enforce_broker_quotas"`
	Revision types.Int64  `tfsdk:"revision"`
	Updated  types.String `tfsdk:"updated_at"`
	resourceBinding
}

func (*quotaResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_server_config_section"
}

func (*quotaResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages only the explicit DB-backed quotas section on the pinned Hub. Import with hub/quotas. Destroy deletes only that section row and restores the Hub fallback. The reset API has no revision guard: use one writer and serialize all changes to this section. Keep the provider bound to the same Hub and user.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{Computed: true, Description: "Explicit section identity: hub/quotas."},
			"name": schema.StringAttribute{Required: true, Validators: []validator.String{stringRule{
				description: "The only writable section is quotas.", accept: func(value string) bool { return value == quotaName },
			}}},
			"operator_id":           operatorAttribute(),
			"endpoint_fingerprint":  endpointAttribute(),
			"enforce_broker_quotas": schema.BoolAttribute{Required: true, Description: "Explicit value to store in the quotas row."},
			"revision":              schema.Int64Attribute{Computed: true},
			"updated_at":            schema.StringAttribute{Computed: true, Description: "Last row modification timestamp used to guard against revision reuse."},
		},
	}
}

func (m quotaModel) validConfig() bool {
	return m.Name.ValueString() == quotaName && !m.Enforce.IsNull() && !m.Enforce.IsUnknown()
}

func (m quotaModel) validState() bool {
	updated, err := time.Parse(time.RFC3339Nano, m.Updated.ValueString())
	return m.validConfig() && m.ID.ValueString() == quotaID && canonicalUUID.MatchString(m.Operator.ValueString()) &&
		m.Revision.ValueInt64() > 0 && err == nil && !updated.IsZero()
}

func checkQuotaConfig(m quotaModel, diags *diag.Diagnostics) bool {
	if !m.validConfig() {
		diags.AddError("Invalid server settings resource configuration", "Set name to quotas and provide enforce_broker_quotas.")
		return false
	}
	return true
}

func checkQuotaState(m quotaModel, diags *diag.Diagnostics) bool {
	if !m.validState() {
		diags.AddError("Invalid quota section state", "Expected hub/quotas, a Hub user UUID, an explicit value, a positive revision and a row timestamp.")
		return false
	}
	return true
}

type quotaSnapshot struct {
	meta  sectionMetadata
	value *bool
}

func (q quotaSnapshot) model(binding resourceBinding) quotaModel {
	return quotaModel{
		ID: types.StringValue(quotaID), Name: types.StringValue(quotaName), resourceBinding: binding,
		Enforce: types.BoolPointerValue(q.value), Revision: types.Int64Value(q.meta.Revision),
		Updated: types.StringValue(q.meta.UpdatedAt.UTC().Format(time.RFC3339Nano)),
	}
}

func (r *quotaResource) readQuota(ctx context.Context) (quotaSnapshot, error) {
	snapshot, err := r.serverConfig(ctx)
	if err != nil {
		return quotaSnapshot{}, err
	}
	meta := snapshot.Metadata[quotaName]
	if snapshot.Tier != "db" || !meta.valid() {
		return quotaSnapshot{}, errors.New("the Hub did not report verified DB-backed quota provenance")
	}
	if slices.Contains(snapshot.EnvOverrides, quotaPath) {
		return quotaSnapshot{}, errors.New("an environment override obscures the stored quota value")
	}
	if meta.Source == "db" && (!meta.managed() || meta.UpdatedAt.IsZero() || snapshot.Quotas.EnforceBrokerQuotas == nil) {
		return quotaSnapshot{}, errors.New("the quota row is seeded or has no verifiable managed value")
	}
	return quotaSnapshot{meta: meta, value: snapshot.Quotas.EnforceBrokerQuotas}, nil
}

func (r *quotaResource) verifyQuotaShape(ctx context.Context) error {
	var body struct {
		Sections map[string]struct {
			Paths           []string `json:"koanf_paths"`
			RestartRequired []string `json:"restart_required"`
			Schema          struct {
				Type                 string `json:"type"`
				AdditionalProperties *bool  `json:"additionalProperties"`
				Properties           map[string]struct {
					Type string `json:"type"`
				} `json:"properties"`
			} `json:"schema"`
		} `json:"sections"`
	}
	if err := r.get(ctx, schemaRoute, &body); err != nil {
		return err
	}
	section := body.Sections[quotaName]
	shape := section.Schema
	if shape.Type != "object" || shape.AdditionalProperties == nil || *shape.AdditionalProperties ||
		len(shape.Properties) != 1 || shape.Properties[quotaKey].Type != "boolean" ||
		!slices.Equal(section.Paths, []string{quotaPath}) || len(section.RestartRequired) != 0 {
		return errors.New("the Hub quota schema does not match the supported single-boolean section")
	}
	return nil
}

func (r *quotaResource) saveQuota(ctx context.Context, value bool, revision int64) (quotaSnapshot, error) {
	body := struct {
		Quotas    quotaFields      `json:"quotas"`
		Revisions map[string]int64 `json:"expected_revisions"`
	}{Quotas: quotaFields{EnforceBrokerQuotas: &value}, Revisions: map[string]int64{quotaName: revision}}
	var result struct {
		Status string `json:"status"`
		Reload *struct {
			Applied         []string `json:"applied"`
			RequiresRestart []string `json:"requires_restart"`
			PendingRestart  []string `json:"pending_restart"`
			Skipped         []struct {
				Key string `json:"key"`
			} `json:"skipped"`
		} `json:"reload"`
	}
	if err := r.call(ctx, http.MethodPut, configRoute, nil, body, &result, http.StatusOK); err != nil {
		return quotaSnapshot{}, err
	}
	if result.Status != "saved" || result.Reload == nil || !slices.Equal(result.Reload.Applied, []string{quotaName}) ||
		len(result.Reload.RequiresRestart) != 0 || len(result.Reload.PendingRestart) != 0 || len(result.Reload.Skipped) != 0 {
		return quotaSnapshot{}, errors.New("the Hub did not confirm a live quota save")
	}
	current, err := r.readQuota(ctx)
	if err != nil {
		return quotaSnapshot{}, err
	}
	if !current.meta.managed() || current.meta.Revision != revision+1 || *current.value != value {
		return quotaSnapshot{}, errors.New("readback did not confirm the requested managed quota value at the next revision")
	}
	return current, nil
}

func (r *quotaResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan quotaModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() || !checkQuotaConfig(plan, &resp.Diagnostics) {
		return
	}
	binding, err := r.bind(ctx, nil)
	if err != nil {
		resp.Diagnostics.AddError("Cannot verify Hub user for quota create", err.Error())
		return
	}
	if err := r.verifyQuotaShape(ctx); err != nil {
		resp.Diagnostics.AddError("Cannot verify quota schema", err.Error())
		return
	}
	current, err := r.readQuota(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Cannot check quota section before create", err.Error())
		return
	}
	if current.meta.managed() {
		resp.Diagnostics.AddError("Quota section already exists", "Import hub/quotas to manage the stored section.")
		return
	}
	current, err = r.saveQuota(ctx, plan.Enforce.ValueBool(), 0)
	if err != nil {
		writeError(&resp.Diagnostics, "Cannot create quota section", err)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, current.model(binding))...)
}

func (r *quotaResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var prior quotaModel
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() || !checkQuotaState(prior, &resp.Diagnostics) {
		return
	}
	if _, err := r.bind(ctx, &prior.resourceBinding); err != nil {
		resp.Diagnostics.AddError("Cannot verify Hub user for quota refresh", err.Error())
		return
	}
	current, err := r.readQuota(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Cannot refresh quota section", err.Error())
		return
	}
	if !current.meta.managed() {
		resp.State.RemoveResource(ctx)
		return
	}
	model := current.model(prior.resourceBinding)
	if current.meta.Revision < prior.Revision.ValueInt64() ||
		(model.Revision.Equal(prior.Revision) && model != prior) {
		resp.Diagnostics.AddError("Stale or inconsistent quota revision", "Verify the Hub and refresh against a current replica.")
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, model)...)
}

func (r *quotaResource) checkPrior(ctx context.Context, prior quotaModel) (quotaSnapshot, error) {
	if _, err := r.bind(ctx, &prior.resourceBinding); err != nil {
		return quotaSnapshot{}, err
	}
	if err := r.verifyQuotaShape(ctx); err != nil {
		return quotaSnapshot{}, err
	}
	current, err := r.readQuota(ctx)
	if err != nil {
		return quotaSnapshot{}, err
	}
	if current.meta.managed() && current.model(prior.resourceBinding) != prior {
		return quotaSnapshot{}, errors.New("the quota row changed since the prior state; refresh and plan again")
	}
	return current, nil
}

func (r *quotaResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, prior quotaModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() || !checkQuotaConfig(plan, &resp.Diagnostics) || !checkQuotaState(prior, &resp.Diagnostics) {
		return
	}
	current, err := r.checkPrior(ctx, prior)
	if err != nil {
		resp.Diagnostics.AddError("Cannot verify quota section before update", err.Error())
		return
	}
	if !current.meta.managed() {
		resp.Diagnostics.AddError("Quota section no longer exists", "Refresh and plan again before writing.")
		return
	}
	if plan.Enforce.Equal(prior.Enforce) {
		resp.Diagnostics.Append(resp.State.Set(ctx, prior)...)
		return
	}
	current, err = r.saveQuota(ctx, plan.Enforce.ValueBool(), prior.Revision.ValueInt64())
	if err != nil {
		writeError(&resp.Diagnostics, "Cannot update quota section", err)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, current.model(prior.resourceBinding))...)
}

func (r *quotaResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var prior quotaModel
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() || !checkQuotaState(prior, &resp.Diagnostics) {
		return
	}
	current, err := r.checkPrior(ctx, prior)
	if err != nil {
		resp.Diagnostics.AddError("Cannot verify quota section before reset", err.Error())
		return
	}
	if !current.meta.managed() {
		return
	}
	var result struct {
		Reset   bool   `json:"reset"`
		Section string `json:"section"`
	}
	err = r.call(ctx, http.MethodDelete, []string{"admin", "server-config", "sections", quotaName}, nil, nil, &result, http.StatusOK)
	if err != nil {
		writeError(&resp.Diagnostics, "Cannot reset quota section", err)
		return
	}
	if !result.Reset || result.Section != quotaName {
		writeError(&resp.Diagnostics, "Cannot confirm quota reset", errors.New("the Hub did not acknowledge a quotas-only reset"))
		return
	}
	current, err = r.readQuota(ctx)
	if err != nil {
		writeError(&resp.Diagnostics, "Cannot verify quota reset", err)
	} else if current.meta.managed() {
		writeError(&resp.Diagnostics, "Cannot verify quota reset", errors.New("the Hub still reports a stored quota row"))
	}
}

func (r *quotaResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if req.ID != quotaID {
		resp.Diagnostics.AddError("Invalid server settings import ID", "Use hub/quotas. Other sections are read-only here.")
		return
	}
	binding, err := r.bind(ctx, nil)
	if err != nil {
		resp.Diagnostics.AddError("Cannot verify Hub user for quota import", err.Error())
		return
	}
	if err := r.verifyQuotaShape(ctx); err != nil {
		resp.Diagnostics.AddError("Cannot verify quota schema", err.Error())
		return
	}
	current, err := r.readQuota(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Cannot import quota section", err.Error())
		return
	}
	if !current.meta.managed() {
		resp.Diagnostics.AddError("No managed quota section to import", "The Hub reports only a fallback value.")
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, current.model(binding))...)
}

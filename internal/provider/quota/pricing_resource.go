package quota

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type pricingState struct {
	ID               types.String `tfsdk:"id"`
	UpdatedAt        types.String `tfsdk:"updated_at"`
	ScopeFingerprint types.String `tfsdk:"scope_fingerprint"`
}

type pricingRecord struct {
	ID        string    `json:"id"`
	UpdatedAt time.Time `json:"updated_at"`
	Notes     string    `json:"notes,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	CreatedBy string    `json:"created_by,omitempty"`
}

type pricingResource[M comparable] struct {
	client     *hub.Client
	kind       string
	name       string
	attributes map[string]schema.Attribute
	metadata   func(*M) *pricingState
	payload    func(M, string) (any, error)
	decode     func(json.RawMessage, M) (M, pricingRecord, error)
}

func (r *pricingResource[M]) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_pricing_" + r.name
}

func (r *pricingResource[M]) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	attrs := map[string]schema.Attribute{
		"id": schema.StringAttribute{Computed: true, Description: "Hub UUID. Use this UUID for import.",
			PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
		"updated_at": schema.StringAttribute{Computed: true, Description: "Hub revision timestamp."},
		"scope_fingerprint": schema.StringAttribute{
			Computed: true, Description: "Binds the resource to the Hub HTTPS namespace, reported Hub ID, and Hub user.",
			PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
		},
	}
	for name, attribute := range r.attributes {
		attrs[name] = attribute
	}
	resp.Schema = schema.Schema{
		Description: "Manages one operator pricing " + r.name + " with tokenomics.pricing enabled. " +
			"Use a Hub-scoped user credential and a stable Hub ID. Manage each item in only one Terraform state.",
		Attributes: attrs,
	}
}

func (r *pricingResource[M]) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData != nil {
		r.client = configureClient(req.ProviderData, &resp.Diagnostics)
	}
}

func (r *pricingResource[M]) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan M
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	body, err := r.payload(plan, "")
	if err != nil {
		resp.Diagnostics.AddError(r.failure("create"), err.Error())
		return
	}
	scope, err := r.scope(ctx, "")
	if err != nil {
		resp.Diagnostics.AddError(r.failure("create"), err.Error())
		return
	}
	next, err := r.row(ctx, http.MethodPost, "", scope, nil, body, plan)
	if err != nil {
		writeError(&resp.Diagnostics, r.failure("create"), http.MethodPost, err)
		return
	}
	if !r.matchesPlan(next, plan) {
		id := r.metadata(&next).ID.ValueString()
		resp.Diagnostics.AddError(r.failure("create"), fmt.Sprintf(
			"Hub item %s was created, but its settings differ from the plan. Verify the item before importing it explicitly.", id))
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &next)...)
}

func (r *pricingResource[M]) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state M
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	meta := *r.metadata(&state)
	if meta.ScopeFingerprint.ValueString() == "" {
		resp.Diagnostics.AddError(r.failure("refresh"), "State has no verified Hub and user binding. Re-import the item in its original scope.")
		return
	}
	scope, err := r.scope(ctx, meta.ScopeFingerprint.ValueString())
	if err != nil {
		resp.Diagnostics.AddError(r.failure("refresh"), err.Error())
		return
	}
	next, err := r.row(ctx, http.MethodGet, meta.ID.ValueString(), scope, nil, nil, state)
	switch {
	case pricingAbsent(err):
		resp.State.RemoveResource(ctx)
	case err != nil:
		resp.Diagnostics.AddError(r.failure("refresh"), err.Error())
	default:
		resp.Diagnostics.Append(resp.State.Set(ctx, &next)...)
	}
}

func (r *pricingResource[M]) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if !validID(req.ID) {
		resp.Diagnostics.AddError(r.failure("import"), "Use one canonical pricing item UUID.")
		return
	}
	scope, err := r.scope(ctx, "")
	if err != nil {
		resp.Diagnostics.AddError(r.failure("import"), err.Error())
		return
	}
	var zero M
	next, err := r.row(ctx, http.MethodGet, req.ID, scope, nil, nil, zero)
	if err != nil {
		resp.Diagnostics.AddError(r.failure("import"), err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &next)...)
}

func (r *pricingResource[M]) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var state, plan M
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	meta := *r.metadata(&state)
	scope, current, at, err := r.preflight(ctx, meta)
	if err != nil {
		resp.Diagnostics.AddError(r.failure("update"), err.Error())
		return
	}
	// PUT replaces notes on the server. Keep the opaque note from this exact
	// revision without storing it in Terraform or logging it.
	if len(current.Notes) > 2000 || current.Notes != strings.TrimSpace(current.Notes) {
		resp.Diagnostics.AddError(r.failure("update"), "The current operator note cannot be preserved by this Hub's update contract.")
		return
	}
	body, err := r.payload(plan, current.Notes)
	if err != nil {
		resp.Diagnostics.AddError(r.failure("update"), err.Error())
		return
	}
	next, err := r.row(ctx, http.MethodPut, meta.ID.ValueString(), scope, &at, body, plan)
	if err == nil && !r.matchesPlan(next, plan) {
		err = errors.New("Hub update response does not match the planned pricing settings")
	}
	if err != nil {
		pricingWriteError(&resp.Diagnostics, r.failure("update"), http.MethodPut, err)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &next)...)
}

func (r *pricingResource[M]) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state M
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	meta := *r.metadata(&state)
	_, _, at, err := r.preflight(ctx, meta)
	if pricingAbsent(err) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError(r.failure("delete"), err.Error())
		return
	}
	err = send(ctx, r.client, hub.Request{
		Method: http.MethodDelete, Segments: r.route(meta.ID.ValueString()), PricingIfMatch: &at,
	}, http.StatusNoContent, nil)
	if err != nil {
		pricingWriteError(&resp.Diagnostics, r.failure("delete"), http.MethodDelete, gatedReadError(ctx, r.client, pricingGate, err))
		return
	}
	resp.State.RemoveResource(ctx)
}

func (r *pricingResource[M]) preflight(ctx context.Context, meta pricingState) (string, pricingRecord, time.Time, error) {
	at, err := time.Parse(time.RFC3339Nano, meta.UpdatedAt.ValueString())
	if err != nil || at.IsZero() || meta.ScopeFingerprint.ValueString() == "" {
		return "", pricingRecord{}, time.Time{}, errors.New("state has no verified pricing revision and scope; refresh or re-import before writing")
	}
	scope, err := r.scope(ctx, meta.ScopeFingerprint.ValueString())
	if err != nil {
		return "", pricingRecord{}, time.Time{}, err
	}
	var zero M
	_, current, err := r.exchangeRow(ctx, http.MethodGet, meta.ID.ValueString(), nil, nil, zero)
	if err == nil && !current.UpdatedAt.Equal(at) {
		err = errors.New("the pricing item changed since the last refresh; refresh and review its settings before applying again")
	}
	return scope, current, at, err
}

func (r *pricingResource[M]) exchangeRow(ctx context.Context, method, id string, at *time.Time, body any, prior M) (M, pricingRecord, error) {
	var zero M
	if method != http.MethodPost && !validID(id) {
		return zero, pricingRecord{}, errors.New("pricing item ID must be a canonical UUID")
	}
	expectedStatus := http.StatusOK
	if method == http.MethodPost {
		expectedStatus = http.StatusCreated
	}
	var raw json.RawMessage
	res, err := r.client.Do(ctx, hub.Request{Method: method, Segments: r.route(id), Body: body, PricingIfMatch: at}, &raw)
	if err != nil {
		if pricingAbsent(err) {
			return zero, pricingRecord{}, err
		}
		return zero, pricingRecord{}, gatedReadError(ctx, r.client, pricingGate, err)
	}
	if res.StatusCode != expectedStatus {
		return zero, pricingRecord{}, fmt.Errorf("Hub %s returned HTTP %d; expected HTTP %d", method, res.StatusCode, expectedStatus)
	}
	model, record, err := r.decode(raw, prior)
	if err != nil {
		return zero, pricingRecord{}, err
	}
	if !validID(record.ID) || (id != "" && record.ID != id) ||
		res.PricingETag == nil || !record.UpdatedAt.Equal(*res.PricingETag) ||
		(at != nil && !record.UpdatedAt.After(*at)) {
		return zero, pricingRecord{}, errors.New("Hub did not return the expected pricing item UUID and strong revision")
	}
	return model, record, nil
}

func (r *pricingResource[M]) row(ctx context.Context, method, id, scope string, at *time.Time, body any, prior M) (M, error) {
	next, record, err := r.exchangeRow(ctx, method, id, at, body, prior)
	if err == nil {
		*r.metadata(&next) = pricingState{
			ID: types.StringValue(record.ID), UpdatedAt: types.StringValue(record.UpdatedAt.UTC().Format(time.RFC3339Nano)),
			ScopeFingerprint: types.StringValue(scope),
		}
	}
	return next, err
}

func (r *pricingResource[M]) matchesPlan(next, plan M) bool {
	*r.metadata(&next), *r.metadata(&plan) = pricingState{}, pricingState{}
	return next == plan
}

func (r *pricingResource[M]) scope(ctx context.Context, expected string) (string, error) {
	if r.client == nil {
		return "", errors.New("configure the Scion provider before accessing the Hub")
	}
	ns, err := r.client.ScopeFingerprint(ctx)
	if err != nil {
		return "", fmt.Errorf("cannot verify the Hub: %w", err)
	}
	var user struct {
		ID        string `json:"id"`
		Principal string `json:"principalKind"`
		Kind      string `json:"credentialKind"`
		Scope     string `json:"credentialScope"`
	}
	err = send(ctx, r.client, hub.Request{Method: http.MethodGet, Segments: []string{"auth", "me"}}, http.StatusOK, &user)
	if err != nil {
		return "", fmt.Errorf("cannot verify the Hub user: %w", err)
	}
	if !validID(user.ID) || user.Principal != "user" || user.Scope != "hub" ||
		(user.Kind != "uat" && user.Kind != "interactive") {
		return "", errors.New("the Hub did not confirm a Hub-scoped user credential")
	}
	sum := sha256.Sum256([]byte(ns + "/" + user.ID))
	scope := hex.EncodeToString(sum[:])
	if expected != "" && expected != scope {
		return "", errors.New("the Hub HTTPS namespace, reported Hub ID, or Hub user differs from existing state")
	}
	return scope, nil
}

func (r *pricingResource[M]) route(id string) []string {
	segments := []string{"admin", "pricing", r.kind}
	if id != "" {
		segments = append(segments, id)
	}
	return segments
}

func (r *pricingResource[M]) failure(operation string) string {
	return "Cannot " + operation + " pricing " + r.name
}

func pricingAbsent(err error) bool {
	var apiErr *hub.APIError
	return errors.As(err, &apiErr) && apiErr.PricingItemNotFound
}

func pricingWriteError(diags *diag.Diagnostics, summary, operation string, err error) {
	var apiErr *hub.APIError
	if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusPreconditionFailed && apiErr.Code == "revision_conflict" {
		diags.AddError(summary, err.Error()+". Refresh and review the current item before applying again. The provider did not retry.")
		return
	}
	writeError(diags, summary, operation, err)
}

func decodePricingRecord(raw json.RawMessage, result any) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(result); err != nil {
		return errors.New("Hub pricing response does not match the pinned pricing item schema")
	}
	return nil
}

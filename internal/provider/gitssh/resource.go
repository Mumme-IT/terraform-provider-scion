package gitssh

import (
	"context"
	"errors"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/credentials"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// NewKeyResource returns the project Git SSH key singleton resource.
func NewKeyResource() resource.Resource { return &keyResource{} }

type keyResource struct {
	client *hub.Client
}

var (
	_ resource.ResourceWithConfigure      = (*keyResource)(nil)
	_ resource.ResourceWithImportState    = (*keyResource)(nil)
	_ resource.ResourceWithModifyPlan     = (*keyResource)(nil)
	_ resource.ResourceWithValidateConfig = (*keyResource)(nil)
)

type keyModel struct {
	ID              types.String `tfsdk:"id"`
	Project         types.String `tfsdk:"project_id"`
	Endpoint        types.String `tfsdk:"endpoint_fingerprint"`
	Principal       types.String `tfsdk:"principal_id"`
	Generate        types.Bool   `tfsdk:"generate"`
	PrivateKey      types.String `tfsdk:"private_key_wo"`
	Signal          types.Int64  `tfsdk:"private_key_wo_version"`
	ExpectedVersion types.Int64  `tfsdk:"expected_version"`
	Version         types.Int64  `tfsdk:"remote_version"`
	PublicKey       types.String `tfsdk:"public_key"`
	Fingerprint     types.String `tfsdk:"fingerprint"`
	CreatedAt       types.String `tfsdk:"created_at"`
}

func (*keyResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_project_git_ssh_key"
}

func (*keyResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	value, signal := credentials.WriteOnlyAttributes(
		"Private SSH key supplied only at apply time, preferably from an ephemeral variable. Use this or generate=true for a key write.",
		"Positive, strictly increasing rotation signal for either key source. Supply it at creation; leave it unset after import until the first intentional rotation.",
	)
	resp.Schema = schema.Schema{
		Description: "Manages one project Git SSH key under the git.project_ssh_key experiment. Import by project UUID. " +
			"Known Hosts pins belong to a separate trust decision and must be cleared explicitly before destroying the key. Key DELETE has no server-side CAS.",
		Attributes: map[string]schema.Attribute{
			"id":                     schema.StringAttribute{Computed: true, Description: "Project UUID, the singleton import ID."},
			"project_id":             schema.StringAttribute{Required: true, Description: "Canonical project UUID.", PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()}},
			"endpoint_fingerprint":   schema.StringAttribute{Computed: true, Description: "Non-secret binding to the Hub API base."},
			"principal_id":           schema.StringAttribute{Computed: true, Description: "Authenticated Hub user UUID bound to the resource."},
			"generate":               schema.BoolAttribute{Optional: true, Description: "Generate a new key in the Hub for this write. Mutually exclusive with private_key_wo."},
			"private_key_wo":         value,
			"private_key_wo_version": signal,
			"expected_version":       schema.Int64Attribute{Optional: true, Description: "For key writes: 0 on create, current observed remote_version on rotation. Omit for read-only import. Changing this value alone does not rotate the key."},
			"remote_version":         schema.Int64Attribute{Computed: true, Description: "Current Hub version shared with Known Hosts. May change without a key rotation."},
			"public_key":             schema.StringAttribute{Computed: true, Description: "Public SSH key in OpenSSH format."},
			"fingerprint":            schema.StringAttribute{Computed: true, Description: "SHA-256 fingerprint of the public SSH key."},
			"created_at":             schema.StringAttribute{Computed: true, Description: "Hub creation timestamp; used to detect a recreated singleton."},
		},
	}
}

func (r *keyResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	configure(req.ProviderData, &r.client, &resp.Diagnostics)
}

func (*keyResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var generate types.Bool
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("generate"), &generate)...)
	if generate.ValueBool() && keyInputPresence(req.Config) == configuredInput {
		exclusiveKeySource(&resp.Diagnostics)
	}
}

func (*keyResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() {
		return
	}
	var plan, prior keyModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if !req.State.Raw.IsNull() {
		resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	}
	if resp.Diagnostics.HasError() || plan.Project.IsUnknown() || plan.Signal.IsUnknown() ||
		plan.Generate.IsUnknown() || plan.ExpectedVersion.IsUnknown() {
		return
	}
	var write bool
	if req.State.Raw.IsNull() || plan.Project != prior.Project {
		write = plan.checkCreate(&resp.Diagnostics)
	} else {
		write = plan.checkRotation(prior, &resp.Diagnostics)
	}
	if write && !plan.Generate.ValueBool() && keyInputPresence(req.Config) == absentInput {
		resp.Diagnostics.AddAttributeError(path.Root("private_key_wo"), "Missing SSH key source", "Select exactly one of generate=true or private_key_wo for a key write.")
	}
}

func (r *keyResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan keyModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() || !plan.checkCreate(&resp.Diagnostics) {
		return
	}
	scope, ok := r.scope(ctx, plan, &resp.Diagnostics)
	if !ok {
		return
	}
	// The Hub's create CAS is the existence check. A preliminary 404 is not
	// needed and would not authorize adopting an existing key.
	written, ok := r.write(ctx, plan, req.Config, nil, &resp.Diagnostics)
	if ok {
		plan.setObserved(scope, written)
		resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
	}
}

func (r *keyResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state keyModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	scope, current, ok := r.observe(ctx, state, &resp.Diagnostics)
	if ok {
		state.setObserved(scope, current)
		resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
	}
}

func (r *keyResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var prior, plan keyModel
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	rotate := plan.checkRotation(prior, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	scope, current, ok := r.observe(ctx, prior, &resp.Diagnostics)
	if !ok {
		return
	}
	if rotate {
		if !prior.matchesPlanVersion(current, &resp.Diagnostics) {
			return
		}
		current, ok = r.write(ctx, plan, req.Config, &current, &resp.Diagnostics)
		if !ok {
			return
		}
	}
	plan.setObserved(scope, current)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *keyResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var prior keyModel
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}
	_, current, ok := r.observe(ctx, prior, &resp.Diagnostics)
	if !ok || !prior.matchesPlanVersion(current, &resp.Diagnostics) {
		return
	}
	id := prior.Project.ValueString()
	hosts, err := readHosts(ctx, r.client, id)
	if err != nil {
		resp.Diagnostics.AddError("Cannot verify Known Hosts before key deletion", err.Error())
		return
	}
	if hosts.Version != current.Version || hosts.KnownHosts != "" {
		resp.Diagnostics.AddError("Cannot delete the project Git SSH key", "Known Hosts pins exist or the version changed. Review the current pins and clear them explicitly before deleting the key.")
		return
	}
	// The Hub offers no CAS on DELETE. The checks above cannot exclude a
	// concurrent change between the last read and this request.
	if err := exchange(ctx, r.client, projectRoute(id, "ssh-key", http.MethodDelete, nil), http.StatusNoContent, nil); err != nil {
		resp.Diagnostics.AddError("Cannot confirm project Git SSH key deletion", err.Error()+" Verify the target before retrying.")
	}
}

func (r *keyResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	state := keyModel{Project: types.StringValue(req.ID)}
	scope, current, ok := r.observe(ctx, state, &resp.Diagnostics)
	if ok {
		state.setObserved(scope, current)
		resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
	}
}

func (r *keyResource) scope(ctx context.Context, model keyModel, diagnostics *diag.Diagnostics) (projectScope, bool) {
	scope, err := checkScope(ctx, r.client, model.Project.ValueString(), projectScope{
		endpoint: model.Endpoint.ValueString(), principal: model.Principal.ValueString(),
	})
	if err != nil {
		diagnostics.AddError("Cannot verify project Git SSH key scope", err.Error())
	}
	return scope, err == nil
}

func (r *keyResource) observe(ctx context.Context, state keyModel, diagnostics *diag.Diagnostics) (projectScope, keyMetadata, bool) {
	scope, ok := r.scope(ctx, state, diagnostics)
	if !ok {
		return scope, keyMetadata{}, false
	}
	current, err := readKey(ctx, r.client, state.Project.ValueString())
	if err != nil {
		diagnostics.AddError("Cannot read the project Git SSH key", err.Error()+" Check the project and experiment before changing Terraform ownership.")
		return scope, keyMetadata{}, false
	}
	if !state.CreatedAt.IsNull() && state.CreatedAt.ValueString() != timestamp(current.CreatedAt) {
		diagnostics.AddError("Project Git SSH key was recreated", "The current key has a different creation timestamp. Verify ownership before importing it.")
		return scope, keyMetadata{}, false
	}
	return scope, current, true
}

func (r *keyResource) write(ctx context.Context, plan keyModel, config tfsdk.Config, prior *keyMetadata, diagnostics *diag.Diagnostics) (keyMetadata, bool) {
	body := keyWrite{Generate: plan.Generate.ValueBool(), ExpectedVersion: plan.ExpectedVersion.ValueInt64()}
	if body.Generate {
		if keyInputPresence(config) != absentInput {
			exclusiveKeySource(diagnostics)
			return keyMetadata{}, false
		}
	} else {
		var ok bool
		body.PrivateKey, ok = credentials.ReadWriteOnly(ctx, config, "private_key_wo", diagnostics)
		if !ok {
			return keyMetadata{}, false
		}
		if strings.TrimSpace(body.PrivateKey) == "" || len(body.PrivateKey) > maxSSHInput {
			diagnostics.AddAttributeError(path.Root("private_key_wo"), "Invalid private SSH key input", "Supply a non-blank key no larger than 64 KiB.")
			return keyMetadata{}, false
		}
	}
	id := plan.Project.ValueString()
	status := http.StatusCreated
	if prior != nil {
		status = http.StatusOK
	}
	var written keyMetadata
	err := exchange(ctx, r.client, projectRoute(id, "ssh-key", http.MethodPut, body), status, &written)
	if err == nil {
		err = written.validate(id)
	}
	if err == nil && (written.Version != body.ExpectedVersion+1 || (prior != nil && !written.CreatedAt.Equal(prior.CreatedAt))) {
		err = errors.New("the write response did not confirm the expected key identity and next version")
	}
	if err != nil {
		diagnostics.AddError("Cannot confirm project Git SSH key write", err.Error()+" Verify the target before attempting another write.")
		return keyMetadata{}, false
	}
	actual, err := readKey(ctx, r.client, id)
	if err != nil || !written.equal(actual) {
		diagnostics.AddError("Cannot read back the project Git SSH key write", "The Hub did not confirm the returned public key and version. Verify the target before attempting another write.")
		return keyMetadata{}, false
	}
	return actual, true
}

func (m keyModel) checkCreate(diagnostics *diag.Diagnostics) bool {
	if m.ExpectedVersion.IsNull() || m.ExpectedVersion.IsUnknown() || m.ExpectedVersion.ValueInt64() != 0 {
		diagnostics.AddAttributeError(path.Root("expected_version"), "Create requires expected_version = 0", "Terraform will not adopt or replace an existing key. Import an existing key by project UUID.")
	}
	if m.Signal.ValueInt64() <= 0 {
		diagnostics.AddAttributeError(path.Root("private_key_wo_version"), "Create requires a key write signal", "Supply a positive private_key_wo_version for the first key write.")
	}
	return !diagnostics.HasError()
}

func (m keyModel) checkRotation(prior keyModel, diagnostics *diag.Diagnostics) bool {
	if m.ExpectedVersion.ValueInt64() < 0 {
		diagnostics.AddAttributeError(path.Root("expected_version"), "Invalid expected_version", "Use a non-negative version.")
	}
	if m.Signal == prior.Signal && m.Generate == prior.Generate {
		return false
	}
	if m.Signal.ValueInt64() <= prior.Signal.ValueInt64() {
		diagnostics.AddAttributeError(path.Root("private_key_wo_version"), "Rotation requires a higher key write signal", "Increase private_key_wo_version to rotate the key or change its source.")
	}
	expected := m.ExpectedVersion.ValueInt64()
	if !prior.Version.IsUnknown() && (expected <= 0 || expected == math.MaxInt64 || expected != prior.Version.ValueInt64()) {
		diagnostics.AddAttributeError(path.Root("expected_version"), "Rotation requires the current Hub version", "Set expected_version to the current remote_version, then create a new plan.")
	}
	return !diagnostics.HasError()
}

func (m keyModel) matchesPlanVersion(current keyMetadata, diagnostics *diag.Diagnostics) bool {
	if m.Version.ValueInt64() != current.Version || m.Fingerprint.ValueString() != current.Fingerprint {
		diagnostics.AddError("Project Git SSH key changed since planning", "Refresh and create a new plan before changing the key.")
		return false
	}
	return true
}

func (m *keyModel) setObserved(scope projectScope, current keyMetadata) {
	m.ID = m.Project
	m.Endpoint, m.Principal = types.StringValue(scope.endpoint), types.StringValue(scope.principal)
	m.PublicKey, m.Fingerprint = types.StringValue(current.PublicKey), types.StringValue(current.Fingerprint)
	m.Version, m.CreatedAt = types.Int64Value(current.Version), types.StringValue(timestamp(current.CreatedAt))
	m.PrivateKey = types.StringNull()
}

func timestamp(value time.Time) string { return value.UTC().Format(time.RFC3339Nano) }

func exclusiveKeySource(diagnostics *diag.Diagnostics) {
	diagnostics.AddAttributeError(path.Root("private_key_wo"), "Conflicting SSH key sources", "Select exactly one of generate=true or private_key_wo for a key write.")
}

type inputPresence int

const (
	unknownInput inputPresence = iota
	absentInput
	configuredInput
)

// Inspect presence without converting the write-only value to a Go string.
func keyInputPresence(config tfsdk.Config) inputPresence {
	raw, err := config.Raw.ApplyTerraform5AttributePathStep(tftypes.AttributeName("private_key_wo"))
	input, ok := raw.(tftypes.Value)
	if err != nil || !ok || !input.IsKnown() {
		return unknownInput
	}
	if input.IsNull() {
		return absentInput
	}
	return configuredInput
}

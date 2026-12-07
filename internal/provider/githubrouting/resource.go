package githubrouting

import (
	"context"
	"errors"
	"strconv"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var (
	_ resource.ResourceWithConfigure   = (*repoRouting)(nil)
	_ resource.ResourceWithImportState = (*repoRouting)(nil)
)

// NewRepoRoutingResource returns the resource for one explicit primary route.
func NewRepoRoutingResource() resource.Resource { return &repoRouting{} }

type repoRouting struct{ client *hub.Client }

type routingState struct {
	ID                   types.String `tfsdk:"id"`
	Installation         types.Int64  `tfsdk:"installation_id"`
	Repository           types.String `tfsdk:"repository"`
	Primary              types.String `tfsdk:"primary_project_id"`
	Status               types.String `tfsdk:"routing_status"`
	HubFingerprint       types.String `tfsdk:"hub_fingerprint"`
	PrincipalFingerprint types.String `tfsdk:"principal_fingerprint"`
}

func (s routingState) key() routeKey {
	return routeKey{installation: s.Installation.ValueInt64(), repo: s.Repository.ValueString()}
}

func (*repoRouting) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_github_repo_routing"
}

func (*repoRouting) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages one explicit primary project for a repository under one installation. Does not manage the project installation binding. Use a single writer; the Hub API does not expose a route revision or conditional writes.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{Computed: true, Description: "Canonical ID and import format: installationID/owner/repo."},
			"installation_id": schema.Int64Attribute{
				Required: true, Description: installationHelp, Validators: []validator.Int64{positiveInstallation{}},
				PlanModifiers: []planmodifier.Int64{int64planmodifier.RequiresReplace()},
			},
			"repository": schema.StringAttribute{
				Required: true, Description: repoDescription, Validators: []validator.String{stringCheck{repoDescription, validRepo}},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"primary_project_id": schema.StringAttribute{
				Required: true, Description: projectDescription, Validators: []validator.String{stringCheck{projectDescription, projectUUID.MatchString}},
			},
			"routing_status":        schema.StringAttribute{Computed: true, Description: "The Hub reports ok or stale_primary for an explicit override."},
			"hub_fingerprint":       schema.StringAttribute{Computed: true, Description: "Fingerprint of the Hub API base that owns this route."},
			"principal_fingerprint": schema.StringAttribute{Computed: true, Description: "Fingerprint of the authenticated Hub principal who manages this route."},
		},
	}
}

func (r *repoRouting) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = configureClient(req.ProviderData, &resp.Diagnostics)
}

func (r *repoRouting) scope(ctx context.Context, key routeKey, prior *routingState) (routingState, error) {
	if r.client == nil || !key.valid() {
		return routingState{}, errors.New("a configured Hub and a valid installation and repository are required")
	}
	state := routingState{
		ID:             types.StringValue(key.id()),
		Installation:   types.Int64Value(key.installation),
		Repository:     types.StringValue(key.repo),
		HubFingerprint: types.StringValue(r.client.EndpointFingerprint()),
	}
	if prior != nil && (!state.ID.Equal(prior.ID) || prior.key() != key || !state.HubFingerprint.Equal(prior.HubFingerprint) ||
		!projectUUID.MatchString(prior.Primary.ValueString())) {
		return routingState{}, errors.New("the route or configured Hub differs from the identity recorded in state")
	}
	principal, err := principalFingerprint(ctx, r.client)
	if err != nil {
		return routingState{}, err
	}
	state.PrincipalFingerprint = types.StringValue(principal)
	if prior != nil && !state.PrincipalFingerprint.Equal(prior.PrincipalFingerprint) {
		return routingState{}, errors.New("the authenticated Hub principal differs from the one recorded in state")
	}
	return state, nil
}

func (r *repoRouting) observe(ctx context.Context, key routeKey, prior *routingState) (routingState, bool, error) {
	state, err := r.scope(ctx, key, prior)
	if err != nil {
		return state, false, err
	}
	route, err := readRoute(ctx, r.client, key)
	if err != nil || route.primary == "" {
		return state, false, err
	}
	state.Primary = types.StringValue(route.primary)
	state.Status = types.StringValue(route.entry.Status)
	if prior != nil && !state.Primary.Equal(prior.Primary) {
		return state, true, nil
	}
	if err := r.confirmActivePrimary(ctx, key, route); err != nil {
		return state, false, err
	}
	return state, true, nil
}

func (r *repoRouting) confirmActivePrimary(ctx context.Context, key routeKey, route validatedRoute) error {
	// A stale primary may no longer be in this scope. It is still an explicit
	// override; do not probe that project under a potentially different scope.
	if route.entry.Status != activeRoute {
		return nil
	}
	_, err := (projectScope{project: route.primary, route: key}).confirm(ctx, r.client)
	return err
}

func (r *repoRouting) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan routingState
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if state, ok := r.save(ctx, plan, nil, &resp.Diagnostics); ok {
		resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
	}
}

func (r *repoRouting) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var prior routingState
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}
	state, found, err := r.observe(ctx, prior.key(), &prior)
	switch {
	case err != nil:
		resp.Diagnostics.AddError("Cannot read GitHub primary route", err.Error())
	case !found:
		resp.State.RemoveResource(ctx)
	case !state.Primary.Equal(prior.Primary):
		routeChanged(&resp.Diagnostics)
	default:
		resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
	}
}

func (r *repoRouting) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, prior routingState
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if state, ok := r.save(ctx, plan, &prior, &resp.Diagnostics); ok {
		resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
	}
}

func (r *repoRouting) save(ctx context.Context, plan routingState, prior *routingState, diags *diag.Diagnostics) (routingState, bool) {
	key := plan.key()
	project := plan.Primary.ValueString()
	if !key.valid() || !projectUUID.MatchString(project) {
		diags.AddError("Invalid GitHub primary route", "The installation, repository, and primary project must be valid and known.")
		return plan, false
	}
	defer lockWrite("installation/" + strconv.FormatInt(key.installation, 10))()
	state, err := r.scope(ctx, key, prior)
	if err != nil {
		diags.AddError("Cannot confirm GitHub route identity", err.Error())
		return plan, false
	}
	scope := projectScope{project: project, route: key}
	current, err := readRoute(ctx, r.client, key)
	switch {
	case err != nil:
		diags.AddError("Cannot check GitHub primary route", err.Error())
	case prior == nil && current.primary != "":
		diags.AddError("Import required", "An explicit primary route already exists. Review it and import "+key.id()+".")
	case prior != nil && current.primary != prior.Primary.ValueString():
		routeChanged(diags)
	case current.entry.Status == stalePrimary || (prior != nil && prior.Status.ValueString() == stalePrimary):
		diags.AddError("GitHub primary route is stale", "An update cannot reassign a stale primary. Review the project association and route before making changes.")
	}
	if diags.HasError() {
		return plan, false
	}
	if current.primary != "" && current.primary != project {
		if err := r.confirmActivePrimary(ctx, key, current); err != nil {
			diags.AddError("Cannot verify the current GitHub primary project", err.Error())
			return plan, false
		}
	}
	if err := scope.confirmAccess(ctx, r.client); err != nil {
		diags.AddError("Cannot confirm GitHub primary project", err.Error())
		return plan, false
	}
	if current.primary == project {
		state.Primary, state.Status = types.StringValue(project), types.StringValue(current.entry.Status)
		return state, true
	}
	// The pinned API has no client CAS. Compare the planned target immediately
	// before the write, and confirm the exact item after one PUT.
	if err := putRoute(ctx, r.client, key, project); err != nil {
		routeWriteError(diags, key, err)
		return plan, false
	}
	current, err = readRoute(ctx, r.client, key)
	if err == nil && current.primary != project {
		err = errors.New("the subsequent read did not confirm the written primary project")
	}
	if err == nil {
		err = scope.confirmAccess(ctx, r.client)
	}
	if err != nil {
		routeWriteError(diags, key, err)
		return plan, false
	}
	state.Primary, state.Status = types.StringValue(project), types.StringValue(current.entry.Status)
	return state, true
}

func (r *repoRouting) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var prior routingState
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}
	key := prior.key()
	defer lockWrite("installation/" + strconv.FormatInt(key.installation, 10))()
	current, found, err := r.observe(ctx, key, &prior)
	switch {
	case err != nil:
		resp.Diagnostics.AddError("Cannot verify GitHub primary route before deletion", err.Error())
		return
	case !found:
		return
	case !current.Primary.Equal(prior.Primary):
		routeChanged(&resp.Diagnostics)
		return
	}
	if err := deleteRoute(ctx, r.client, key); err != nil {
		resp.Diagnostics.AddError("Cannot delete GitHub primary route", err.Error()+". Review the scoped route before retrying.")
		return
	}
	remaining, err := readRoute(ctx, r.client, key)
	if err == nil && remaining.primary != "" {
		err = errors.New("the scoped read still reports an explicit primary route")
	}
	if err != nil {
		resp.Diagnostics.AddError("Cannot confirm GitHub primary route deletion", err.Error())
	}
}

func (r *repoRouting) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	key, err := parseRouteID(req.ID)
	if err != nil {
		resp.Diagnostics.AddError("Invalid GitHub primary route import ID", err.Error())
		return
	}
	state, found, err := r.observe(ctx, key, nil)
	switch {
	case err != nil:
		resp.Diagnostics.AddError("Cannot import GitHub primary route", err.Error())
	case !found:
		resp.Diagnostics.AddError("GitHub primary route does not exist", "The installation and repository have no explicit primary project.")
	default:
		resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
	}
}

func routeChanged(diags *diag.Diagnostics) {
	diags.AddError("GitHub primary route changed", "The Hub no longer reports the primary project recorded in state. Review the current route before explicitly re-importing it.")
}

func routeWriteError(diags *diag.Diagnostics, key routeKey, err error) {
	diags.AddError("Cannot verify GitHub primary route write", err.Error()+". Review the scoped route before retrying. If it was newly created, import "+key.id()+".")
}

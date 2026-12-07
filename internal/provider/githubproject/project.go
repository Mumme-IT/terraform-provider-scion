// Package githubproject manages project-specific GitHub settings in the Scion Hub.
package githubproject

import (
	"context"
	"errors"
	"fmt"
	"hash/maphash"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var projectUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

var (
	projectWriteLocks [64]sync.Mutex
	projectLockSeed   = maphash.MakeSeed()
)

// LockProjectWrites serializes project snapshot writes within this provider
// process. Hold the lock through preflight and readback, then call the returned
// unlock function.
func LockProjectWrites(project string) func() {
	lock := &projectWriteLocks[maphash.String(projectLockSeed, project)%uint64(len(projectWriteLocks))]
	lock.Lock()
	return lock.Unlock
}

type uuidValidator struct{}

func (uuidValidator) Description(context.Context) string {
	return "Specify a lowercase project UUID in canonical 8-4-4-4-12 form."
}

func (v uuidValidator) MarkdownDescription(ctx context.Context) string { return v.Description(ctx) }

func (v uuidValidator) ValidateString(ctx context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if !req.ConfigValue.IsNull() && !req.ConfigValue.IsUnknown() && !projectUUID.MatchString(req.ConfigValue.ValueString()) {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid project UUID", v.Description(ctx))
	}
}

type oneOf []string

func (v oneOf) Description(context.Context) string {
	return "Specify one of: " + strings.Join(v, ", ") + "."
}

func (v oneOf) MarkdownDescription(ctx context.Context) string { return v.Description(ctx) }

func (v oneOf) ValidateString(ctx context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if !req.ConfigValue.IsNull() && !req.ConfigValue.IsUnknown() && !slices.Contains(v, req.ConfigValue.ValueString()) {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid setting", v.Description(ctx))
	}
}

type nonempty struct{}

func (nonempty) Description(context.Context) string { return "Specify a nonempty value or omit it." }

func (v nonempty) MarkdownDescription(ctx context.Context) string { return v.Description(ctx) }

func (v nonempty) ValidateString(ctx context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if !req.ConfigValue.IsNull() && !req.ConfigValue.IsUnknown() && req.ConfigValue.ValueString() == "" {
		resp.Diagnostics.AddAttributeError(req.Path, "Empty setting", v.Description(ctx))
	}
}

func singletonSchema(description string) schema.Schema {
	return schema.Schema{
		Description: description + " State is bound to the Hub API endpoint and the principal verified by GET /auth/me.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{Computed: true, Description: "Project UUID, also used as the import ID."},
			"project_id": schema.StringAttribute{
				Required: true, Validators: []validator.String{uuidValidator{}},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			endpointFingerprintAttribute: schema.StringAttribute{
				Computed:    true,
				Description: "Fingerprint of the Hub API endpoint, without credentials.",
			},
		},
	}
}

type singleton struct {
	ID                  types.String `tfsdk:"id"`
	ProjectID           types.String `tfsdk:"project_id"`
	EndpointFingerprint types.String `tfsdk:"endpoint_fingerprint"`
}

type projectClient struct {
	client *hub.Client
}

func (c projectClient) projectState(id string) singleton {
	return singleton{
		ID: types.StringValue(id), ProjectID: types.StringValue(id),
		EndpointFingerprint: types.StringValue(c.client.EndpointFingerprint()),
	}
}

func (c *projectClient) configure(data any, diagnostics *diag.Diagnostics) {
	if data == nil {
		return
	}
	client, ok := data.(*hub.Client)
	if !ok || client == nil {
		diagnostics.AddError("Unexpected Scion provider configuration", "This operation requires a configured Hub client.")
		return
	}
	c.client = client
}

func (c *projectClient) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	c.configure(req.ProviderData, &resp.Diagnostics)
}

func (c projectClient) call(ctx context.Context, project, route, method string, query url.Values, body, result any, expected int) error {
	if !projectUUID.MatchString(project) {
		return errors.New("specify a lowercase project UUID in canonical 8-4-4-4-12 form")
	}
	segments := []string{"projects", project}
	if route != "" {
		segments = append(segments, route)
	}
	return c.callHub(ctx, hub.Request{Method: method, Segments: segments, Query: query, Body: body}, result, expected)
}

func (c projectClient) callHub(ctx context.Context, request hub.Request, result any, expected int) error {
	if c.client == nil {
		return errors.New("configure the Scion provider with a Hub client")
	}
	resp, err := c.client.Do(ctx, request, result)
	if err != nil {
		return fmt.Errorf("%s /%s: %w", request.Method, strings.Join(request.Segments, "/"), err)
	}
	if resp.StatusCode != expected {
		detail := fmt.Sprintf("%s /%s: Hub returned HTTP %d; expected HTTP %d", request.Method, strings.Join(request.Segments, "/"), resp.StatusCode, expected)
		if resp.RequestID != "" {
			detail += "; request ID " + resp.RequestID
		}
		return errors.New(detail)
	}
	return nil
}

type githubView struct {
	ProjectID   string          `json:"project_id"`
	Association *association    `json:"association"`
	Permissions *permissionView `json:"permissions"`
	ExtraRepos  *extraRepoView  `json:"extra_repos"`
	Can         *bindingRights  `json:"can"`
}

type permissionView struct {
	Mode          string            `json:"mode"`
	AppGrantKnown *bool             `json:"app_grant_known"`
	Requested     map[string]string `json:"requested"`
	AppGranted    map[string]string `json:"app_granted"`
	Effective     map[string]string `json:"effective"`
	Capped        []string          `json:"capped"`
	CapReasons    map[string]string `json:"cap_reasons"`
}

type extraRepoView struct {
	Policy  string      `json:"policy"`
	Max     int         `json:"max"`
	Version string      `json:"version"`
	Repos   []extraRepo `json:"repos"`
}

type extraRepo struct {
	Repo   string `json:"repo"`
	Status string `json:"status"`
}

func (c projectClient) github(ctx context.Context, project string) (githubView, error) {
	var view githubView
	err := c.call(ctx, project, "github", http.MethodGet, nil, nil, &view, http.StatusOK)
	if err == nil && view.ProjectID != project {
		err = errors.New("the GitHub readback did not identify the requested project")
	}
	return view, err
}

func validateImport(id string, diagnostics *diag.Diagnostics) bool {
	if projectUUID.MatchString(id) {
		return true
	}
	diagnostics.AddAttributeError(path.Root("project_id"), "Invalid import ID", "Import with the lowercase project UUID.")
	return false
}

func stringOrNull(value string) types.String {
	if value == "" {
		return types.StringNull()
	}
	return types.StringValue(value)
}

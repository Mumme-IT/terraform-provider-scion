// Package adminsettings implements the O01 Hub administration surfaces.
// The API contracts in this package are pinned to Scion 8333e761f381d4baa0ea8019712aa76ec97ea03d.
package adminsettings

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var canonicalUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

type connection struct {
	client *hub.Client
}

func (c *connection) configure(data any, diags *diag.Diagnostics) {
	if data == nil {
		return
	}
	client, ok := data.(*hub.Client)
	if !ok || client == nil {
		diags.AddError("Unexpected Scion provider configuration", "This operation requires a configured Hub client.")
		return
	}
	c.client = client
}

type dataConnection struct{ connection }

func (c *dataConnection) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	c.configure(req.ProviderData, &resp.Diagnostics)
}

type resourceConnection struct{ connection }

func (c *resourceConnection) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	c.configure(req.ProviderData, &resp.Diagnostics)
}

func (c *connection) call(ctx context.Context, method string, segments []string, query url.Values, body, result any, expected int) error {
	if c.client == nil {
		return errors.New("configure the Scion provider with a Hub client before using this operation")
	}
	response, err := c.client.Do(ctx, hub.Request{Method: method, Segments: segments, Query: query, Body: body}, result)
	if err != nil {
		var apiErr *hub.APIError
		if errors.As(err, &apiErr) || response.StatusCode == 0 {
			return err
		}
		return fmt.Errorf("Hub HTTP %d: %w%s", response.StatusCode, err, requestID(response))
	}
	if response.StatusCode != expected {
		return fmt.Errorf("Hub returned HTTP %d; expected HTTP %d%s", response.StatusCode, expected, requestID(response))
	}
	return nil
}

func requestID(response hub.Response) string {
	if response.RequestID == "" {
		return ""
	}
	return "; request ID " + response.RequestID
}

func (c *connection) get(ctx context.Context, segments []string, result any) error {
	return c.call(ctx, http.MethodGet, segments, nil, nil, result, http.StatusOK)
}

type resourceBinding struct {
	Operator types.String `tfsdk:"operator_id"`
	Endpoint types.String `tfsdk:"endpoint_fingerprint"`
}

// Check the configured API base before sending requests. This does not detect
// a different Hub reached through the same base URL.
func (c *connection) bind(ctx context.Context, prior *resourceBinding) (resourceBinding, error) {
	if c.client == nil {
		return resourceBinding{}, errors.New("configure the Scion provider with a Hub client before verifying resource identity")
	}
	current := resourceBinding{Endpoint: types.StringValue(c.client.EndpointFingerprint())}
	if prior != nil {
		if prior.Endpoint.ValueString() == "" {
			return resourceBinding{}, errors.New("state lacks an endpoint fingerprint; verify the original Hub and re-import the resource")
		}
		if !prior.Endpoint.Equal(current.Endpoint) {
			return resourceBinding{}, errors.New("the configured Hub API base differs from the one recorded in state")
		}
	}
	// Keep only the authenticated user UUID, never the token or user profile.
	var body struct {
		ID              string `json:"id"`
		Role            string `json:"role"`
		CredentialScope string `json:"credentialScope"`
	}
	if err := c.get(ctx, []string{"auth", "me"}, &body); err != nil {
		return resourceBinding{}, fmt.Errorf("verify the Hub user with user.self.profile: %w", err)
	}
	if !canonicalUUID.MatchString(body.ID) || body.Role == "" || body.Role == "agent" || body.CredentialScope != "hub" {
		return resourceBinding{}, errors.New("the Hub did not identify a Hub-scoped user with a valid UUID")
	}
	current.Operator = types.StringValue(body.ID)
	if prior != nil && !prior.Operator.Equal(current.Operator) {
		return resourceBinding{}, errors.New("the configured Hub user differs from the user recorded in state")
	}
	return current, nil
}

func writeError(diags *diag.Diagnostics, summary string, err error) {
	diags.AddError(summary, err.Error()+". Verify Hub state before attempting another mutation.")
}

func operatorAttribute() schema.StringAttribute {
	return schema.StringAttribute{
		Computed: true, Description: "Hub user UUID that owns this Terraform state. Requires a Hub-scoped self-profile read.",
		PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
	}
}

func endpointAttribute() schema.StringAttribute {
	return schema.StringAttribute{
		Computed: true, Description: "Non-secret fingerprint for the Hub API base URL. Does not detect a different Hub reached through the same URL.",
		PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
	}
}

func itemIDAttribute() schema.StringAttribute {
	return schema.StringAttribute{
		Computed: true, Description: "Remote item UUID used for import.",
		PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
	}
}

type stringRule struct {
	description string
	accept      func(string) bool
}

func (r stringRule) Description(context.Context) string { return r.description }

func (r stringRule) MarkdownDescription(ctx context.Context) string { return r.Description(ctx) }

func (r stringRule) ValidateString(ctx context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if !req.ConfigValue.IsNull() && !req.ConfigValue.IsUnknown() && !r.accept(req.ConfigValue.ValueString()) {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid Scion setting", r.Description(ctx))
	}
}

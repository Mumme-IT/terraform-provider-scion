// Package identity exposes Scion Hub identities and their administrative API.
package identity

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
)

var uuidPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func validID(id string) bool {
	return uuidPattern.MatchString(id) && id != "00000000-0000-0000-0000-000000000000"
}

type uuidValidator struct{}

func (uuidValidator) Description(context.Context) string {
	return "Specify a nonzero UUID in canonical lowercase form."
}

func (v uuidValidator) MarkdownDescription(ctx context.Context) string { return v.Description(ctx) }

func (v uuidValidator) ValidateString(ctx context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if !req.ConfigValue.IsNull() && !req.ConfigValue.IsUnknown() && !validID(req.ConfigValue.ValueString()) {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid Scion UUID", v.Description(ctx))
	}
}

func requireID(id, field string) error {
	if !validID(id) {
		return fmt.Errorf("%s must be a nonzero UUID in canonical lowercase form", field)
	}
	return nil
}

type connection struct{ client *hub.Client }

func (c *connection) configure(data any, ds *diag.Diagnostics) {
	if data == nil {
		return
	}
	client, ok := data.(*hub.Client)
	if !ok || client == nil {
		ds.AddError("Unexpected Scion provider configuration", "Identity operations require a configured Hub client.")
		return
	}
	c.client = client
}

func (c connection) request(ctx context.Context, request hub.Request, expected int, result any) error {
	if c.client == nil {
		return errors.New("configure the Scion provider before using the Hub identity API")
	}
	response, err := c.client.Do(ctx, request, result)
	if err != nil {
		return err
	}
	if response.StatusCode != expected {
		message := fmt.Sprintf("Hub returned HTTP %d; expected HTTP %d", response.StatusCode, expected)
		if response.RequestID != "" {
			message += "; request ID " + response.RequestID
		}
		return errors.New(message)
	}
	return nil
}

func (c connection) get(ctx context.Context, segments []string, result any) error {
	return c.request(ctx, hub.Request{Method: http.MethodGet, Segments: segments}, http.StatusOK, result)
}

type preferences struct {
	DefaultTemplate             string `json:"defaultTemplate" tfsdk:"default_template"`
	DefaultProfile              string `json:"defaultProfile" tfsdk:"default_profile"`
	Theme                       string `json:"theme" tfsdk:"theme"`
	Timezone                    string `json:"timezone" tfsdk:"timezone"`
	PreselectRecommendedChoices bool   `json:"preselectRecommendedChoices" tfsdk:"preselect_recommended_choices"`
}

type authIdentity struct {
	ID              string       `json:"id" tfsdk:"id"`
	PrincipalKind   string       `json:"principalKind" tfsdk:"principal_kind"`
	CredentialKind  string       `json:"credentialKind" tfsdk:"credential_kind"`
	CredentialScope string       `json:"credentialScope" tfsdk:"credential_scope"`
	Email           string       `json:"email" tfsdk:"email"`
	DisplayName     string       `json:"displayName" tfsdk:"display_name"`
	Role            string       `json:"role" tfsdk:"role"`
	ViewAsMember    bool         `json:"viewAsMember" tfsdk:"view_as_member"`
	Preferences     *preferences `json:"preferences" tfsdk:"-"`
}

func (me authIdentity) interactiveUser() bool {
	return me.PrincipalKind == "user" && me.CredentialKind == "interactive" && me.CredentialScope == "hub"
}

func (c connection) identity(ctx context.Context) (authIdentity, error) {
	var me authIdentity
	if err := c.get(ctx, []string{"auth", "me"}, &me); err != nil {
		return me, fmt.Errorf("read authenticated identity: %w", err)
	}
	if !validID(me.ID) || me.PrincipalKind == "" || me.CredentialKind == "" {
		return me, errors.New("the Hub did not return a valid authenticated identity")
	}
	return me, nil
}

func (c connection) userIdentity(ctx context.Context, expected string, sessionOnly bool) (authIdentity, error) {
	me, err := c.identity(ctx)
	if err != nil {
		return me, err
	}
	if me.PrincipalKind != "user" || expected != "" && me.ID != expected {
		return me, errors.New("the authenticated Hub user does not match the requested user")
	}
	if sessionOnly && !me.interactiveUser() {
		return me, errors.New("this operation requires an existing Hub session credential for a user")
	}
	return me, nil
}

type lookup[T any] struct {
	connection
	name       string
	definition schema.Schema
	read       func(context.Context, connection, *T) error
}

func (d *lookup[T]) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_" + d.name
}

func (d *lookup[T]) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = d.definition
}

func (d *lookup[T]) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.configure(req.ProviderData, &resp.Diagnostics)
}

func (d *lookup[T]) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var config types.Object
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var state T
	resp.Diagnostics.Append(config.As(ctx, &state, basetypes.ObjectAsOptions{UnhandledNullAsEmpty: true})...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := d.read(ctx, d.connection, &state); err != nil {
		resp.Diagnostics.AddError("Cannot read Scion "+strings.ReplaceAll(d.name, "_", " "), err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func stringOutput() schema.StringAttribute { return schema.StringAttribute{Computed: true} }

func stringSetOutput() schema.SetAttribute {
	return schema.SetAttribute{Computed: true, ElementType: types.StringType}
}

func requiredID() schema.StringAttribute {
	return schema.StringAttribute{Required: true, Validators: []validator.String{uuidValidator{}}}
}

func optionalID() schema.StringAttribute {
	return schema.StringAttribute{Optional: true, Validators: []validator.String{uuidValidator{}}}
}

func nestedList(attributes map[string]schema.Attribute) schema.ListNestedAttribute {
	return schema.ListNestedAttribute{Computed: true, NestedObject: schema.NestedAttributeObject{Attributes: attributes}}
}

type listPage[T any] struct {
	items []T
	next  string
}

// readPages preserves the original filter and forwards the cursor verbatim.
// The maximum also bounds responses that return endlessly changing cursors.
func readPages[T any](ctx context.Context, query url.Values, fetch func(context.Context, url.Values) (listPage[T], error), id func(T) string) ([]T, error) {
	if query == nil {
		query = make(url.Values)
	}
	items := make([]T, 0)
	cursors := make(map[string]bool)
	ids := make(map[string]bool)
	for range 1000 {
		page, err := fetch(ctx, query)
		if err != nil {
			return nil, err
		}
		if page.items == nil {
			return nil, errors.New("the Hub did not return a list of identity records")
		}
		for _, item := range page.items {
			key := id(item)
			if !validID(key) || ids[key] {
				return nil, errors.New("the Hub list contains an invalid or duplicate ID")
			}
			ids[key] = true
			items = append(items, item)
		}
		if page.next == "" {
			return items, nil
		}
		if cursors[page.next] {
			return nil, errors.New("the Hub repeated an identity list cursor")
		}
		cursors[page.next] = true
		query.Set("cursor", page.next)
	}
	return nil, errors.New("the Hub identity list exceeded 1000 pages")
}

func memberType(value string) bool { return slices.Contains([]string{"user", "group", "agent"}, value) }
func memberRole(value string) bool {
	return slices.Contains([]string{"member", "admin", "owner"}, value)
}

package scim

import (
	"context"
	"net/http"
	"net/url"
	"regexp"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var (
	_                  datasource.DataSourceWithConfigure = (*tokensDataSource)(nil)
	tokenPrefixPattern                                    = regexp.MustCompile(`^scion_scim_[A-Za-z0-9_-]{8}$`)
)

type tokensDataSource struct {
	connection
}

type tokensState struct {
	IncludeRevoked types.Bool      `tfsdk:"include_revoked"`
	Tokens         []tokenMetadata `tfsdk:"tokens"`
	TotalCount     int64           `tfsdk:"total_count"`
}

// Keep only the metadata that the pinned Hub's list handler deliberately exposes.
type tokenMetadata struct {
	ID        string  `json:"id" tfsdk:"id"`
	Name      string  `json:"name" tfsdk:"name"`
	Prefix    string  `json:"prefix" tfsdk:"prefix"`
	CreatedBy *string `json:"created_by" tfsdk:"created_by"`
	Created   string  `json:"created" tfsdk:"created"`
	ExpiresAt *string `json:"expires_at" tfsdk:"expires_at"`
	LastUsed  *string `json:"last_used" tfsdk:"last_used"`
	Revoked   *bool   `json:"revoked" tfsdk:"revoked"`
	RevokedAt *string `json:"revoked_at" tfsdk:"revoked_at"`
	RevokedBy *string `json:"revoked_by" tfsdk:"revoked_by"`
}

type tokenPage struct {
	Items      []tokenMetadata `json:"items"`
	NextCursor string          `json:"nextCursor"`
	TotalCount *int64          `json:"totalCount"`
}

// NewTokensDataSource returns the SCIM token metadata data source.
func NewTokensDataSource() datasource.DataSource {
	return &tokensDataSource{}
}

func (*tokensDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_scim_tokens"
}

func (*tokensDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Lists SCIM bearer token metadata, newest first. Requires the hub.scim_provisioning experiment and hub.scim.read.",
		Attributes: map[string]schema.Attribute{
			"include_revoked": schema.BoolAttribute{Optional: true, Description: "Include revoked tokens. Defaults to false."},
			"total_count":     schema.Int64Attribute{Computed: true, Description: "Number of tokens in the selected view."},
			"tokens": schema.ListNestedAttribute{
				Computed: true,
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"id":         schema.StringAttribute{Computed: true},
					"name":       schema.StringAttribute{Computed: true},
					"prefix":     schema.StringAttribute{Computed: true, Description: "Non-secret display prefix. It cannot authenticate requests."},
					"created_by": schema.StringAttribute{Computed: true},
					"created":    schema.StringAttribute{Computed: true},
					"expires_at": schema.StringAttribute{Computed: true},
					"last_used":  schema.StringAttribute{Computed: true},
					"revoked":    schema.BoolAttribute{Computed: true},
					"revoked_at": schema.StringAttribute{Computed: true},
					"revoked_by": schema.StringAttribute{Computed: true},
				}},
			},
		},
	}
}

func (d *tokensDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.configure(req.ProviderData, &resp.Diagnostics)
}

func (d *tokensDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var state tokensState
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("include_revoked"), &state.IncludeRevoked)...)
	if resp.Diagnostics.HasError() || !d.ready(&resp.Diagnostics) {
		return
	}
	if state.IncludeRevoked.IsUnknown() {
		resp.Diagnostics.AddError("Unknown SCIM token filter", "Set include_revoked to a known value before reading SCIM tokens.")
		return
	}
	query := url.Values{}
	if state.IncludeRevoked.ValueBool() {
		query.Set("include_revoked", "true")
	}
	state.Tokens = []tokenMetadata{}
	seenIDs := map[string]bool{}
	seenCursors := map[string]bool{}
	for {
		var page tokenPage
		response, err := d.client.Do(ctx, hub.Request{
			Method: http.MethodGet, Segments: []string{"admin", "scim", "tokens"}, Query: query,
		}, &page)
		if !readSucceeded(&resp.Diagnostics, "Cannot read SCIM token metadata", scimGate, scimRead, response, err) {
			return
		}
		if page.Items == nil || page.TotalCount == nil {
			resp.Diagnostics.AddError("Incomplete SCIM token list", "The Hub did not return token items and a total count.")
			return
		}
		if len(seenCursors) == 0 {
			state.TotalCount = *page.TotalCount
		}
		count := int64(len(state.Tokens)) + int64(len(page.Items))
		if *page.TotalCount != state.TotalCount || count > state.TotalCount ||
			(page.NextCursor == "" && count != state.TotalCount) {
			resp.Diagnostics.AddError("Inconsistent SCIM token list", "The token count does not match the pages the Hub returned. Read the metadata again.")
			return
		}
		for _, token := range page.Items {
			if seenIDs[token.ID] || !tokenIDPattern.MatchString(token.ID) || !tokenPrefixPattern.MatchString(token.Prefix) ||
				token.Name == "" || token.Created == "" || token.Revoked == nil ||
				(*token.Revoked && !state.IncludeRevoked.ValueBool()) {
				resp.Diagnostics.AddError("Invalid SCIM token metadata", "The Hub returned duplicate, incomplete, or unexpected token metadata.")
				return
			}
			seenIDs[token.ID] = true
		}
		state.Tokens = append(state.Tokens, page.Items...)
		if page.NextCursor == "" {
			break
		}
		if seenCursors[page.NextCursor] || len(page.Items) == 0 || count == state.TotalCount {
			resp.Diagnostics.AddError("Invalid SCIM token pagination", "The Hub returned a repeated cursor or a cursor that cannot advance the list.")
			return
		}
		seenCursors[page.NextCursor] = true
		query.Set("cursor", page.NextCursor)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

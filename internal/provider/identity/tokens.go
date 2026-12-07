package identity

import (
	"context"
	"errors"
	"net/http"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/action"
	actionschema "github.com/hashicorp/terraform-plugin-framework/action/schema"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
)

type tokenBoundary struct {
	Kind      string `json:"kind" tfsdk:"kind"`
	ProjectID string `json:"projectId" tfsdk:"project_id"`
}

type tokenMetadata struct {
	ID        string        `json:"id" tfsdk:"id"`
	Name      string        `json:"name" tfsdk:"name"`
	Boundary  tokenBoundary `json:"boundary" tfsdk:"boundary"`
	Scopes    []string      `json:"scopes" tfsdk:"scopes"`
	Revoked   bool          `json:"revoked" tfsdk:"revoked"`
	Created   string        `json:"created" tfsdk:"created"`
	ExpiresAt *string       `json:"expiresAt" tfsdk:"expires_at"`
	LastUsed  *string       `json:"lastUsed" tfsdk:"last_used"`
}

type accessTokens struct {
	UserID string          `tfsdk:"user_id"`
	Items  []tokenMetadata `tfsdk:"items"`
}

func boundaryAttribute() schema.SingleNestedAttribute {
	return schema.SingleNestedAttribute{Computed: true, Attributes: map[string]schema.Attribute{
		"kind": stringOutput(), "project_id": stringOutput(),
	}}
}

// NewAccessTokensDataSource returns the current user's token metadata lookup.
func NewAccessTokensDataSource() datasource.DataSource {
	return &lookup[accessTokens]{
		name: "access_tokens",
		definition: schema.Schema{
			Description: "Lists token metadata for the specified authenticated user. Requires an existing Hub session credential.",
			Attributes: map[string]schema.Attribute{
				"user_id": requiredID(),
				"items": nestedList(map[string]schema.Attribute{
					"id": stringOutput(), "name": stringOutput(), "boundary": boundaryAttribute(), "scopes": stringSetOutput(),
					"revoked": schema.BoolAttribute{Computed: true}, "created": stringOutput(),
					"expires_at": stringOutput(), "last_used": stringOutput(),
				}),
			},
		},
		read: readAccessTokens,
	}
}

func readAccessTokens(ctx context.Context, c connection, model *accessTokens) error {
	if err := requireID(model.UserID, "user_id"); err != nil {
		return err
	}
	if _, err := c.userIdentity(ctx, model.UserID, true); err != nil {
		return err
	}
	var response struct {
		Items []tokenMetadata `json:"items"`
	}
	if err := c.get(ctx, []string{"auth", "tokens"}, &response); err != nil {
		return err
	}
	if response.Items == nil {
		return errors.New("the Hub did not return a token metadata list")
	}
	seen := make(map[string]bool)
	for i := range response.Items {
		item := &response.Items[i]
		if !validID(item.ID) || seen[item.ID] || item.Created == "" || !validBoundary(item.Boundary) {
			return errors.New("the Hub returned invalid or duplicate token metadata")
		}
		seen[item.ID] = true
		if item.Scopes == nil {
			item.Scopes = []string{}
		}
	}
	model.Items = response.Items
	return nil
}

func validBoundary(boundary tokenBoundary) bool {
	return boundary.Kind == "hub" && boundary.ProjectID == "" || boundary.Kind == "project" && validID(boundary.ProjectID)
}

type revokeAction struct{ connection }

type revokeConfig struct {
	UserID  string `tfsdk:"user_id"`
	TokenID string `tfsdk:"token_id"`
}

// NewAccessTokenRevokeAction returns the explicit user access token revocation action.
func NewAccessTokenRevokeAction() action.Action { return &revokeAction{} }

func (*revokeAction) Metadata(_ context.Context, req action.MetadataRequest, resp *action.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_access_token_revoke"
}

func (*revokeAction) Schema(_ context.Context, _ action.SchemaRequest, resp *action.SchemaResponse) {
	resp.Schema = actionschema.Schema{
		Description: "Revokes one token owned by the authenticated user. Requires an existing Hub session credential.",
		Attributes: map[string]actionschema.Attribute{
			"user_id":  actionschema.StringAttribute{Required: true, Validators: []validator.String{uuidValidator{}}},
			"token_id": actionschema.StringAttribute{Required: true, Validators: []validator.String{uuidValidator{}}},
		},
	}
}

func (a *revokeAction) Configure(_ context.Context, req action.ConfigureRequest, resp *action.ConfigureResponse) {
	a.configure(req.ProviderData, &resp.Diagnostics)
}

func (a *revokeAction) Invoke(ctx context.Context, req action.InvokeRequest, resp *action.InvokeResponse) {
	var config revokeConfig
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := a.revoke(ctx, config); err != nil {
		resp.Diagnostics.AddError("Cannot revoke Scion access token", err.Error())
	}
}

func (a *revokeAction) revoke(ctx context.Context, config revokeConfig) error {
	if err := requireID(config.UserID, "user_id"); err != nil {
		return err
	}
	if err := requireID(config.TokenID, "token_id"); err != nil {
		return err
	}
	if _, err := a.userIdentity(ctx, config.UserID, true); err != nil {
		return err
	}
	// The Hub verifies ownership in the same transaction that revokes the token.
	return a.request(ctx, hub.Request{
		Method: http.MethodPost, Segments: []string{"auth", "tokens", config.TokenID, "revoke"},
	}, http.StatusNoContent, nil)
}

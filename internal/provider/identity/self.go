package identity

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/action"
	actionschema "github.com/hashicorp/terraform-plugin-framework/action/schema"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
)

// NewAuthIdentityDataSource returns the authenticated identity data source.
func NewAuthIdentityDataSource() datasource.DataSource {
	return &lookup[authIdentity]{
		name: "auth_identity",
		definition: schema.Schema{
			Description: "Reads metadata about the presenting identity and credential.",
			Attributes: map[string]schema.Attribute{
				"id": stringOutput(), "principal_kind": stringOutput(), "credential_kind": stringOutput(),
				"credential_scope": stringOutput(), "email": stringOutput(), "display_name": stringOutput(),
				"role": stringOutput(), "view_as_member": schema.BoolAttribute{Computed: true},
			},
		},
		read: func(ctx context.Context, c connection, model *authIdentity) error {
			me, err := c.identity(ctx)
			*model = me
			return err
		},
	}
}

type userSettings struct {
	UserID      string       `tfsdk:"user_id"`
	Preferences *preferences `tfsdk:"preferences"`
}

// NewUserSettingsDataSource returns the authenticated user's settings lookup.
func NewUserSettingsDataSource() datasource.DataSource {
	return &lookup[userSettings]{
		name: "user_settings",
		definition: schema.Schema{
			Description: "Reads preferences for the specified authenticated user. Preferences can be absent.",
			Attributes: map[string]schema.Attribute{
				"user_id": requiredID(),
				"preferences": schema.SingleNestedAttribute{Computed: true, Attributes: map[string]schema.Attribute{
					"default_template": stringOutput(), "default_profile": stringOutput(), "theme": stringOutput(),
					"timezone": stringOutput(), "preselect_recommended_choices": schema.BoolAttribute{Computed: true},
				}},
			},
		},
		read: func(ctx context.Context, c connection, model *userSettings) error {
			if err := requireID(model.UserID, "user_id"); err != nil {
				return err
			}
			me, err := c.userIdentity(ctx, model.UserID, false)
			model.Preferences = me.Preferences
			return err
		},
	}
}

type settingsAction struct{ connection }

type settingsConfig struct {
	UserID                      string  `json:"-" tfsdk:"user_id"`
	DefaultTemplate             *string `json:"defaultTemplate,omitempty" tfsdk:"default_template"`
	DefaultProfile              *string `json:"defaultProfile,omitempty" tfsdk:"default_profile"`
	Theme                       *string `json:"theme,omitempty" tfsdk:"theme"`
	Timezone                    *string `json:"timezone,omitempty" tfsdk:"timezone"`
	PreselectRecommendedChoices *bool   `json:"preselectRecommendedChoices,omitempty" tfsdk:"preselect_recommended_choices"`
}

// NewUserSettingsSetAction returns the explicit user preferences update action.
func NewUserSettingsSetAction() action.Action { return &settingsAction{} }

func (*settingsAction) Metadata(_ context.Context, req action.MetadataRequest, resp *action.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_user_settings_set"
}

func (*settingsAction) Schema(_ context.Context, _ action.SchemaRequest, resp *action.SchemaResponse) {
	resp.Schema = actionschema.Schema{
		Description: "Changes only the specified preferences of the authenticated user. Requires an existing Hub session credential.",
		Attributes: map[string]actionschema.Attribute{
			"user_id":                       actionschema.StringAttribute{Required: true, Validators: []validator.String{uuidValidator{}}},
			"default_template":              actionschema.StringAttribute{Optional: true},
			"default_profile":               actionschema.StringAttribute{Optional: true},
			"theme":                         actionschema.StringAttribute{Optional: true},
			"timezone":                      actionschema.StringAttribute{Optional: true, Description: "IANA timezone, or empty to clear it."},
			"preselect_recommended_choices": actionschema.BoolAttribute{Optional: true},
		},
	}
}

func (a *settingsAction) Configure(_ context.Context, req action.ConfigureRequest, resp *action.ConfigureResponse) {
	a.configure(req.ProviderData, &resp.Diagnostics)
}

func (a *settingsAction) Invoke(ctx context.Context, req action.InvokeRequest, resp *action.InvokeResponse) {
	var config settingsConfig
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := a.set(ctx, config); err != nil {
		resp.Diagnostics.AddError("Cannot set Scion user settings", err.Error())
	}
}

func (a *settingsAction) set(ctx context.Context, config settingsConfig) error {
	if err := requireID(config.UserID, "user_id"); err != nil {
		return err
	}
	if config.DefaultTemplate == nil && config.DefaultProfile == nil && config.Theme == nil &&
		config.Timezone == nil && config.PreselectRecommendedChoices == nil {
		return errors.New("specify at least one preference to change")
	}
	if config.Timezone != nil && *config.Timezone != "" {
		if _, err := time.LoadLocation(*config.Timezone); err != nil || *config.Timezone == "Local" {
			return errors.New("timezone must be an IANA timezone or an empty string")
		}
	}
	me, err := a.userIdentity(ctx, config.UserID, true)
	if err != nil {
		return err
	}
	// The pinned Hub has no /users/me item alias. Always patch the verified UUID.
	body := struct {
		Preferences settingsConfig `json:"preferences"`
	}{Preferences: config}
	var response struct {
		ID          string       `json:"id"`
		Preferences *preferences `json:"preferences"`
	}
	err = a.request(ctx, hub.Request{
		Method: http.MethodPatch, Segments: []string{"users", me.ID}, Body: body,
	}, http.StatusOK, &response)
	if err != nil {
		return err
	}
	if response.ID != me.ID || response.Preferences == nil || !config.matches(*response.Preferences) {
		return errors.New("the Hub did not confirm the requested settings for the authenticated user")
	}
	return nil
}

func (c settingsConfig) matches(p preferences) bool {
	return matchesOptional(c.DefaultTemplate, p.DefaultTemplate) &&
		matchesOptional(c.DefaultProfile, p.DefaultProfile) && matchesOptional(c.Theme, p.Theme) &&
		matchesOptional(c.Timezone, p.Timezone) && matchesOptional(c.PreselectRecommendedChoices, p.PreselectRecommendedChoices)
}

func matchesOptional[T comparable](expected *T, actual T) bool {
	return expected == nil || *expected == actual
}

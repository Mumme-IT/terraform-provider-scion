package startsettings

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type injectedSkillDataSource struct {
	client *hub.Client
	// kind determines whether Terraform reads an entry, a scoped list, or the Hub setting.
	kind string
}

// NewInjectedSkillDataSource looks up one injection by scope and entry UUID.
func NewInjectedSkillDataSource() datasource.DataSource {
	return &injectedSkillDataSource{kind: "_injected_skill"}
}

// NewInjectedSkillsDataSource lists injections in one project or for the authenticated user.
func NewInjectedSkillsDataSource() datasource.DataSource {
	return &injectedSkillDataSource{kind: "_injected_skills"}
}

// NewHubInjectedSkillsDataSource reads the separate Hub injection setting.
func NewHubInjectedSkillsDataSource() datasource.DataSource {
	return &injectedSkillDataSource{kind: "_hub_injected_skills"}
}

func (d *injectedSkillDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + d.kind
}

func (d *injectedSkillDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	client, ok := req.ProviderData.(*hub.Client)
	if !ok || client == nil {
		resp.Diagnostics.AddError("Invalid Hub client", "The provider did not supply a configured Hub client.")
		return
	}
	d.client = client
}

func (d *injectedSkillDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	if d.kind == "_hub_injected_skills" {
		refs := schema.ListNestedAttribute{Computed: true, NestedObject: schema.NestedAttributeObject{
			Attributes: map[string]schema.Attribute{
				"skill_uri":          schema.StringAttribute{Computed: true},
				"skill_uri_redacted": schema.BoolAttribute{Computed: true},
				"skill_as":           schema.StringAttribute{Computed: true},
				"optional":           schema.BoolAttribute{Computed: true},
				"scope":              schema.StringAttribute{Computed: true},
			},
		}}
		resp.Schema = schema.Schema{
			Description: "Reads Hub-level system and user-defined injections separately. External references are redacted.",
			Attributes:  map[string]schema.Attribute{"system": refs, "user_defined": refs},
		}
		return
	}
	scope := map[string]schema.Attribute{
		"scope":      schema.StringAttribute{Required: true, Description: "Project or user scope."},
		"project_id": schema.StringAttribute{Optional: true, Description: "Required project UUID in project scope."},
		"user_id":    schema.StringAttribute{Optional: true, Description: "Required authenticated user UUID in user scope."},
	}
	single := d.kind == "_injected_skill"
	fields := map[string]schema.Attribute{
		"id":                 schema.StringAttribute{Required: single, Computed: !single, Description: "Injected skill entry UUID."},
		"skill_uri":          schema.StringAttribute{Computed: true, Description: "Non-secret bank reference when available."},
		"skill_uri_redacted": schema.BoolAttribute{Computed: true, Description: "The URI was omitted because it is not a supported bank reference."},
		"skill_as":           schema.StringAttribute{Computed: true, Description: "Destination name, when representable as a non-secret label."},
		"optional":           schema.BoolAttribute{Computed: true},
		"allow_progeny":      schema.BoolAttribute{Computed: true},
		"sort_order":         schema.Int64Attribute{Computed: true},
	}
	if single {
		for name, attribute := range fields {
			scope[name] = attribute
		}
	} else {
		scope["entries"] = schema.ListNestedAttribute{Computed: true, NestedObject: schema.NestedAttributeObject{Attributes: fields}}
	}
	resp.Schema = schema.Schema{Description: "Reads injected skills in the selected scope.", Attributes: scope}
}

type publicInjection struct {
	injectionFields
	Redacted types.Bool `tfsdk:"skill_uri_redacted"`
}

func (entry injectedSkillEntry) public() publicInjection {
	fields := entry.stateFields()
	return publicInjection{injectionFields: fields, Redacted: types.BoolValue(fields.SkillURI.IsNull())}
}

func (d *injectedSkillDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	const summary = "Cannot read injected skills"
	if d.client == nil {
		resp.Diagnostics.AddError(summary, "Configure the Hub client before reading injected skills.")
		return
	}
	if d.kind == "_hub_injected_skills" {
		state, err := d.readHub(ctx)
		if err != nil {
			resp.Diagnostics.AddError(summary, err.Error())
			return
		}
		resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
		return
	}

	var scope injectionScope
	var id string
	if d.kind == "_injected_skill" {
		var config struct {
			injectionScope
			publicInjection
		}
		resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
		id = config.ID.ValueString()
		if !resp.Diagnostics.HasError() && !validUUID(id) {
			resp.Diagnostics.AddError(summary, "Use a canonical injected skill entry UUID for id.")
		}
		scope = config.injectionScope
	} else {
		var config struct {
			injectionScope
			Entries []publicInjection `tfsdk:"entries"`
		}
		resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
		scope = config.injectionScope
	}
	if resp.Diagnostics.HasError() {
		return
	}
	state, err := d.readScope(ctx, scope, id)
	if err != nil {
		resp.Diagnostics.AddError(summary, err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
}

func (d *injectedSkillDataSource) readScope(ctx context.Context, scope injectionScope, id string) (any, error) {
	if err := scope.validate(false); err != nil {
		return nil, err
	}
	if scope.Scope.ValueString() == "user" {
		if _, err := scope.profile(ctx, d.client); err != nil {
			return nil, err
		}
	}
	if id != "" {
		entry, err := scope.find(ctx, d.client, id)
		if err != nil {
			return nil, err
		}
		if entry.ID == "" {
			return nil, errors.New("the specified entry UUID is absent from the requested scope")
		}
		return struct {
			injectionScope
			publicInjection
		}{scope, entry.public()}, nil
	}
	entries, err := scope.list(ctx, d.client)
	if err != nil {
		return nil, err
	}
	public := make([]publicInjection, 0, len(entries))
	for _, entry := range entries {
		public = append(public, entry.public())
	}
	return struct {
		injectionScope
		Entries []publicInjection `tfsdk:"entries"`
	}{scope, public}, nil
}

type publicHubInjection struct {
	URI      types.String `tfsdk:"skill_uri"`
	Redacted types.Bool   `tfsdk:"skill_uri_redacted"`
	SkillAs  types.String `tfsdk:"skill_as"`
	Optional types.Bool   `tfsdk:"optional"`
	Scope    types.String `tfsdk:"scope"`
}

type hubInjectionState struct {
	System      []publicHubInjection `tfsdk:"system"`
	UserDefined []publicHubInjection `tfsdk:"user_defined"`
}

func (d *injectedSkillDataSource) readHub(ctx context.Context) (hubInjectionState, error) {
	request := hub.Request{Method: http.MethodGet, Segments: []string{"hub", "settings", "injected-skills"}}
	var result hubInjectedSkills
	if _, err := injectionRequest(ctx, d.client, request, &result, http.StatusOK); err != nil {
		return hubInjectionState{}, err
	}
	if result.incomplete() || result.System == nil || result.UserDefined == nil {
		return hubInjectionState{}, errors.New("Hub returned an incomplete injected skill setting")
	}
	return hubInjectionState{publicHubInjections(result.System), publicHubInjections(result.UserDefined)}, nil
}

func publicHubInjections(refs []hubInjectedSkillReference) []publicHubInjection {
	public := make([]publicHubInjection, 0, len(refs))
	for _, ref := range refs {
		entry := publicHubInjection{Optional: types.BoolValue(ref.Optional)}
		platform, platformURI := strings.CutPrefix(ref.URI, "scion-platform://")
		if bankSkillURI(ref.URI) || platformURI && skillName.MatchString(platform) {
			entry.URI = types.StringValue(ref.URI)
		}
		entry.Redacted = types.BoolValue(entry.URI.IsNull())
		if skillLabel.MatchString(ref.As) {
			entry.SkillAs = types.StringValue(ref.As)
		}
		switch ref.Scope {
		case "hub", "project", "user", "template", "platform":
			entry.Scope = types.StringValue(ref.Scope)
		}
		public = append(public, entry)
	}
	return public
}

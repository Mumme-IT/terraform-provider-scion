package webhook

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const (
	defaultBodyBytes    = 65536
	defaultReplayWindow = 300
	defaultSignature    = "scion_v1"
)

var canonicalUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

type endpointModel struct {
	ID                  types.String `tfsdk:"id"`
	ProjectID           types.String `tfsdk:"project_id"`
	Name                types.String `tfsdk:"name"`
	Description         types.String `tfsdk:"description"`
	URL                 types.String `tfsdk:"url"`
	Auth                types.String `tfsdk:"auth"`
	AllowProjectAgents  types.Bool   `tfsdk:"allow_project_agents"`
	SignatureMode       types.String `tfsdk:"signature_mode"`
	TypePath            types.String `tfsdk:"type_path"`
	SubjectPath         types.String `tfsdk:"subject_path"`
	DedupPath           types.String `tfsdk:"dedup_path"`
	MaxBodyBytes        types.Int64  `tfsdk:"max_body_bytes"`
	RatePerSecond       types.Int64  `tfsdk:"rate_per_second"`
	RateBurst           types.Int64  `tfsdk:"rate_burst"`
	ReplayWindowSeconds types.Int64  `tfsdk:"replay_window_seconds"`
	Status              types.String `tfsdk:"status"`
	ConfigVersion       types.Int64  `tfsdk:"config_version"`
	SecretVersion       types.Int64  `tfsdk:"secret_version"`
	SecretRotatedAt     types.String `tfsdk:"secret_rotated_at"`
	BoundAgentID        types.String `tfsdk:"bound_agent_id"`
	BoundAgentName      types.String `tfsdk:"bound_agent_name"`
	BoundLifetime       types.String `tfsdk:"bound_lifetime"`
	LastReceivedAt      types.String `tfsdk:"last_received_at"`
	ReceiveCount        types.Int64  `tfsdk:"receive_count"`
	RejectCount         types.Int64  `tfsdk:"reject_count"`
	CreatedBy           types.String `tfsdk:"created_by"`
	CreatedAt           types.String `tfsdk:"created_at"`
	UpdatedAt           types.String `tfsdk:"updated_at"`
}

func (row endpointResponse) model() endpointModel {
	return endpointModel{
		ID: types.StringValue(row.ID), ProjectID: types.StringValue(row.ProjectID),
		Name: types.StringValue(row.Name), Description: types.StringValue(row.Description),
		URL: types.StringValue(row.URL), Auth: types.StringValue(row.Auth),
		AllowProjectAgents: types.BoolValue(row.AllowProjectAgents), SignatureMode: types.StringValue(row.SignatureMode),
		TypePath: types.StringValue(row.RoutingHints.TypePath), SubjectPath: types.StringValue(row.RoutingHints.SubjectPath),
		DedupPath: types.StringValue(row.RoutingHints.DedupPath), MaxBodyBytes: types.Int64Value(row.MaxBodyBytes),
		RatePerSecond: types.Int64Value(row.RateLimit.PerSecond), RateBurst: types.Int64Value(row.RateLimit.Burst),
		ReplayWindowSeconds: types.Int64Value(row.ReplayWindowSeconds), Status: types.StringValue(row.Status),
		ConfigVersion: types.Int64Value(row.ConfigVersion), SecretVersion: types.Int64Value(*row.SecretVersion),
		SecretRotatedAt: nullableString(row.SecretRotatedAt), BoundAgentID: nullableString(row.BoundAgent.ID),
		BoundAgentName: nullableString(row.BoundAgent.Name), BoundLifetime: nullableString(row.BoundLifetime),
		LastReceivedAt: nullableString(row.LastReceivedAt), ReceiveCount: types.Int64Value(*row.ReceiveCount),
		RejectCount: types.Int64Value(*row.RejectCount), CreatedBy: nullableString(row.CreatedBy),
		CreatedAt: types.StringValue(row.CreatedAt), UpdatedAt: types.StringValue(row.UpdatedAt),
	}
}

func nullableString(value string) types.String {
	if value == "" {
		return types.StringNull()
	}
	return types.StringValue(value)
}

func (m endpointModel) settings() createRequest {
	return createRequest{
		endpointSettings: endpointSettings{
			Name: m.Name.ValueString(), Description: m.Description.ValueString(),
			AllowProjectAgents: m.AllowProjectAgents.ValueBool(), SignatureMode: m.SignatureMode.ValueString(),
			RoutingHints: routingHints{
				TypePath: m.TypePath.ValueString(), SubjectPath: m.SubjectPath.ValueString(), DedupPath: m.DedupPath.ValueString(),
			},
			MaxBodyBytes:        m.MaxBodyBytes.ValueInt64(),
			RateLimit:           rateLimit{PerSecond: m.RatePerSecond.ValueInt64(), Burst: m.RateBurst.ValueInt64()},
			ReplayWindowSeconds: m.ReplayWindowSeconds.ValueInt64(), BoundLifetime: m.BoundLifetime.ValueString(),
		},
		Auth: m.Auth.ValueString(), BoundAgentID: m.BoundAgentID.ValueString(),
	}
}

func (m endpointModel) desired() (createRequest, error) {
	value := m.settings()
	if value.Auth != hubTokenAuth {
		return value, errors.New("set auth to hub_token; HMAC provisioning and rotation require an external workflow")
	}
	if m.BoundAgentID.IsUnknown() || m.BoundLifetime.IsUnknown() ||
		!validBinding(value.BoundAgentID, value.BoundLifetime) {
		return value, errors.New("set both bound_agent_id and bound_lifetime or omit both")
	}
	if !validName(value.Name) || !validDescription(value.Description) || !validSignature(value.SignatureMode) ||
		!validPointer(value.RoutingHints.TypePath) || !validPointer(value.RoutingHints.SubjectPath) ||
		!validPointer(value.RoutingHints.DedupPath) ||
		!within(value.MaxBodyBytes, 1, 1048576) || !within(value.ReplayWindowSeconds, 30, 900) ||
		!within(value.RateLimit.PerSecond, 0, 10) || !within(value.RateLimit.Burst, 0, 60) ||
		m.Description.IsUnknown() || m.AllowProjectAgents.IsUnknown() || m.TypePath.IsUnknown() ||
		m.SubjectPath.IsUnknown() || m.DedupPath.IsUnknown() || m.RatePerSecond.IsUnknown() || m.RateBurst.IsUnknown() {
		return value, errors.New("the planned webhook endpoint settings are unknown or outside the pinned Hub limits")
	}
	return value, nil
}

func validBinding(agent, lifetime string) bool {
	if agent == "" {
		return lifetime == ""
	}
	return canonicalUUID.MatchString(agent) && validLifetime(lifetime)
}

func validLifetime(value string) bool { return value == "agent" || value == "persistent" }

func validName(value string) bool {
	return value != "" && strings.TrimSpace(value) == value && len(value) <= 128 &&
		utf8.ValidString(value) && !strings.ContainsFunc(value, func(r rune) bool {
		return r == '/' || invalidTextRune(r)
	})
}

func validDescription(value string) bool {
	return len(value) <= 1024 && utf8.ValidString(value) && !strings.ContainsFunc(value, func(r rune) bool {
		return r != '\n' && r != '\r' && r != '\t' && invalidTextRune(r)
	})
}

func invalidTextRune(r rune) bool {
	return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r)
}

func validSignature(value string) bool {
	return value == defaultSignature || value == "github_v1" || value == "stripe_v1"
}

var invalidEscape = regexp.MustCompile(`~($|[^01])`)

func validPointer(value string) bool {
	return value == "" || (len(value) <= 128 && strings.TrimSpace(value) == value &&
		strings.HasPrefix(value, "/") && strings.Count(value, "/") <= 32 &&
		utf8.ValidString(value) && !strings.ContainsFunc(value, func(r rune) bool { return !unicode.IsPrint(r) }) &&
		!invalidEscape.MatchString(value))
}

func within(value, minimum, maximum int64) bool { return value >= minimum && value <= maximum }

type stringCheck struct {
	description string
	valid       func(string) bool
}

func (v stringCheck) Description(context.Context) string { return v.description }

func (v stringCheck) MarkdownDescription(ctx context.Context) string { return v.Description(ctx) }

func (v stringCheck) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if !req.ConfigValue.IsNull() && !req.ConfigValue.IsUnknown() && !v.valid(req.ConfigValue.ValueString()) {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid webhook endpoint value", v.description)
	}
}

var uuidCheck = stringCheck{"Use a canonical lowercase UUID.", canonicalUUID.MatchString}

type intRange struct{ minimum, maximum int64 }

func (v intRange) Description(context.Context) string {
	return fmt.Sprintf("Use an integer between %d and %d.", v.minimum, v.maximum)
}

func (v intRange) MarkdownDescription(ctx context.Context) string { return v.Description(ctx) }

func (v intRange) ValidateInt64(ctx context.Context, req validator.Int64Request, resp *validator.Int64Response) {
	if !req.ConfigValue.IsNull() && !req.ConfigValue.IsUnknown() && !within(req.ConfigValue.ValueInt64(), v.minimum, v.maximum) {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid webhook endpoint limit", v.Description(ctx))
	}
}

func endpointAttributes() map[string]schema.Attribute {
	stringSetting := func(description, defaultValue string, check stringCheck) schema.StringAttribute {
		return schema.StringAttribute{Description: description, Optional: true, Computed: true,
			Default: stringdefault.StaticString(defaultValue), Validators: []validator.String{check}}
	}
	intSetting := func(description string, defaultValue, minValue, maxValue int64) schema.Int64Attribute {
		return schema.Int64Attribute{Description: description, Optional: true, Computed: true,
			Default: int64default.StaticInt64(defaultValue), Validators: []validator.Int64{intRange{minValue, maxValue}}}
	}
	pointerCheck := stringCheck{"Use an empty string or a canonical RFC 6901 pointer, up to 128 bytes and 32 segments.", validPointer}
	return map[string]schema.Attribute{
		"id":          schema.StringAttribute{Computed: true, Description: "Webhook endpoint UUID."},
		"project_id":  schema.StringAttribute{Required: true, Description: "Parent project UUID.", Validators: []validator.String{uuidCheck}},
		"name":        schema.StringAttribute{Required: true, Description: "Immutable webhook endpoint name."},
		"description": stringSetting("Webhook endpoint description.", "", stringCheck{"Use up to 1024 bytes without control or format characters except tabs and line breaks.", validDescription}),
		"url":         schema.StringAttribute{Computed: true, Description: "Ingress URL returned by the Hub. This provider never calls it."},
		"auth": stringSetting("Authentication mode. Only hub_token is managed. Create or rotate HMAC credentials outside Terraform.",
			hubTokenAuth, stringCheck{"Only hub_token is supported. Use a webhook endpoint data source to read HMAC metadata.", func(value string) bool { return value == hubTokenAuth }}),
		"allow_project_agents": schema.BoolAttribute{
			Optional: true, Computed: true, Default: booldefault.StaticBool(false),
			Description: "Allow eligible agents in the project to send to this hub_token endpoint.",
		},
		"signature_mode":        stringSetting("Signature mode stored by the Hub.", defaultSignature, stringCheck{"Use scion_v1, github_v1, or stripe_v1.", validSignature}),
		"type_path":             stringSetting("JSON pointer used to derive event type.", "", pointerCheck),
		"subject_path":          stringSetting("JSON pointer used to derive event subject.", "", pointerCheck),
		"dedup_path":            stringSetting("JSON pointer used to derive the deduplication key.", "", pointerCheck),
		"max_body_bytes":        intSetting("Maximum request body size in bytes.", defaultBodyBytes, 1, 1048576),
		"rate_per_second":       intSetting("Ingress requests per second. Zero uses the Hub default.", 0, 0, 10),
		"rate_burst":            intSetting("Ingress burst limit. Zero uses the Hub default.", 0, 0, 60),
		"replay_window_seconds": intSetting("Replay window in seconds.", defaultReplayWindow, 30, 900),
		"status":                schema.StringAttribute{Computed: true, Description: "Current endpoint status: active or disabled."},
		"config_version":        schema.Int64Attribute{Computed: true, Description: "Hub configuration version. Read-only; the API does not offer a write precondition."},
		"secret_version":        schema.Int64Attribute{Computed: true, Description: "Signing secret version, without the secret value."},
		"secret_rotated_at":     schema.StringAttribute{Computed: true, Description: "Most recent secret rotation time, if any."},
		"bound_agent_id":        schema.StringAttribute{Optional: true, Description: "Bound agent UUID. Set together with bound_lifetime.", Validators: []validator.String{uuidCheck}},
		"bound_agent_name":      schema.StringAttribute{Computed: true, Description: "Name of the bound agent, if available."},
		"bound_lifetime": schema.StringAttribute{Optional: true, Description: "Bound endpoint lifetime. Set together with bound_agent_id.",
			Validators: []validator.String{stringCheck{"Use agent or persistent.", validLifetime}}},
		"last_received_at": schema.StringAttribute{Computed: true, Description: "Most recent receive time returned by the Hub."},
		"receive_count":    schema.Int64Attribute{Computed: true, Description: "Hub receive count."},
		"reject_count":     schema.Int64Attribute{Computed: true, Description: "Hub reject count."},
		"created_by":       schema.StringAttribute{Computed: true, Description: "Creator ID returned by the Hub."},
		"created_at":       schema.StringAttribute{Computed: true, Description: "Creation time returned by the Hub."},
		"updated_at":       schema.StringAttribute{Computed: true, Description: "Last update time returned by the Hub."},
	}
}

func resourceAttributes() map[string]schema.Attribute {
	attributes := endpointAttributes()
	attributes["project_id"] = schema.StringAttribute{
		Required: true, Description: "Parent project UUID.", Validators: []validator.String{uuidCheck},
		PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
	}
	attributes["name"] = schema.StringAttribute{
		Required: true, Description: "Immutable webhook endpoint name.",
		Validators:    []validator.String{stringCheck{"Use a name of up to 128 bytes without surrounding whitespace, slashes, control or format characters.", validName}},
		PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
	}
	return attributes
}

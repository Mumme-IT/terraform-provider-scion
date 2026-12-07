package membership

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type stringCheck struct {
	description string
	valid       func(string) bool
}

func (v stringCheck) Description(context.Context) string         { return v.description }
func (v stringCheck) MarkdownDescription(context.Context) string { return v.description }

func (v stringCheck) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if !req.ConfigValue.IsNull() && !req.ConfigValue.IsUnknown() && !v.valid(req.ConfigValue.ValueString()) {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid "+req.Path.String(), v.description)
	}
}

var uuidCheck = stringCheck{"Use a canonical lowercase UUID.", canonicalUUID.MatchString}

func requiredUUID(description string) schema.StringAttribute {
	return schema.StringAttribute{
		Required: true, Description: description, Validators: []validator.String{uuidCheck},
		PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
	}
}

func configuredClient(data any, diags *diag.Diagnostics) *hub.Client {
	if data == nil {
		return nil
	}
	client, ok := data.(*hub.Client)
	if !ok || client == nil {
		diags.AddError("Scion membership client unavailable", "Expected a configured Scion Hub client.")
	}
	return client
}

// State can only prove absence in the same Hub and caller namespace that
// returned the original binding. It must not be silently rebound by an alias
// change. Hash the namespace; never put the authorization token in state.
const scopeKey = "membership_scope"

type privateReader interface {
	GetKey(context.Context, string) ([]byte, diag.Diagnostics)
}

type privateWriter interface {
	SetKey(context.Context, string, []byte) diag.Diagnostics
}

func readScope(ctx context.Context, client *hub.Client, previous privateReader, diags *diag.Diagnostics) string {
	me, err := caller(ctx, client)
	if err != nil {
		diags.AddError("Cannot verify membership credential", err.Error())
		return ""
	}
	scope := fmt.Sprintf("%x", sha256.Sum256([]byte(client.Endpoint()+"\x00"+me.PrincipalKind+"\x00"+me.ID)))
	if previous != nil {
		raw, diagnostics := previous.GetKey(ctx, scopeKey)
		diags.Append(diagnostics...)
		var saved string
		if !diagnostics.HasError() && (json.Unmarshal(raw, &saved) != nil || saved != scope) {
			diags.AddError("Membership Hub or caller changed", "Use the same Hub and identity that created or imported this binding.")
		}
	}
	return scope
}

func saveScope(ctx context.Context, private privateWriter, scope string, diags *diag.Diagnostics) {
	raw, _ := json.Marshal(scope)
	diags.Append(private.SetKey(ctx, scopeKey, raw)...)
}

func stringValue(value string) types.String {
	if value == "" {
		return types.StringNull()
	}
	return types.StringValue(value)
}

func timeValue(value *time.Time) types.String {
	if value == nil {
		return types.StringNull()
	}
	return types.StringValue(value.UTC().Format(time.RFC3339Nano))
}

func parseTime(value types.String) (*time.Time, error) {
	if value.IsNull() {
		return nil, nil
	}
	parsed, err := time.Parse(time.RFC3339Nano, value.ValueString())
	if value.IsUnknown() || err != nil || !timeValue(&parsed).Equal(value) {
		return nil, errors.New("use a canonical UTC RFC 3339 timestamp ending in Z, or omit the bound")
	}
	return &parsed, nil
}

func possiblyApplied(resp hub.Response) bool {
	return resp.StatusCode == 0 || resp.StatusCode >= http.StatusInternalServerError ||
		resp.StatusCode == http.StatusNotFound || resp.StatusCode >= 200 && resp.StatusCode < 300
}

func writeFailure(resp hub.Response, err error, candidate string) string {
	message := err.Error()
	if possiblyApplied(resp) {
		message += ". The write outcome was not confirmed. Inspect this project before retrying."
	}
	if candidate != "" {
		message += " Verify the binding before importing " + candidate + "."
	}
	return message + " No second write was sent."
}

// Confirm a delete through the same list used to establish ownership. Failed
// authorization or an incomplete list must never look like an absent binding.
func deleteBinding(ctx context.Context, client *hub.Client, segments []string, absent func() (bool, error)) error {
	resp, err := request(ctx, client, hub.Request{Method: http.MethodDelete, Segments: segments}, http.StatusNoContent, nil)
	if err != nil && !possiblyApplied(resp) {
		return errors.New(writeFailure(resp, err, ""))
	}
	gone, readErr := absent()
	if readErr == nil && gone {
		return nil
	}
	if readErr == nil {
		readErr = errors.New("the collection still contains the binding")
	}
	if err != nil {
		return fmt.Errorf("%s Read-back: %w.", writeFailure(resp, err, ""), readErr)
	}
	return fmt.Errorf("the Hub acknowledged the DELETE but absence could not be verified: %w. No second write was sent", readErr)
}

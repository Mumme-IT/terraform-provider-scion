package broker

import (
	"context"
	"time"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var pathBrokerID = path.Root("broker_id")

func configuredClient(data any, diagnostics *diag.Diagnostics) *hub.Client {
	if data == nil {
		return nil
	}
	client, ok := data.(*hub.Client)
	if !ok || client == nil {
		diagnostics.AddError("Unexpected Scion provider configuration", "This operation requires a configured Hub client.")
		return nil
	}
	return client
}

type uuidValidator struct{}

func (uuidValidator) Description(context.Context) string {
	return "Must be a canonical lowercase UUID."
}

func (v uuidValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (v uuidValidator) ValidateString(ctx context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if !req.ConfigValue.IsNull() && !req.ConfigValue.IsUnknown() && !canonicalUUID.MatchString(req.ConfigValue.ValueString()) {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid UUID", v.Description(ctx))
	}
}

func timestampValue(timestamp time.Time) types.String {
	if timestamp.IsZero() {
		return types.StringNull()
	}
	return types.StringValue(timestamp.UTC().Format(time.RFC3339Nano))
}

package credentials

import (
	"context"
	"errors"
	"fmt"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// WriteOnlyAttributes defines the secret input and its non-secret change signal.
// The caller must enforce the signal and read the value only for a value write.
func WriteOnlyAttributes(valueDescription, versionDescription string) (schema.StringAttribute, schema.Int64Attribute) {
	return schema.StringAttribute{Optional: true, Sensitive: true, WriteOnly: true, Description: valueDescription},
		schema.Int64Attribute{Optional: true, Description: versionDescription}
}

// ReadWriteOnly reads the input from apply-time configuration, never plan or state.
func ReadWriteOnly(ctx context.Context, config tfsdk.Config, name string, diagnostics *diag.Diagnostics) (string, bool) {
	var value types.String
	attribute := path.Root(name)
	if config.GetAttribute(ctx, attribute, &value).HasError() || value.IsNull() || value.IsUnknown() || value.ValueString() == "" {
		diagnostics.AddAttributeError(attribute, "Write-only value required", "Supply a non-empty write-only value for this operation. Terraform supports ephemeral inputs here.")
		return "", false
	}
	return value.ValueString(), true
}

// RequestFailure reports HTTP status without interpolating free-form Hub text
// or identifiers. A Hub may echo submitted material even in a header or code.
func RequestFailure(status int, err error) string {
	if status == 0 {
		return "The Hub HTTPS exchange could not be completed."
	}
	detail := fmt.Sprintf("The Hub returned HTTP %d.", status)
	switch status {
	case 200, 201, 202, 204:
		detail += " The response did not match the expected contract."
	case 401:
		detail += " Check the configured Hub credential."
	case 403:
		detail += " Check scope permissions and whether this operation requires an interactive credential."
	}
	var apiError *hub.APIError
	if errors.As(err, &apiError) && apiError.RetryAfter != nil {
		detail += " Retry-After: " + apiError.RetryAfter.String() + "."
	}
	return detail
}

package serviceaccount

import (
	"context"
	"fmt"
	"net/http"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/action"
	"github.com/hashicorp/terraform-plugin-framework/action/schema"
)

// NewVerifyAction returns the explicit GCP registration verification action.
func NewVerifyAction() action.Action {
	return &verifyAction{}
}

type verifyAction struct {
	client *hub.Client
}

var (
	_ action.ActionWithConfigure      = (*verifyAction)(nil)
	_ action.ActionWithValidateConfig = (*verifyAction)(nil)
)

func (*verifyAction) Metadata(_ context.Context, req action.MetadataRequest, resp *action.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_gcp_service_account_verify"
}

func (*verifyAction) Schema(_ context.Context, _ action.SchemaRequest, resp *action.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Asks Scion to verify impersonation for an existing registration. The Hub probes Google IAM with a short-lived access token and does not return the token. Run this action explicitly; refresh reads the recorded result.",
		Attributes: map[string]schema.Attribute{
			"id":       schema.StringAttribute{Required: true, Description: "Scion registration UUID."},
			"scope":    schema.StringAttribute{Required: true, Description: "Registration scope: hub, project, or user."},
			"scope_id": schema.StringAttribute{Optional: true, Description: scopeIDDescription},
		},
	}
}

func (a *verifyAction) Configure(_ context.Context, req action.ConfigureRequest, resp *action.ConfigureResponse) {
	configure(req.ProviderData, &a.client, &resp.Diagnostics)
}

func (*verifyAction) ValidateConfig(ctx context.Context, req action.ValidateConfigRequest, resp *action.ValidateConfigResponse) {
	var config selector
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if !resp.Diagnostics.HasError() {
		validateSelector(config, &resp.Diagnostics)
	}
}

func (a *verifyAction) Invoke(ctx context.Context, req action.InvokeRequest, resp *action.InvokeResponse) {
	var config selector
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if !resp.Diagnostics.HasError() {
		validateSelector(config, &resp.Diagnostics)
	}
	if resp.Diagnostics.HasError() {
		return
	}
	target, err := config.locator()
	if err != nil {
		resp.Diagnostics.AddError("Invalid GCP registration verification target", err.Error())
		return
	}
	if _, err := readCaller(ctx, a.client, target, ""); err != nil {
		resp.Diagnostics.AddError("Cannot verify GCP registration", err.Error())
		return
	}
	if _, err := readItem(ctx, a.client, target); err != nil {
		resp.Diagnostics.AddError("Cannot verify GCP registration", fmt.Sprintf("%s: %s", target, err))
		return
	}

	var result registration
	segments := append(target.itemRoute(), "verify")
	err = request(ctx, a.client, hub.Request{Method: http.MethodPost, Segments: segments}, http.StatusOK, &result)
	if err != nil {
		resp.Diagnostics.AddError("GCP verification failed or could not be confirmed",
			fmt.Sprintf("%s: %s. Refresh to see the last recorded result.", target, err))
		return
	}
	if err := target.checkIdentity(result); err != nil {
		resp.Diagnostics.AddError("GCP verification could not be confirmed", err.Error())
		return
	}
	if result.Verified == nil || !*result.Verified || result.VerificationStatus != "verified" {
		resp.Diagnostics.AddError("GCP verification could not be confirmed", "The Hub did not report successful verification. Refresh to see the last recorded result.")
	}
}

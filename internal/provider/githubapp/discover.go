package githubapp

import (
	"context"
	"fmt"
	"net/http"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/action"
	"github.com/hashicorp/terraform-plugin-framework/action/schema"
)

type discoverInstallationsAction struct {
	actionClient
}

var _ action.ActionWithConfigure = (*discoverInstallationsAction)(nil)

// NewDiscoverInstallationsAction constructs the Hub GitHub App installation discovery action.
func NewDiscoverInstallationsAction() action.Action {
	return &discoverInstallationsAction{}
}

func (*discoverInstallationsAction) Metadata(_ context.Context, req action.MetadataRequest, resp *action.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_github_installations_discover"
}

func (*discoverInstallationsAction) Schema(_ context.Context, _ action.SchemaRequest, resp *action.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Discovers GitHub App installations, updates Hub installation records, and can associate projects. Requires a user credential with " + updatePermission + " in Hub scope.",
	}
}

func (a *discoverInstallationsAction) Invoke(ctx context.Context, _ action.InvokeRequest, resp *action.InvokeResponse) {
	const operation = "Could not discover GitHub App installations"
	var result struct {
		Total *int `json:"total"`
	}
	if !request(ctx, a.client, hub.Request{
		Method:   http.MethodPost,
		Segments: []string{"github-app", "installations", "discover"},
	}, &result, operation, &resp.Diagnostics) {
		return
	}
	if result.Total == nil || *result.Total < 0 {
		resp.Diagnostics.AddError(operation, "The Hub response did not contain a valid installation count. "+actionStateHint)
		return
	}
	if resp.SendProgress != nil {
		resp.SendProgress(action.InvokeProgressEvent{Message: fmt.Sprintf(
			"The Hub reported %d installation(s) from discovery. Read the Hub installation data for current status.", *result.Total)})
	}
}

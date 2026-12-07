package githubapp

import (
	"context"
	"fmt"
	"net/http"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/action"
	"github.com/hashicorp/terraform-plugin-framework/action/schema"
)

type syncPermissionsAction struct {
	actionClient
}

var _ action.ActionWithConfigure = (*syncPermissionsAction)(nil)

// NewSyncPermissionsAction constructs the Hub GitHub App permission sync action.
func NewSyncPermissionsAction() action.Action {
	return &syncPermissionsAction{}
}

func (*syncPermissionsAction) Metadata(_ context.Context, req action.MetadataRequest, resp *action.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_github_app_sync_permissions"
}

func (*syncPermissionsAction) Schema(_ context.Context, _ action.SchemaRequest, resp *action.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Refreshes the Hub's GitHub App permissions and can mark affected projects degraded. Requires a user credential with " + updatePermission + " in Hub scope.",
	}
}

func (a *syncPermissionsAction) Invoke(ctx context.Context, _ action.InvokeRequest, resp *action.InvokeResponse) {
	const operation = "Could not sync GitHub App permissions"
	var result struct {
		AppPermissions map[string]string `json:"app_permissions"`
		AffectedCount  *int              `json:"affected_count"`
	}
	if !request(ctx, a.client, hub.Request{
		Method:   http.MethodPost,
		Segments: []string{"github-app", "sync-permissions"},
	}, &result, operation, &resp.Diagnostics) {
		return
	}
	if result.AffectedCount == nil || *result.AffectedCount < 0 {
		resp.Diagnostics.AddError(operation, "The Hub response did not contain a valid affected project count. "+actionStateHint)
		return
	}
	if *result.AffectedCount > 0 {
		resp.Diagnostics.AddWarning("GitHub App permissions affect projects", fmt.Sprintf(
			"The Hub reported %d project(s) with missing permissions. Review the project status in the Hub.", *result.AffectedCount))
	}
	if resp.SendProgress != nil {
		resp.SendProgress(action.InvokeProgressEvent{Message: fmt.Sprintf(
			"The Hub reported %d app permission(s) and %d project(s) affected.", len(result.AppPermissions), *result.AffectedCount)})
	}
}

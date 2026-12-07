package membership

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/action"
	"github.com/hashicorp/terraform-plugin-framework/action/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
)

// NewProjectTransferOwnershipAction performs one explicitly requested transfer.
func NewProjectTransferOwnershipAction() action.Action { return &transferOwnershipAction{} }

type transferOwnershipAction struct{ client *hub.Client }

var _ action.ActionWithConfigure = (*transferOwnershipAction)(nil)

type transferConfig struct {
	ProjectID       string `tfsdk:"project_id"`
	ExpectedOwnerID string `tfsdk:"expected_owner_id"`
	NewOwnerID      string `tfsdk:"new_owner_id"`
}

func (a *transferOwnershipAction) Metadata(_ context.Context, req action.MetadataRequest, resp *action.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_project_transfer_ownership"
}

func (a *transferOwnershipAction) Schema(_ context.Context, _ action.SchemaRequest, resp *action.SchemaResponse) {
	uuid := func(description string) schema.StringAttribute {
		return schema.StringAttribute{Required: true, Description: description, Validators: []validator.String{uuidCheck}}
	}
	resp.Schema = schema.Schema{
		Description: "Explicitly transfers this project's ownership from the authenticated direct owner to another user. The Hub promotes the target and downgrades the acting owner to project-member in one transaction. This action does not update Terraform state; refresh separately.",
		Attributes: map[string]schema.Attribute{
			"project_id":        uuid("Canonical project UUID."),
			"expected_owner_id": uuid("UUID of the current acting direct owner. Must match the configured credential."),
			"new_owner_id":      uuid("Canonical UUID of the user to promote. Must differ from expected_owner_id."),
		},
	}
}

func (a *transferOwnershipAction) Configure(_ context.Context, req action.ConfigureRequest, resp *action.ConfigureResponse) {
	a.client = configuredClient(req.ProviderData, &resp.Diagnostics)
}

func (a *transferOwnershipAction) Invoke(ctx context.Context, req action.InvokeRequest, resp *action.InvokeResponse) {
	var config transferConfig
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	projectID := config.ProjectID
	if !canonicalUUID.MatchString(projectID) || !canonicalUUID.MatchString(config.ExpectedOwnerID) ||
		!canonicalUUID.MatchString(config.NewOwnerID) || config.ExpectedOwnerID == config.NewOwnerID {
		resp.Diagnostics.AddError("Invalid ownership transfer", "Supply the project UUID and two distinct user UUIDs.")
		return
	}
	me, err := caller(ctx, a.client)
	if err != nil {
		resp.Diagnostics.AddError("Cannot verify ownership transfer caller", fmt.Sprintf("Project %s: %s", projectID, err))
		return
	}
	if me.ID != config.ExpectedOwnerID || (me.PrincipalKind != "user" && me.PrincipalKind != "dev") {
		resp.Diagnostics.AddError("Ownership transfer caller does not match", "The configured credential must identify the expected direct owner.")
		return
	}
	rows, err := listMembers(ctx, a.client, projectID)
	if err != nil {
		resp.Diagnostics.AddError("Cannot verify project owners", fmt.Sprintf("Project %s: %s", projectID, err))
		return
	}
	old := builtinFor(rows, "user", config.ExpectedOwnerID)
	target := builtinFor(rows, "user", config.NewOwnerID)
	now := time.Now()
	if old == nil || old.RoleName != ownerRole || !old.active(now) {
		resp.Diagnostics.AddError("Expected direct owner is not active", "No ownership transfer request was sent.")
		return
	}
	if target != nil && target.RoleName == ownerRole {
		resp.Diagnostics.AddError("Transfer target is already an owner", "No ownership transfer request was sent.")
		return
	}
	if target != nil && !target.active(now) {
		resp.Diagnostics.AddError("Transfer target has an inactive binding", "The Hub preserves the target's existing time window. Activate the binding before transferring ownership.")
		return
	}

	var ack struct {
		resultFlags
		NewOwner *roleBinding `json:"newOwnerBinding"`
		OldOwner *roleBinding `json:"oldOwnerBinding"`
	}
	body := struct {
		NewOwnerID string `json:"newOwnerId"`
	}{config.NewOwnerID}
	meta, err := request(ctx, a.client, hub.Request{
		Method: http.MethodPost, Segments: projectPath(projectID, "transfer-ownership"), Body: body,
	}, http.StatusOK, &ack)
	if err != nil && !possiblyApplied(meta) {
		resp.Diagnostics.AddError("Project ownership transfer was refused", fmt.Sprintf("Project %s: %s", projectID, writeFailure(meta, err, "")))
		return
	}
	if err == nil && (ack.incomplete() ||
		!transferBinding(ack.NewOwner, projectID, config.NewOwnerID) || !transferBinding(ack.OldOwner, projectID, me.ID) ||
		ack.OldOwner.ID == old.ID || ack.NewOwner.ID == old.ID || ack.NewOwner.ID == ack.OldOwner.ID ||
		(target != nil && ack.NewOwner.ID == target.ID) || ack.NewOwner.RoleDefinitionID != old.RoleDefinitionID ||
		!equalWindow(old.NotBefore, old.ExpiresAt, ack.OldOwner.NotBefore, ack.OldOwner.ExpiresAt) ||
		!ack.NewOwner.active(time.Now())) {
		err = responseError(meta, "the Hub did not confirm both replacement bindings in this project")
	}
	readErr := a.verifyTransfer(ctx, config, ack.NewOwner, ack.OldOwner)
	if err != nil || readErr != nil {
		detail := "Project " + projectID + ": "
		if err != nil {
			detail += writeFailure(meta, err, "") + " "
		}
		if readErr != nil {
			detail += "Read-back: " + readErr.Error() + ". "
		}
		resp.Diagnostics.AddError("Cannot confirm project ownership transfer", detail+"Inspect the project's owners before invoking again.")
		return
	}
	if resp.SendProgress != nil {
		resp.SendProgress(action.InvokeProgressEvent{Message: "Verified both new project bindings. Refresh separately to update Terraform observations."})
	}
}

func transferBinding(b *roleBinding, projectID, userID string) bool {
	return b != nil && b.valid(projectID) && b.PrincipalType == "user" && b.PrincipalID == userID
}

func (a *transferOwnershipAction) verifyTransfer(ctx context.Context, config transferConfig, ackNew, ackOld *roleBinding) error {
	rows, err := listMembers(ctx, a.client, config.ProjectID)
	if err != nil {
		return err
	}
	newOwner := builtinFor(rows, "user", config.NewOwnerID)
	oldOwner := builtinFor(rows, "user", config.ExpectedOwnerID)
	if newOwner == nil || newOwner.RoleName != ownerRole || !newOwner.active(time.Now()) ||
		oldOwner == nil || oldOwner.RoleName != memberRole {
		return errors.New("the list does not show the requested promotion and demotion")
	}
	if ackNew == nil || ackOld == nil {
		return errors.New("the list shows the requested roles, but cannot prove who made the change")
	}
	if newOwner.ID != ackNew.ID || oldOwner.ID != ackOld.ID ||
		newOwner.RoleDefinitionID != ackNew.RoleDefinitionID || oldOwner.RoleDefinitionID != ackOld.RoleDefinitionID ||
		!equalWindow(newOwner.NotBefore, newOwner.ExpiresAt, ackNew.NotBefore, ackNew.ExpiresAt) ||
		!equalWindow(oldOwner.NotBefore, oldOwner.ExpiresAt, ackOld.NotBefore, ackOld.ExpiresAt) {
		return errors.New("the list does not match the acknowledged binding UUIDs and roles")
	}
	return nil
}

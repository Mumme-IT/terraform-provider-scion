package ruleproposal

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/action"
	"github.com/hashicorp/terraform-plugin-framework/action/schema"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// NewApprove returns the explicit action that approves a trigger rule proposal.
func NewApprove() action.Action {
	return &decisionAction{decision: "approve", status: approved}
}

// NewReject returns the explicit action that rejects a trigger rule proposal.
func NewReject() action.Action {
	return &decisionAction{decision: "reject", status: rejected}
}

// NewWithdraw returns the explicit action that lets an agent withdraw its proposal.
func NewWithdraw() action.Action {
	return &decisionAction{decision: "withdraw", status: withdrawn}
}

type decisionAction struct {
	decision string
	status   string
	client   *hub.Client
}

var (
	_ action.ActionWithConfigure      = (*decisionAction)(nil)
	_ action.ActionWithValidateConfig = (*decisionAction)(nil)
)

type decisionInput struct {
	projectID, proposalID string
	digest                string
	revision              types.Int64
	reason                string
}

type approveBody struct {
	ContentDigest string `json:"contentDigest"`
	BaseRevision  *int64 `json:"baseRevision,omitempty"`
}

type reasonBody struct {
	Reason string `json:"reason"`
}

func (a *decisionAction) Metadata(_ context.Context, req action.MetadataRequest, resp *action.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_rule_proposal_" + a.decision
}

func (a *decisionAction) Schema(_ context.Context, _ action.SchemaRequest, resp *action.SchemaResponse) {
	fields := map[string]schema.Attribute{
		"project_id":  schema.StringAttribute{Required: true, Description: "Project UUID."},
		"proposal_id": schema.StringAttribute{Required: true, Description: "Trigger rule proposal UUID in that project."},
	}
	var permissions string
	switch a.status {
	case approved:
		fields["content_digest"] = schema.StringAttribute{
			Required:    true,
			Description: "SHA-256 digest of the proposal content reviewed in the Hub. The provider checks the digest before submitting approval.",
		}
		fields["base_revision"] = schema.Int64Attribute{
			Optional:    true,
			Description: "Expected target revision for an update, enable, or delete proposal. Omit for a create proposal.",
		}
		permissions = "Requires a user with trigger.create. Updating or enabling also requires trigger.update; deleting requires trigger.delete."
	case rejected:
		permissions = "Requires a user with trigger.create in the project."
	case withdrawn:
		permissions = "Only the proposing agent can withdraw its proposal."
	}
	if a.status != approved {
		fields["reason"] = schema.StringAttribute{
			Optional:    true,
			Description: "Optional reason recorded in the Hub audit log. Do not include secrets.",
		}
	}
	resp.Schema = schema.Schema{
		Description: fmt.Sprintf("Sets a pending trigger rule proposal to %s on explicit invocation. Requires the hub.rule_proposals experiment. %s", a.status, permissions),
		Attributes:  fields,
	}
}

func (a *decisionAction) Configure(_ context.Context, req action.ConfigureRequest, resp *action.ConfigureResponse) {
	a.client = configuredClient(req.ProviderData, &resp.Diagnostics)
}

func (a *decisionAction) ValidateConfig(ctx context.Context, req action.ValidateConfigRequest, resp *action.ValidateConfigResponse) {
	a.readConfig(ctx, req.Config, true, &resp.Diagnostics)
}

func (a *decisionAction) readConfig(ctx context.Context, config tfsdk.Config, allowUnknown bool, diags *diag.Diagnostics) decisionInput {
	project := readString(ctx, config, "project_id", validConfiguredUUID, false, allowUnknown, diags)
	id := readString(ctx, config, "proposal_id", validConfiguredUUID, false, allowUnknown, diags)
	input := decisionInput{
		projectID:  strings.ToLower(project.ValueString()),
		proposalID: strings.ToLower(id.ValueString()),
	}
	if a.status != approved {
		input.reason = readString(ctx, config, "reason", nil, true, allowUnknown, diags).ValueString()
		return input
	}
	input.digest = readString(ctx, config, "content_digest", configDigest, false, allowUnknown, diags).ValueString()
	attribute := path.Root("base_revision")
	conversion := config.GetAttribute(ctx, attribute, &input.revision)
	diags.Append(conversion...)
	if !conversion.HasError() && !input.revision.IsNull() {
		if input.revision.IsUnknown() {
			if !allowUnknown {
				diags.AddAttributeError(attribute, "Unknown rule proposal base revision", "The base revision must be known before contacting the Hub.")
			}
		} else if input.revision.ValueInt64() < 1 {
			diags.AddAttributeError(attribute, "Invalid rule proposal base revision", "Supply a positive base revision or omit the attribute.")
		}
	}
	return input
}

func configDigest(digest string) string {
	if !digestPattern.MatchString(digest) {
		return "Supply the reviewed digest as sha256: followed by 64 lowercase hexadecimal digits."
	}
	return ""
}

func (a *decisionAction) Invoke(ctx context.Context, req action.InvokeRequest, resp *action.InvokeResponse) {
	input := a.readConfig(ctx, req.Config, false, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if a.client == nil {
		resp.Diagnostics.AddError("Scion rule proposal action is not configured", "Configure the Scion provider before invoking this action.")
		return
	}
	identity := "Proposal " + input.projectID + "/" + input.proposalID
	before, err := readProposal(ctx, a.client, input.projectID, input.proposalID)
	if err != nil {
		resp.Diagnostics.AddError("Cannot verify Scion rule proposal before decision", fmt.Sprintf("%s: %s. No decision request was sent.", identity, err))
		return
	}
	var body any
	if a.status == approved {
		if input.digest != before.ContentDigest || (!input.revision.IsNull() && (before.BaseRevision == nil || *before.BaseRevision != input.revision.ValueInt64())) {
			resp.Diagnostics.AddError("Scion rule proposal differs from reviewed content", identity+": the digest or base revision does not match. No decision request was sent.")
			return
		}
		body = approveBody{ContentDigest: input.digest, BaseRevision: before.BaseRevision}
	} else if input.reason != "" {
		body = reasonBody{Reason: input.reason}
	}
	switch before.Status {
	case a.status:
		progress(resp, fmt.Sprintf("%s is already %s. No decision request was sent.", identity, a.status))
		return
	case pending:
	default:
		resp.Diagnostics.AddError("Scion rule proposal is not pending", fmt.Sprintf("%s is %s; %s requires pending. No decision request was sent.", identity, before.Status, a.decision))
		return
	}
	if ctx.Err() != nil {
		resp.Diagnostics.AddError("Scion rule proposal action canceled", identity+": no decision request was sent.")
		return
	}

	// Submit once. The Hub atomically decides a pending proposal and applies any
	// approved trigger change. A second POST cannot verify the first outcome.
	ack, response, writeErr := requestProposal(ctx, a.client, hub.Request{
		Method:   http.MethodPost,
		Segments: append(itemPath(input.projectID, input.proposalID), a.decision),
		Body:     body,
	}, input.projectID, input.proposalID)
	if writeErr == nil {
		if err := verifyDecision(before, ack, a.status); err != nil {
			writeErr = withRequestID(err, response)
		}
	}
	a.readBack(ctx, resp, identity, before, response, writeErr)
}

func (a *decisionAction) readBack(ctx context.Context, resp *action.InvokeResponse, identity string, before proposal, response hub.Response, writeErr error) {
	readErr := ctx.Err()
	var verificationErr error
	if readErr == nil {
		var current proposal
		current, readErr = readProposal(ctx, a.client, before.ProjectID, before.ID)
		if readErr == nil {
			verificationErr = verifyDecision(before, current, a.status)
		}
	}

	switch {
	case writeErr == nil && readErr == nil && verificationErr == nil:
		progress(resp, fmt.Sprintf("%s is %s. Refresh separately to update Terraform observations.", identity, a.status))
	case writeErr == nil && readErr != nil:
		resp.Diagnostics.AddWarning("Scion rule proposal decision acknowledged; read-back unavailable",
			fmt.Sprintf("%s: the Hub acknowledged %s, but read-back failed: %s. The provider did not repeat the request.", identity, a.status, readErr))
	case writeErr == nil:
		resp.Diagnostics.AddError("Scion rule proposal read-back contradicted the decision",
			fmt.Sprintf("%s: %s. The provider did not repeat the request.", identity, verificationErr))
	case readErr == nil && verificationErr == nil && uncertainWrite(response, writeErr):
		resp.Diagnostics.AddWarning("Scion rule proposal decision observed after uncertain response",
			fmt.Sprintf("%s: read-back observed %s, but the write did not confirm who decided it: %s. The provider did not repeat the request.", identity, a.status, writeErr))
	default:
		observation := "Read-back observed the requested decision; it does not establish that this request made it."
		if readErr != nil {
			observation = fmt.Sprintf("Read-back failed: %s.", readErr)
		} else if verificationErr != nil {
			observation = fmt.Sprintf("Read-back: %s.", verificationErr)
		}
		resp.Diagnostics.AddError("Scion rule proposal decision not confirmed",
			fmt.Sprintf("%s: %s. %s The provider did not repeat the request.", identity, writeErr, observation))
	}
}

func verifyDecision(before, after proposal, status string) error {
	if before.ContentDigest != after.ContentDigest || before.Verb != after.Verb ||
		!equalOptional(before.TargetID, after.TargetID) || !equalOptional(before.BaseRevision, after.BaseRevision) {
		return errors.New("the response did not match the proposal checked before the decision")
	}
	if after.Status != status {
		return fmt.Errorf("the Hub reported %s instead of %s", after.Status, status)
	}
	return nil
}

func equalOptional[T comparable](left, right *T) bool {
	if left == nil || right == nil {
		return left == right
	}
	return *left == *right
}

func uncertainWrite(response hub.Response, err error) bool {
	if response.StatusCode == 0 || response.StatusCode >= http.StatusInternalServerError {
		return true
	}
	var apiError *hub.APIError
	return errors.As(err, &apiError) && apiError.StatusCode == http.StatusConflict && apiError.Code == "proposal_not_pending"
}

func progress(resp *action.InvokeResponse, message string) {
	if resp.SendProgress != nil {
		resp.SendProgress(action.InvokeProgressEvent{Message: message})
	}
}

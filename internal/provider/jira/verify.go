package jira

import (
	"context"
	"errors"
	"net/http"

	"github.com/hashicorp/terraform-plugin-framework/action"
	"github.com/hashicorp/terraform-plugin-framework/action/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// NewServiceAccountVerifyAction explicitly verifies a Jira service account.
func NewServiceAccountVerifyAction() action.Action { return &verifyAction{} }

// NewProjectVerifyAction explicitly verifies a Scion project's Jira bindings.
func NewProjectVerifyAction() action.Action { return &verifyAction{project: true} }

type verifyAction struct {
	clientData
	project bool
}

var _ action.ActionWithConfigure = (*verifyAction)(nil)

func (a *verifyAction) Metadata(_ context.Context, req action.MetadataRequest, resp *action.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_jira_service_account_verify"
	if a.project {
		resp.TypeName = req.ProviderTypeName + "_project_jira_verify"
	}
}

func (a *verifyAction) target() (attribute, description string) {
	if a.project {
		return "project_id", "Verifies the Jira bindings of a Scion project. Requires a Scion interactive session and project.update or hub.jira.update."
	}
	return "id", "Verifies a registered Jira service account. Requires a Scion interactive session and hub.jira.update."
}

func (a *verifyAction) Schema(_ context.Context, _ action.SchemaRequest, resp *action.SchemaResponse) {
	attr, desc := a.target()
	resp.Schema = schema.Schema{Description: desc + " Refresh the corresponding data source to read the recorded status.",
		Attributes: map[string]schema.Attribute{attr: schema.StringAttribute{Required: true, Validators: []validator.String{uuidValidator}}}}
}

func (a *verifyAction) Configure(_ context.Context, req action.ConfigureRequest, resp *action.ConfigureResponse) {
	a.configure(req.ProviderData, &resp.Diagnostics)
}

func (a *verifyAction) Invoke(ctx context.Context, req action.InvokeRequest, resp *action.InvokeResponse) {
	attr, _ := a.target()
	var id types.String
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root(attr), &id)...)
	if resp.Diagnostics.HasError() {
		return
	}
	value := id.ValueString()
	if !validUUID(value) {
		resp.Diagnostics.AddAttributeError(path.Root(attr), "Invalid Jira verify target", "Use a canonical lowercase UUID.")
		return
	}
	var err error
	if a.project {
		err = a.verifyProject(ctx, value)
	} else {
		err = a.verifyAccount(ctx, value)
	}
	addError(&resp.Diagnostics, "Cannot confirm Jira verification", err)
}

func (a *verifyAction) verifyAccount(ctx context.Context, id string) error {
	if _, err := a.currentScope(ctx, "", true); err != nil {
		return err
	}
	before, err := a.readAccount(ctx, id)
	if err != nil {
		return err
	}
	if before.ID == "" {
		return errors.New("The account is absent from the complete authorized list.")
	}
	var result account
	err = a.request(ctx, http.MethodPost, append(accountItem(id), "verify"), nil, &result, http.StatusOK)
	if err != nil {
		return err
	}
	if !result.valid() || result.ID != id || result.AccountID != before.AccountID {
		return errors.New("The Hub did not confirm the intended Jira service account.")
	}
	failed := result.Status.State != "ok" || (result.Status.MCPOK != nil && !*result.Status.MCPOK) ||
		(result.Status.MCPReadOK != nil && !*result.Status.MCPReadOK)
	if failed {
		return errors.New("The Hub did not report successful Jira service account verification. Refresh its recorded status.")
	}
	return nil
}

func (a *verifyAction) verifyProject(ctx context.Context, id string) error {
	if _, err := a.currentScope(ctx, id, true); err != nil {
		return err
	}
	before, err := a.readProject(ctx, id)
	if err != nil {
		return err
	}
	if err = before.requirePermission(false); err != nil {
		return err
	}
	if !*before.Linked || !*before.CloudIDResolved || len(before.Bindings) == 0 {
		return errors.New("The project must have an assigned Jira account, resolved Cloud site, and at least one binding.")
	}
	for _, row := range before.Bindings {
		if row.CloudID != before.CloudID {
			return errors.New("The project has a binding that belongs to a previous Jira Cloud site.")
		}
	}
	var result projectJira
	err = a.request(ctx, http.MethodPost, append(projectRoute(id), "verify"), nil, &result, http.StatusOK)
	if err != nil {
		return err
	}
	if result.valid() != nil || !*result.Linked || result.CloudID != before.CloudID ||
		result.ServiceAccount.ID != before.ServiceAccount.ID || len(result.Bindings) != len(before.Bindings) {
		return errors.New("The Hub did not confirm the intended Jira project link and bindings.")
	}
	for _, row := range before.Bindings {
		b := result.binding(row.JiraProjectID)
		if b.ID != row.ID || b.CloudID != row.CloudID || b.State != "ok" {
			return errors.New("The Hub did not report successful verification for every binding. Refresh project Jira status.")
		}
	}
	return nil
}

package broker

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strings"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/action"
	"github.com/hashicorp/terraform-plugin-framework/action/schema"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// NewRuntimeBrokerUpdateAction returns an explicit update for runtime broker metadata.
func NewRuntimeBrokerUpdateAction() action.Action {
	return &runtimeBrokerUpdateAction{}
}

type runtimeBrokerUpdateAction struct {
	client *hub.Client
}

var (
	_ action.ActionWithConfigure      = (*runtimeBrokerUpdateAction)(nil)
	_ action.ActionWithValidateConfig = (*runtimeBrokerUpdateAction)(nil)
)

type brokerUpdateConfig struct {
	BrokerID types.String `tfsdk:"broker_id"`
	Name     types.String `tfsdk:"name"`
	Labels   types.Map    `tfsdk:"labels"`
}

func (a *runtimeBrokerUpdateAction) Metadata(_ context.Context, req action.MetadataRequest, resp *action.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_runtime_broker_update"
}

func (a *runtimeBrokerUpdateAction) Schema(_ context.Context, _ action.SchemaRequest, resp *action.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Updates name or labels on an existing runtime broker when explicitly invoked. Requires Terraform 1.14 or later and a Hub credential admitted for broker metadata updates. Verify the result with a runtime broker data source.",
		Attributes: map[string]schema.Attribute{
			"broker_id": schema.StringAttribute{Required: true, Validators: []validator.String{uuidValidator{}}},
			"name":      schema.StringAttribute{Optional: true, Description: "New broker name. Omit to keep the current name."},
			"labels": schema.MapAttribute{
				Optional: true, ElementType: types.StringType,
				Description: "Replaces all user-managed labels. Omit to keep labels or use an empty map to clear them. The Hub preserves its reserved labels.",
			},
		},
	}
}

func (a *runtimeBrokerUpdateAction) Configure(_ context.Context, req action.ConfigureRequest, resp *action.ConfigureResponse) {
	a.client = configuredClient(req.ProviderData, &resp.Diagnostics)
}

func (a *runtimeBrokerUpdateAction) ValidateConfig(ctx context.Context, req action.ValidateConfigRequest, resp *action.ValidateConfigResponse) {
	var config brokerUpdateConfig
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if !resp.Diagnostics.HasError() {
		config.validate(&resp.Diagnostics)
	}
}

func (a *runtimeBrokerUpdateAction) Invoke(ctx context.Context, req action.InvokeRequest, resp *action.InvokeResponse) {
	var config brokerUpdateConfig
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	config.validate(&resp.Diagnostics)
	if config.BrokerID.IsUnknown() || config.Name.IsUnknown() || config.Labels.IsUnknown() {
		resp.Diagnostics.AddError("Unknown broker metadata update", "All supplied arguments must be known before invoking the action.")
	}
	if resp.Diagnostics.HasError() {
		return
	}

	var body struct {
		Name   string             `json:"name,omitempty"`
		Labels *map[string]string `json:"labels,omitempty"`
	}
	body.Name = config.Name.ValueString()
	if !config.Labels.IsNull() {
		var labels map[string]string
		resp.Diagnostics.Append(config.Labels.ElementsAs(ctx, &labels, false)...)
		if resp.Diagnostics.HasError() {
			return
		}
		body.Labels = &labels
	}

	id := config.BrokerID.ValueString()
	if _, err := LookupRuntimeBroker(ctx, a.client, id); err != nil {
		resp.Diagnostics.AddError("Cannot verify runtime broker before updating", err.Error())
		return
	}

	var updated struct {
		resultFlags
		RuntimeBroker
	}
	err := request(ctx, a.client, hub.Request{
		Method: http.MethodPatch, Segments: []string{"runtime-brokers", id}, Body: body,
	}, http.StatusOK, &updated)
	if err != nil {
		var apiErr *hub.APIError
		if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusForbidden {
			resp.Diagnostics.AddError("Runtime broker metadata update forbidden",
				fmt.Sprintf("Broker %s: %s. The Hub requires an admitted interactive or dev credential and broker update rights.", id, err))
			return
		}
		resp.Diagnostics.AddError("Cannot confirm runtime broker update",
			fmt.Sprintf("Broker %s: %s. Read broker metadata before retrying.", id, err))
		return
	}
	maps.DeleteFunc(updated.Labels, func(key, _ string) bool { return reservedLabel(key) })
	if updated.incomplete() || updated.ID != id || (body.Name != "" && updated.Name != body.Name) ||
		(body.Labels != nil && !maps.Equal(*body.Labels, updated.Labels)) {
		resp.Diagnostics.AddError("Runtime broker update did not match the request",
			fmt.Sprintf("Read broker %s before retrying. The Hub response did not confirm the requested metadata.", id))
	}
}

func (c brokerUpdateConfig) validate(diagnostics *diag.Diagnostics) {
	switch {
	case c.Name.IsNull() && c.Labels.IsNull():
		diagnostics.AddError("Missing broker metadata", "Configure name or labels to update.")
	case !c.Name.IsNull() && !c.Name.IsUnknown() && strings.TrimSpace(c.Name.ValueString()) == "":
		diagnostics.AddAttributeError(path.Root("name"), "Invalid broker name", "The broker name must not be blank.")
	}
	for key, element := range c.Labels.Elements() {
		if reservedLabel(key) {
			diagnostics.AddAttributeError(path.Root("labels").AtMapKey(key), "Reserved broker label", "The Hub manages this label.")
		}
		if element.IsNull() {
			diagnostics.AddAttributeError(path.Root("labels").AtMapKey(key), "Missing broker label value", "Use a string value. Omit the key to remove the label.")
		}
	}
}

func reservedLabel(key string) bool {
	return key == "scion.io/plugin" || key == "scion.io/broker-role"
}

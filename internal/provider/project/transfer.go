package project

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type inventoryItem struct {
	ID              string   `json:"id" tfsdk:"id"`
	Kind            string   `json:"kind" tfsdk:"kind"`
	Slug            string   `json:"slug" tfsdk:"slug"`
	Name            string   `json:"name" tfsdk:"name"`
	Mode            string   `json:"mode" tfsdk:"mode"`
	DefaultSelected *bool    `json:"defaultSelected" tfsdk:"default_selected"`
	Selected        *bool    `json:"selected" tfsdk:"selected"`
	DependsOn       []string `json:"dependsOn" tfsdk:"depends_on"`
	FileCount       int64    `json:"fileCount" tfsdk:"file_count"`
}

type inventoryRequirements struct {
	MinScionVersion      string   `json:"minScionVersion" tfsdk:"min_scion_version"`
	GlobalTemplates      []string `json:"globalTemplates" tfsdk:"global_templates"`
	GlobalHarnessConfigs []string `json:"globalHarnessConfigs" tfsdk:"global_harness_configs"`
	Skills               []string `json:"skills" tfsdk:"skills"`
	Profiles             []string `json:"profiles" tfsdk:"profiles"`
	Integrations         []string `json:"integrations" tfsdk:"integrations"`
}

type inventoryDefaults struct {
	Name        string `json:"name" tfsdk:"name"`
	DisplayName string `json:"displayName" tfsdk:"display_name"`
}

type inventoryState struct {
	ProjectID        types.String           `tfsdk:"project_id"`
	Include          types.Set              `tfsdk:"include"`
	Exclude          types.Set              `tfsdk:"exclude"`
	Items            []inventoryItem        `tfsdk:"items"`
	Requirements     *inventoryRequirements `tfsdk:"requirements"`
	MetadataDefaults *inventoryDefaults     `tfsdk:"metadata_defaults"`
	WarningCount     int64                  `tfsdk:"warning_count"`
}

func exportInventorySchema() schema.Schema {
	return schema.Schema{
		Description: "Reads export metadata without starting a bundle export. Requires the project.template_bundles gate and a user credential with project.update and the project.export token ceiling.",
		Attributes: map[string]schema.Attribute{
			"project_id": schema.StringAttribute{Required: true, Description: "Source project UUID."},
			"include":    schema.SetAttribute{Optional: true, ElementType: types.StringType, Description: "Inventory item IDs to include."},
			"exclude":    schema.SetAttribute{Optional: true, ElementType: types.StringType, Description: "Inventory item IDs to exclude."},
			"items": computedList(map[string]schema.Attribute{
				"id": computedString(), "kind": computedString(), "slug": computedString(), "name": computedString(),
				"mode": computedString(), "default_selected": schema.BoolAttribute{Computed: true},
				"selected": schema.BoolAttribute{Computed: true}, "depends_on": computedStrings(), "file_count": schema.Int64Attribute{Computed: true},
			}),
			"requirements": computedObject(map[string]schema.Attribute{
				"min_scion_version": computedString(), "global_templates": computedStrings(), "global_harness_configs": computedStrings(),
				"skills": computedStrings(), "profiles": computedStrings(), "integrations": computedStrings(),
			}),
			"metadata_defaults": computedObject(map[string]schema.Attribute{
				"name": computedString(), "display_name": computedString(),
			}),
			"warning_count": schema.Int64Attribute{Computed: true, Description: "Number of Hub warnings. Free-form Hub warning text is not stored."},
		},
	}
}

func (d *projectDataSource) readExportInventory(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse, request hub.Request) {
	model := inventoryState{ProjectID: types.StringValue(request.Segments[1])}
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("include"), &model.Include)...)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("exclude"), &model.Exclude)...)
	if resp.Diagnostics.HasError() {
		return
	}
	request.Query = make(url.Values)
	for _, selection := range []struct {
		key   string
		value types.Set
	}{{"include", model.Include}, {"exclude", model.Exclude}} {
		if selection.value.IsNull() {
			continue
		}
		var ids []string
		resp.Diagnostics.Append(selection.value.ElementsAs(ctx, &ids, false)...)
		for _, id := range ids {
			if id == "" || strings.TrimSpace(id) != id {
				resp.Diagnostics.AddAttributeError(path.Root(selection.key), "Invalid inventory item ID", "Use a nonempty item ID without surrounding whitespace.")
				break
			}
			request.Query.Add(selection.key, id)
		}
	}
	if resp.Diagnostics.HasError() {
		return
	}

	var result struct {
		Items            []inventoryItem        `json:"items"`
		Requirements     *inventoryRequirements `json:"requirements"`
		MetadataDefaults *inventoryDefaults     `json:"metadataDefaults"`
		Warnings         []string               `json:"warnings"`
	}
	if err := d.readTransfer(ctx, request, &result); err != nil {
		resp.Diagnostics.AddError("Cannot read Scion project export inventory", err.Error())
		return
	}
	if result.Items == nil || result.MetadataDefaults == nil || result.MetadataDefaults.Name == "" {
		resp.Diagnostics.AddError("Invalid Scion project export inventory", "The Hub did not return the inventory items and metadata defaults.")
		return
	}
	seen := make(map[string]bool)
	for _, item := range result.Items {
		if item.ID == "" || item.Kind == "" || item.Mode == "" || item.Selected == nil || item.DefaultSelected == nil || seen[item.ID] {
			resp.Diagnostics.AddError("Invalid Scion project export inventory", "The Hub returned incomplete or duplicate inventory item metadata.")
			return
		}
		seen[item.ID] = true
	}
	model.Items = result.Items
	model.Requirements = result.Requirements
	model.MetadataDefaults = result.MetadataDefaults
	model.WarningCount = int64(len(result.Warnings))
	resp.Diagnostics.Append(resp.State.Set(ctx, model)...)
}

type checklistItem struct {
	Kind               string   `json:"kind" tfsdk:"kind"`
	Key                string   `json:"key" tfsdk:"key"`
	SecretType         string   `json:"secretType" tfsdk:"secret_type"`
	Target             string   `json:"target" tfsdk:"target"`
	AlternativeEnvKeys []string `json:"alternativeEnvKeys" tfsdk:"alternative_env_keys"`
}

type checklistState struct {
	ProjectID string          `tfsdk:"project_id"`
	Checklist []checklistItem `tfsdk:"checklist"`
}

func importChecklistSchema() schema.Schema {
	return schema.Schema{
		Description: "Reads outstanding setup steps for an existing project. Requires the project.template_bundles gate and project read permission. This does not import a bundle or read secret values.",
		Attributes: map[string]schema.Attribute{
			"project_id": schema.StringAttribute{Required: true, Description: "Project UUID."},
			"checklist": computedList(map[string]schema.Attribute{
				"kind": computedString(), "key": computedString(), "secret_type": computedString(),
				"target": computedString(), "alternative_env_keys": computedStrings(),
			}),
		},
	}
}

func (d *projectDataSource) readImportChecklist(ctx context.Context, resp *datasource.ReadResponse, request hub.Request) {
	var result struct {
		Checklist []checklistItem `json:"checklist"`
	}
	if err := d.readTransfer(ctx, request, &result); err != nil {
		resp.Diagnostics.AddError("Cannot read Scion project import checklist", err.Error())
		return
	}
	if result.Checklist == nil {
		resp.Diagnostics.AddError("Invalid Scion project import checklist", "The Hub did not return a checklist array.")
		return
	}
	for _, item := range result.Checklist {
		if item.Kind == "" || item.Key == "" {
			resp.Diagnostics.AddError("Invalid Scion project import checklist", "The Hub returned a checklist entry without a kind or key.")
			return
		}
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, checklistState{
		ProjectID: request.Segments[1], Checklist: result.Checklist,
	})...)
}

func (d *projectDataSource) readTransfer(ctx context.Context, request hub.Request, result any) error {
	res, err := d.client.Do(ctx, request, result)
	if err == nil {
		err = expectStatus(res, http.StatusOK)
	}
	if err == nil {
		return nil
	}
	detail := fmt.Errorf("project %s: %w", request.Segments[1], err)
	var apiError *hub.APIError
	if errors.As(err, &apiError) && apiError.StatusCode == http.StatusNotFound {
		return fmt.Errorf("%w; verify the project and the project.template_bundles gate", detail)
	}
	return detail
}

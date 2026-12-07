package identity

import (
	"context"
	"errors"
	"net/http"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
)

type principalRecord struct {
	Type        string  `json:"type" tfsdk:"type"`
	ID          string  `json:"id" tfsdk:"id"`
	DisplayName string  `json:"displayName" tfsdk:"display_name"`
	ProjectID   *string `json:"projectId" tfsdk:"project_id"`
}

type principalModel struct {
	PrincipalID     string          `tfsdk:"principal_id"`
	PrincipalType   string          `tfsdk:"principal_type"`
	ProjectID       *string         `tfsdk:"project_id"`
	Principal       principalRecord `tfsdk:"principal"`
	DirectGroups    []string        `tfsdk:"direct_group_ids"`
	EffectiveGroups []string        `tfsdk:"effective_group_ids"`
}

// NewPrincipalDataSource returns a scoped principal lookup with authorized groups.
func NewPrincipalDataSource() datasource.DataSource {
	return &lookup[principalModel]{
		name: "principal",
		definition: schema.Schema{
			Description: "Resolves a typed principal UUID and its readable groups. Requires an existing Hub session credential.",
			Attributes: map[string]schema.Attribute{
				"principal_id":   requiredID(),
				"principal_type": schema.StringAttribute{Required: true, Description: "user, group, or agent."},
				"project_id":     optionalID(),
				"principal": schema.SingleNestedAttribute{Computed: true, Attributes: map[string]schema.Attribute{
					"type": stringOutput(), "id": stringOutput(), "display_name": stringOutput(), "project_id": stringOutput(),
				}},
				"direct_group_ids": stringSetOutput(), "effective_group_ids": stringSetOutput(),
			},
		},
		read: readPrincipal,
	}
}

func readPrincipal(ctx context.Context, c connection, model *principalModel) error {
	if err := requireID(model.PrincipalID, "principal_id"); err != nil {
		return err
	}
	if model.ProjectID != nil {
		if err := requireID(*model.ProjectID, "project_id"); err != nil {
			return err
		}
	}
	// The principal handler does not authorize the primary user or agent,
	// and it omits group scope. Confirm the target at its own item route.
	if _, err := c.userIdentity(ctx, "", true); err != nil {
		return err
	}
	if err := verifyPrincipal(ctx, c, *model); err != nil {
		return err
	}
	var response struct {
		Principal       principalRecord `json:"principal"`
		DirectGroups    []string        `json:"directGroups"`
		EffectiveGroups []string        `json:"effectiveGroups"`
	}
	if err := c.get(ctx, []string{"principals", model.PrincipalType, model.PrincipalID}, &response); err != nil {
		return err
	}
	record := response.Principal
	if record.Type != model.PrincipalType || record.ID != model.PrincipalID {
		return errors.New("the Hub returned a different principal type or ID")
	}
	switch record.Type {
	case "group":
		if record.ProjectID != nil && !sameScope(record.ProjectID, model.ProjectID) {
			return errors.New("the Hub returned a principal in a different project scope")
		}
		record.ProjectID = model.ProjectID
	default:
		if !sameScope(record.ProjectID, model.ProjectID) {
			return errors.New("the Hub returned a principal in a different project scope")
		}
	}
	if response.DirectGroups == nil || response.EffectiveGroups == nil {
		return errors.New("the Hub returned an incomplete principal group view")
	}
	if len(response.DirectGroups)+len(response.EffectiveGroups) > 2000 {
		return errors.New("the principal group view exceeds 2000 relationships")
	}
	readable := make(map[string]bool)
	model.DirectGroups, model.EffectiveGroups = make([]string, 0), make([]string, 0)
	for _, list := range []struct {
		ids    []string
		target *[]string
	}{{response.DirectGroups, &model.DirectGroups}, {response.EffectiveGroups, &model.EffectiveGroups}} {
		seen := make(map[string]bool)
		for _, id := range list.ids {
			if seen[id] {
				continue
			}
			seen[id] = true
			visible, checked := readable[id]
			if !checked {
				group, err := c.loadGroup(ctx, id)
				if err != nil && !authorizationOrNotFound(err) {
					return err
				}
				matchingScope := model.ProjectID == nil || group.ProjectID == nil || sameScope(group.ProjectID, model.ProjectID)
				visible = err == nil && group.Cap.can("read") && matchingScope
				readable[id] = visible
			}
			if visible {
				*list.target = append(*list.target, id)
			}
		}
	}
	model.Principal = record
	return nil
}

func verifyPrincipal(ctx context.Context, c connection, model principalModel) error {
	switch model.PrincipalType {
	case "user":
		if model.ProjectID != nil {
			return errors.New("a user principal has Hub scope; omit project_id")
		}
		_, err := c.getUser(ctx, model.PrincipalID)
		return err
	case "group":
		_, err := c.getGroup(ctx, model.PrincipalID, model.ProjectID)
		return err
	case "agent":
		if model.ProjectID == nil {
			return errors.New("an agent principal requires project_id")
		}
		return c.getAgent(ctx, model.PrincipalID, *model.ProjectID)
	default:
		return errors.New("principal_type must be user, group, or agent")
	}
}

func authorizationOrNotFound(err error) bool {
	var apiErr *hub.APIError
	return errors.As(err, &apiErr) && (apiErr.StatusCode == http.StatusForbidden || apiErr.StatusCode == http.StatusNotFound)
}

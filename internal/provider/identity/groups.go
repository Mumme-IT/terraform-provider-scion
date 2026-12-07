package identity

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
)

type groupRecord struct {
	ID          string            `json:"id" tfsdk:"id"`
	Name        string            `json:"name" tfsdk:"name"`
	Slug        string            `json:"slug" tfsdk:"slug"`
	Description string            `json:"description" tfsdk:"description"`
	GroupType   string            `json:"groupType" tfsdk:"group_type"`
	ProjectID   *string           `json:"projectId" tfsdk:"project_id"`
	ParentID    *string           `json:"parentId" tfsdk:"parent_id"`
	OwnerID     *string           `json:"ownerId" tfsdk:"owner_id"`
	Annotations map[string]string `json:"annotations" tfsdk:"-"`
	Cap         capabilities      `json:"_capabilities" tfsdk:"-"`
}

func groupFields() map[string]schema.Attribute {
	return map[string]schema.Attribute{
		"id": stringOutput(), "name": stringOutput(), "slug": stringOutput(), "description": stringOutput(),
		"group_type": stringOutput(), "project_id": stringOutput(), "parent_id": stringOutput(), "owner_id": stringOutput(),
	}
}

func (g groupRecord) validate() error {
	if !validID(g.ID) || g.Slug == "" ||
		(g.GroupType != "explicit" && g.GroupType != "project_agents") ||
		(g.ProjectID != nil && !validID(*g.ProjectID)) ||
		(g.ParentID != nil && !validID(*g.ParentID)) ||
		(g.GroupType == "project_agents" && g.ProjectID == nil) {
		return errors.New("the Hub returned an invalid group record")
	}
	return nil
}

func (g groupRecord) measurableHubGroup() error {
	if err := g.validate(); err != nil {
		return err
	}
	_, currentMarker := g.Annotations["scion.io/project-members-group"]
	_, legacyMarker := g.Annotations["scion.io/system-project-members-group"]
	if g.ProjectID != nil || g.GroupType != "explicit" || currentMarker || legacyMarker || systemGroupSlug(g.Slug) {
		return errors.New("only explicit, non-system Hub groups can be managed")
	}
	return nil
}

func systemGroupSlug(slug string) bool {
	return slug == "hub-members" || strings.HasPrefix(slug, "project:")
}

func (c connection) getGroup(ctx context.Context, id string, projectID *string) (groupRecord, error) {
	if projectID != nil && !validID(*projectID) {
		return groupRecord{}, errors.New("project_id must be a canonical UUID")
	}
	group, err := c.loadGroup(ctx, id)
	if err != nil {
		return group, err
	}
	if !group.Cap.can("read") {
		return group, errors.New("the Hub did not confirm read access to the requested group ID")
	}
	if !sameScope(projectID, group.ProjectID) {
		return group, errors.New("the group does not belong to the requested Hub or project scope")
	}
	return group, nil
}

func (c connection) loadGroup(ctx context.Context, id string) (groupRecord, error) {
	var group groupRecord
	if err := requireID(id, "group ID"); err != nil {
		return group, err
	}
	if err := c.get(ctx, []string{"groups", id}, &group); err != nil {
		return group, err
	}
	if group.ID != id {
		return group, errors.New("the Hub did not return the requested group ID")
	}
	return group, group.validate()
}

func sameScope(expected, actual *string) bool {
	if expected == nil || actual == nil {
		return expected == actual
	}
	return *expected == *actual
}

// NewGroupDataSource returns the group lookup by UUID and scope.
func NewGroupDataSource() datasource.DataSource {
	fields := groupFields()
	fields["id"], fields["project_id"] = requiredID(), optionalID()
	return &lookup[groupRecord]{
		name: "group", definition: schema.Schema{Description: "Reads one group by UUID. Omit project_id for a Hub group.", Attributes: fields},
		read: func(ctx context.Context, c connection, model *groupRecord) error {
			group, err := c.getGroup(ctx, model.ID, model.ProjectID)
			*model = group
			return err
		},
	}
}

type groupsModel struct {
	ProjectID *string       `tfsdk:"project_id"`
	ParentID  *string       `tfsdk:"parent_id"`
	OwnerID   *string       `tfsdk:"owner_id"`
	GroupType *string       `tfsdk:"group_type"`
	Search    *string       `tfsdk:"search"`
	Items     []groupRecord `tfsdk:"items"`
}

// NewGroupsDataSource returns the scoped, paginated group lookup.
func NewGroupsDataSource() datasource.DataSource {
	return &lookup[groupsModel]{
		name: "groups",
		definition: schema.Schema{
			Description: "Lists authorized groups in one scope. Omit project_id for Hub groups.",
			Attributes: map[string]schema.Attribute{
				"project_id": optionalID(), "parent_id": optionalID(), "owner_id": optionalID(),
				"group_type": schema.StringAttribute{Optional: true}, "search": schema.StringAttribute{Optional: true},
				"items": nestedList(groupFields()),
			},
		},
		read: readGroups,
	}
}

func readGroups(ctx context.Context, c connection, model *groupsModel) error {
	query := make(url.Values)
	for name, filter := range map[string]*string{"projectId": model.ProjectID, "parentId": model.ParentID, "ownerId": model.OwnerID} {
		if filter != nil {
			if err := requireID(*filter, name); err != nil {
				return err
			}
			query.Set(name, *filter)
		}
	}
	if model.GroupType != nil {
		if *model.GroupType != "explicit" && *model.GroupType != "project_agents" {
			return errors.New("group_type must be explicit or project_agents")
		}
		query.Set("groupType", *model.GroupType)
	}
	if model.Search != nil {
		query.Set("search", *model.Search)
	}
	items, err := readPages(ctx, query, func(ctx context.Context, query url.Values) (listPage[groupRecord], error) {
		var page struct {
			Groups []groupRecord `json:"groups"`
			Next   string        `json:"nextCursor"`
		}
		err := c.request(ctx, hub.Request{Method: http.MethodGet, Segments: []string{"groups"}, Query: query}, http.StatusOK, &page)
		if err != nil {
			return listPage[groupRecord]{}, err
		}
		if page.Groups == nil {
			return listPage[groupRecord]{}, errors.New("the Hub did not return a group list")
		}
		visible := make([]groupRecord, 0, len(page.Groups))
		for _, group := range page.Groups {
			if err := group.validate(); err != nil {
				return listPage[groupRecord]{}, err
			}
			if !sameScope(model.ProjectID, group.ProjectID) {
				if model.ProjectID != nil {
					return listPage[groupRecord]{}, errors.New("the Hub returned a group outside the requested project")
				}
				continue // The Hub has no filter that returns only Hub groups.
			}
			if group.Cap.can("read") {
				visible = append(visible, group)
			}
		}
		return listPage[groupRecord]{items: visible, next: page.Next}, nil
	}, func(g groupRecord) string { return g.ID })
	model.Items = items
	return err
}

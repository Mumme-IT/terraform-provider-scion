package identity

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
)

type memberRecord struct {
	GroupID    string  `json:"groupId" tfsdk:"group_id"`
	MemberType string  `json:"memberType" tfsdk:"member_type"`
	MemberID   string  `json:"memberId" tfsdk:"member_id"`
	Role       string  `json:"role" tfsdk:"role"`
	AddedAt    *string `json:"addedAt" tfsdk:"added_at"`
	AddedBy    string  `json:"addedBy" tfsdk:"-"`
	ExpiresAt  *string `json:"expiresAt" tfsdk:"expires_at"`
}

func (m *memberRecord) validate(groupID string) error {
	if m.GroupID != groupID || !memberType(m.MemberType) || !validID(m.MemberID) || !memberRole(m.Role) {
		return errors.New("the Hub returned an invalid group membership")
	}
	if m.MemberType == "group" {
		// Nested edges have no stored provenance. Older Hubs return a zero time.
		if m.AddedAt != nil && strings.HasPrefix(*m.AddedAt, "0001-01-01T") {
			m.AddedAt = nil
		}
		return nil
	}
	if m.AddedAt == nil {
		return errors.New("the Hub returned a membership without a creation time")
	}
	added, err := time.Parse(time.RFC3339Nano, *m.AddedAt)
	if err != nil || added.IsZero() {
		return errors.New("the Hub returned an invalid membership creation time")
	}
	normalized := added.UTC().Format(time.RFC3339Nano)
	m.AddedAt = &normalized
	return nil
}

type groupMembers struct {
	GroupID   string         `tfsdk:"group_id"`
	ProjectID *string        `tfsdk:"project_id"`
	Items     []memberRecord `tfsdk:"items"`
}

// NewGroupMembersDataSource returns the scoped group membership lookup.
func NewGroupMembersDataSource() datasource.DataSource {
	return &lookup[groupMembers]{
		name: "group_members",
		definition: schema.Schema{
			Description: "Lists active membership metadata from one authorized group. Omit project_id for a Hub group.",
			Attributes: map[string]schema.Attribute{
				"group_id": requiredID(), "project_id": optionalID(),
				"items": nestedList(map[string]schema.Attribute{
					"group_id": stringOutput(), "member_type": stringOutput(), "member_id": stringOutput(),
					"role": stringOutput(), "added_at": stringOutput(), "expires_at": stringOutput(),
				}),
			},
		},
		read: readGroupMembers,
	}
}

func readGroupMembers(ctx context.Context, c connection, model *groupMembers) error {
	group, err := c.getGroup(ctx, model.GroupID, model.ProjectID)
	if err != nil {
		return err
	}
	var response struct {
		Members []memberRecord `json:"members"`
	}
	if err := c.get(ctx, []string{"groups", group.ID, "members"}, &response); err != nil {
		return err
	}
	if response.Members == nil {
		return errors.New("the Hub did not return a membership list")
	}
	seen := make(map[string]bool)
	for i := range response.Members {
		record := &response.Members[i]
		if err := record.validate(group.ID); err != nil {
			return err
		}
		key := record.MemberType + "/" + record.MemberID
		if seen[key] {
			return errors.New("the Hub returned a duplicate group membership")
		}
		seen[key] = true
	}
	model.Items = response.Members
	return nil
}

type agentRecord struct {
	ID        string `json:"id"`
	ProjectID string `json:"projectId"`
}

func (c connection) getAgent(ctx context.Context, id, projectID string) error {
	if err := requireID(id, "agent ID"); err != nil {
		return err
	}
	if err := requireID(projectID, "agent project ID"); err != nil {
		return err
	}
	var agent agentRecord
	if err := c.get(ctx, []string{"agents", id}, &agent); err != nil {
		return err
	}
	if agent.ID != id || agent.ProjectID != projectID {
		return errors.New("the Hub did not confirm the requested agent ID and project")
	}
	return nil
}

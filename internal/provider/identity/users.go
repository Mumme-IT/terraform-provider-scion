package identity

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
)

type userRecord struct {
	ID          string       `json:"id" tfsdk:"id"`
	Email       string       `json:"email" tfsdk:"email"`
	DisplayName string       `json:"displayName" tfsdk:"display_name"`
	Role        string       `json:"role" tfsdk:"role"`
	Status      string       `json:"status" tfsdk:"status"`
	Cap         capabilities `json:"_capabilities" tfsdk:"-"`
}

func userFields() map[string]schema.Attribute {
	return map[string]schema.Attribute{
		"id": stringOutput(), "email": stringOutput(), "display_name": stringOutput(),
		"role": stringOutput(), "status": stringOutput(),
	}
}

func (u userRecord) validate() error {
	if !validID(u.ID) || u.Email == "" || !slices.Contains([]string{"invited", "active", "suspended", "pending", "deleting"}, u.Status) {
		return errors.New("the Hub returned an invalid user record")
	}
	return nil
}

func (c connection) getUser(ctx context.Context, id string) (userRecord, error) {
	var user userRecord
	if err := requireID(id, "user ID"); err != nil {
		return user, err
	}
	if err := c.get(ctx, []string{"users", id}, &user); err != nil {
		return user, err
	}
	if user.ID != id || !user.Cap.can("read") {
		return user, errors.New("the Hub did not confirm read access to the requested user ID")
	}
	return user, user.validate()
}

// NewUserDataSource returns the user lookup by UUID.
func NewUserDataSource() datasource.DataSource {
	fields := userFields()
	fields["id"] = requiredID()
	return &lookup[userRecord]{
		name: "user", definition: schema.Schema{Description: "Reads one authorized Hub user by UUID.", Attributes: fields},
		read: func(ctx context.Context, c connection, model *userRecord) error {
			user, err := c.getUser(ctx, model.ID)
			*model = user
			return err
		},
	}
}

type usersModel struct {
	Role   *string      `tfsdk:"role"`
	Status *string      `tfsdk:"status"`
	Search *string      `tfsdk:"search"`
	Items  []userRecord `tfsdk:"items"`
}

// NewUsersDataSource returns the paginated, caller-visible user lookup.
func NewUsersDataSource() datasource.DataSource {
	return &lookup[usersModel]{
		name: "users",
		definition: schema.Schema{
			Description: "Lists authorized Hub users. A record missing from this list is not proof of absence.",
			Attributes: map[string]schema.Attribute{
				"role": schema.StringAttribute{Optional: true}, "status": schema.StringAttribute{Optional: true},
				"search": schema.StringAttribute{Optional: true}, "items": nestedList(userFields()),
			},
		},
		read: readUsers,
	}
}

func readUsers(ctx context.Context, c connection, model *usersModel) error {
	query := make(url.Values)
	for name, filter := range map[string]*string{"role": model.Role, "status": model.Status, "search": model.Search} {
		if filter != nil && *filter != "" {
			query.Set(name, *filter)
		}
	}
	items, err := readPages(ctx, query, func(ctx context.Context, query url.Values) (listPage[userRecord], error) {
		var page struct {
			Users []userRecord `json:"users"`
			Next  string       `json:"nextCursor"`
		}
		err := c.request(ctx, hub.Request{Method: http.MethodGet, Segments: []string{"users"}, Query: query}, http.StatusOK, &page)
		if err != nil {
			return listPage[userRecord]{}, err
		}
		for _, user := range page.Users {
			if err := user.validate(); err != nil {
				return listPage[userRecord]{}, err
			}
			if !user.Cap.can("read") || !matchesOptional(model.Role, user.Role) || !matchesOptional(model.Status, user.Status) {
				return listPage[userRecord]{}, fmt.Errorf("the Hub returned a user outside the requested filters or read scope")
			}
		}
		return listPage[userRecord]{items: page.Users, next: page.Next}, nil
	}, func(u userRecord) string { return u.ID })
	model.Items = items
	return err
}

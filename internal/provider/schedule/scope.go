package schedule

import (
	"context"
	"errors"
	"net/http"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type binding struct {
	Endpoint  types.String `tfsdk:"hub_endpoint"`
	Principal types.String `tfsdk:"principal_id"`
	Kind      types.String `tfsdk:"principal_kind"`
}

func currentBinding(ctx context.Context, client *hub.Client, project string, prior *binding) (binding, error) {
	// The provider binds state to the normalized HTTPS API base, never to the
	// token or display name. Missing capability means no scoped mutation.
	bound, ok := any(client).(interface{ Endpoint() string })
	if client == nil || !ok || bound.Endpoint() == "" {
		return binding{}, errors.New("the Hub client cannot identify its configured API base")
	}
	result := binding{Endpoint: types.StringValue(bound.Endpoint())}
	if prior != nil && !prior.Endpoint.Equal(result.Endpoint) {
		return binding{}, errors.New("the Hub API base differs from the one recorded in state")
	}
	var caller struct {
		ID   string `json:"id"`
		Kind string `json:"principalKind"`
	}
	if _, err := request(ctx, client, hub.Request{Method: http.MethodGet, Segments: []string{"auth", "me"}}, &caller, http.StatusOK); err != nil {
		return binding{}, err
	}
	if caller.ID == "" || (caller.Kind != "user" && caller.Kind != "dev") {
		return binding{}, errors.New("schedule management requires an identifiable Hub user with project-wide row visibility")
	}
	result.Principal, result.Kind = types.StringValue(caller.ID), types.StringValue(caller.Kind)
	if prior != nil && (!prior.Principal.Equal(result.Principal) || !prior.Kind.Equal(result.Kind)) {
		return binding{}, errors.New("the authenticated Hub principal differs from the one recorded in state")
	}
	var parent struct {
		ID string `json:"id"`
	}
	req := hub.Request{Method: http.MethodGet, Segments: []string{"projects", project}}
	if _, err := request(ctx, client, req, &parent, http.StatusOK); err != nil {
		return binding{}, err
	}
	if parent.ID != project {
		return binding{}, errors.New("the Hub did not confirm the requested project UUID")
	}
	return result, nil
}

// confirmAbsent accepts only the pinned per-item absence contract, with a
// verified endpoint and caller and an unfiltered project list. A list alone
// cannot distinguish a hidden schedule from a missing one.
func confirmAbsent(ctx context.Context, client *hub.Client, a address, itemError error) error {
	var apiErr *hub.APIError
	if !errors.As(itemError, &apiErr) || apiErr.StatusCode != http.StatusNotFound || apiErr.Code != "not_found" {
		return itemError
	}
	classified, ok := any(apiErr).(interface{ IsScheduleNotFound() bool })
	if !ok || !classified.IsScheduleNotFound() {
		return itemError
	}
	items, scope, err := listSchedules(ctx, client, address{project: a.project}, "")
	if err != nil {
		return err
	}
	if scope != "" {
		return errors.New("the Hub list cannot prove absence because it does not have project-wide visibility")
	}
	for _, item := range items {
		if item.ID == a.id {
			return errors.New("the schedule is still visible in the project list despite the item GET returning not found")
		}
	}
	return nil
}

package health

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// NewMessagingCapabilitiesDataSource returns the authenticated capability view.
func NewMessagingCapabilitiesDataSource() datasource.DataSource {
	return &dataSource{
		name:        "messaging_capabilities",
		description: "Reads Hub messaging capabilities with ordinary Hub authentication.",
		attributes: map[string]schema.Attribute{
			"hub_enabled": schema.BoolAttribute{
				Computed: true, Description: "Whether the Hub enables cross-project messaging.",
			},
			"conversation_kinds": schema.ListAttribute{
				Computed: true, ElementType: types.StringType, Description: "Supported cross-project conversation kinds.",
			},
			"supported_modes": schema.ListAttribute{
				Computed: true, ElementType: types.StringType, Description: "Message modes advertised by the Hub.",
			},
		},
		read: readMessagingCapabilities,
	}
}

type messagingCapabilitiesState struct {
	HubEnabled        bool     `tfsdk:"hub_enabled"`
	ConversationKinds []string `tfsdk:"conversation_kinds"`
	SupportedModes    []string `tfsdk:"supported_modes"`
}

func readMessagingCapabilities(ctx context.Context, client *hub.Client) (any, error) {
	var body struct {
		HubEnabled        *bool    `json:"hubEnabled"`
		ConversationKinds []string `json:"crossProjectConversationKinds"`
		SupportedModes    []string `json:"supportedModes"`
	}
	response, err := client.Do(ctx, hub.Request{
		Method:   http.MethodGet,
		Segments: []string{"messaging", "capabilities"},
	}, &body)
	if err != nil {
		var apiError *hub.APIError
		if errors.As(err, &apiError) {
			return nil, &hub.APIError{
				Method:     http.MethodGet,
				StatusCode: apiError.StatusCode,
				RetryAfter: apiError.RetryAfter,
			}
		}
		return nil, err
	}
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("unexpected messaging capabilities response: HTTP %d", response.StatusCode)
	}
	if body.HubEnabled == nil || body.ConversationKinds == nil || body.SupportedModes == nil {
		return nil, errors.New("the messaging capabilities response is missing required fields")
	}

	// Only the pinned Hub's capability labels may enter Terraform state.
	for _, kind := range body.ConversationKinds {
		if kind != "direct" {
			return nil, errors.New("the messaging capabilities response contains an unrecognized conversation kind")
		}
	}
	for _, mode := range body.SupportedModes {
		switch mode {
		case "none", "owner", "direct", "tree", "project", "hub":
		default:
			return nil, errors.New("the messaging capabilities response contains an unrecognized message mode")
		}
	}
	return messagingCapabilitiesState{
		HubEnabled:        *body.HubEnabled,
		ConversationKinds: body.ConversationKinds,
		SupportedModes:    body.SupportedModes,
	}, nil
}

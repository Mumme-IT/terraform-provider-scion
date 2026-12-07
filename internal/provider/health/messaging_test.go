package health_test

import (
	"net/http"
	"strconv"
	"testing"

	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/health"
)

const messagingCapabilitiesPath = "/scion%20test/api/v1/messaging/capabilities"

func TestMessagingCapabilitiesReadsOnlyAdvertisedMetadata(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Run(strconv.FormatBool(enabled), func(t *testing.T) {
			runRead(t, health.NewMessagingCapabilitiesDataSource(), "scion_messaging_capabilities", []reply{
				{
					path:          messagingCapabilitiesPath,
					authorization: "Bearer " + fixtureToken,
					status:        http.StatusOK,
					body: `{
						"hubEnabled":` + strconv.FormatBool(enabled) + `,
						"crossProjectConversationKinds":["direct"],
						"supportedModes":["none","owner","direct","tree","project","hub"],
						"conversationId":"` + marker + `",
						"messages":[{"body":"` + marker + `"}],
						"attachments":[{"download_url":"` + marker + `"}]
					}`,
				},
			}, map[string]any{
				"hub_enabled":        enabled,
				"conversation_kinds": []string{"direct"},
				"supported_modes":    []string{"none", "owner", "direct", "tree", "project", "hub"},
			}, "")
		})
	}
}

func TestMessagingCapabilitiesRejectsIncompleteOrUnrecognizedMetadata(t *testing.T) {
	for _, test := range []struct {
		name, body, detail string
	}{
		{"missing flag", `{"crossProjectConversationKinds":["direct"],"supportedModes":["hub"]}`, "missing required fields"},
		{"missing kinds", `{"hubEnabled":true,"supportedModes":["hub"]}`, "missing required fields"},
		{"null modes", `{"hubEnabled":true,"crossProjectConversationKinds":["direct"],"supportedModes":null}`, "missing required fields"},
		{"unknown kind", `{"hubEnabled":true,"crossProjectConversationKinds":["` + marker + `"],"supportedModes":["hub"]}`, "unrecognized conversation kind"},
		{"unknown mode", `{"hubEnabled":true,"crossProjectConversationKinds":["direct"],"supportedModes":["` + marker + `"]}`, "unrecognized message mode"},
	} {
		t.Run(test.name, func(t *testing.T) {
			runRead(t, health.NewMessagingCapabilitiesDataSource(), "scion_messaging_capabilities", []reply{
				{path: messagingCapabilitiesPath, authorization: "Bearer " + fixtureToken, status: http.StatusOK, body: test.body},
			}, nil, test.detail)
		})
	}
}

func TestMessagingCapabilitiesDoesNotFallBackOrExposeErrorData(t *testing.T) {
	for _, test := range []struct {
		name string
		reply
		detail string
	}{
		{
			name: "unauthorized",
			reply: reply{
				status: http.StatusUnauthorized,
				body:   `{"error":{"code":"fixture_private_code","message":"` + marker + `","requestId":"` + marker + `"}}`,
			},
			detail: "HTTP 401",
		},
		{
			name:   "redirect to chat",
			reply:  reply{status: http.StatusTemporaryRedirect, location: "/scion%20test/api/v1/chat/conversations/fixture"},
			detail: "redirect refused",
		},
		{
			name: "unexpected success status",
			reply: reply{
				status: http.StatusCreated,
				body:   `{"hubEnabled":true,"crossProjectConversationKinds":["direct"],"supportedModes":["hub"]}`,
			},
			detail: "HTTP 201",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			response := test.reply
			response.path = messagingCapabilitiesPath
			response.authorization = "Bearer " + fixtureToken
			runRead(t, health.NewMessagingCapabilitiesDataSource(), "scion_messaging_capabilities", []reply{response}, nil, test.detail)
		})
	}
}

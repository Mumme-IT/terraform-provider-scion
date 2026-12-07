// Package project manages projects and reads project transfer metadata.
package project

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const templateLabel = "scion.io/template"

var canonicalUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func validID(id string) bool {
	return canonicalUUID.MatchString(id)
}

type projectRecord struct {
	ID                     string            `json:"id"`
	Name                   string            `json:"name"`
	Slug                   string            `json:"slug"`
	Labels                 map[string]string `json:"labels"`
	GitRemote              string            `json:"gitRemote"`
	OwnerID                string            `json:"ownerId"`
	DefaultRuntimeBrokerID string            `json:"defaultRuntimeBrokerId"`
	Capabilities           *struct {
		Actions []string `json:"actions"`
	} `json:"_capabilities"`
}

func (p projectRecord) isTemplate() bool {
	return p.Labels[templateLabel] == "true"
}

func reservedLabel(key string) bool {
	return strings.HasPrefix(key, "scion.io/") || strings.HasPrefix(key, "scion.dev/")
}

func (p projectRecord) customLabels() map[string]string {
	labels := make(map[string]string)
	for key, value := range p.Labels {
		if !reservedLabel(key) {
			labels[key] = value
		}
	}
	return labels
}

func checkProject(p projectRecord, expectedID string) error {
	if !validID(p.ID) || p.ID != expectedID || p.Name == "" || p.Slug == "" {
		return errors.New("the Hub response did not contain the expected project UUID and metadata")
	}
	return nil
}

func readProject(ctx context.Context, client *hub.Client, id string) (projectRecord, error) {
	var project projectRecord
	if !validID(id) {
		return project, errors.New("a canonical project UUID is required")
	}
	res, err := client.Do(ctx, hub.Request{Method: http.MethodGet, Segments: []string{"projects", id}}, &project)
	if err != nil {
		return projectRecord{}, err
	}
	if err := expectStatus(res, http.StatusOK); err != nil {
		return projectRecord{}, err
	}
	if err := checkProject(project, id); err != nil {
		return projectRecord{}, err
	}
	return project, nil
}

func expectStatus(res hub.Response, expected int) error {
	if res.StatusCode == expected {
		return nil
	}
	if res.RequestID != "" {
		return fmt.Errorf("unexpected Hub HTTP %d; expected %d; request ID %s", res.StatusCode, expected, res.RequestID)
	}
	return fmt.Errorf("unexpected Hub HTTP %d; expected %d", res.StatusCode, expected)
}

func configuredClient(current *hub.Client, data any, diagnostics *diag.Diagnostics) *hub.Client {
	if data == nil {
		return current
	}
	if client, ok := data.(*hub.Client); ok && client != nil {
		return client
	}
	diagnostics.AddError("Unexpected Scion Hub client", "Scion provider configuration did not supply a Hub client.")
	return nil
}

func requireClient(client *hub.Client, diagnostics *diag.Diagnostics) bool {
	if client != nil {
		return true
	}
	diagnostics.AddError("Scion Hub client unavailable", "Configure the Scion provider before reading or changing a project.")
	return false
}

func optionalString(value string) types.String {
	if value == "" {
		return types.StringNull()
	}
	return types.StringValue(value)
}

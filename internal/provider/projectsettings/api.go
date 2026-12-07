package projectsettings

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/diag"
)

var canonicalUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func isUUID(id string) bool {
	return canonicalUUID.MatchString(id) && id != "00000000-0000-0000-0000-000000000000"
}

func projectRoute(id string, rest ...string) []string {
	return append([]string{"projects", id}, rest...)
}

type connection struct{ client *hub.Client }

func (c *connection) configure(data any, diags *diag.Diagnostics) {
	if data == nil {
		return
	}
	var ok bool
	c.client, ok = data.(*hub.Client)
	if !ok || c.client == nil {
		diags.AddError("Scion Hub unavailable", "Expected a configured Scion Hub client.")
	}
}

func (c connection) request(ctx context.Context, req hub.Request, status int, out any) error {
	if c.client == nil {
		return errors.New("configure the Scion provider before accessing the Hub")
	}
	meta, err := c.client.Do(ctx, req, out)
	if err != nil {
		return err
	}
	if meta.StatusCode != status {
		return fmt.Errorf("unexpected Hub HTTP %d for %s", meta.StatusCode, req.Method)
	}
	return nil
}

func (c connection) get(ctx context.Context, route []string, out any) error {
	return c.request(ctx, hub.Request{Method: http.MethodGet, Segments: route}, http.StatusOK, out)
}

func validProject(id string, diags *diag.Diagnostics) bool {
	if !isUUID(id) {
		diags.AddError("Invalid project ID", "Use a canonical lowercase project UUID.")
		return false
	}
	return true
}

func (c connection) verifyProject(ctx context.Context, project string) error {
	var out struct {
		ID string `json:"id"`
	}
	if err := c.get(ctx, projectRoute(project), &out); err != nil {
		return err
	}
	if out.ID != project {
		return errors.New("the Hub did not confirm the requested project UUID")
	}
	return nil
}

var surfaces = []string{"agent_to_user", "agent_to_conversation", "agent_dm", "mention_delivery"}

func validSurface(value string) bool { return slices.Contains(surfaces, value) }

func validMode(value string) bool { return value == "shadow" || value == "enforce" }

func validOutcome(value string) bool { return value == "admit" || value == "reject" }

func validClass(value string) bool {
	return value == "pass" || value == "violation" || value == "uncertain" || value == "failed"
}

func validDecisionAction(value string) bool {
	return value == "admitted" || value == "rejected" || value == "shadow"
}

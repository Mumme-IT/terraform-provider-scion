// Package quota implements quota configuration and bounded usage and pricing
// snapshots for Scion v0.4.0-preview.6 (8333e761).
package quota

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
)

var canonicalUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func validID(id string) bool {
	return canonicalUUID.MatchString(id) && id != "00000000-0000-0000-0000-000000000000"
}

func configureClient(data any, diags *diag.Diagnostics) *hub.Client {
	if data == nil {
		return nil
	}
	client, ok := data.(*hub.Client)
	if !ok || client == nil {
		diags.AddError("Unexpected Scion provider configuration", "This operation requires a configured Hub client.")
		return nil
	}
	return client
}

func send(ctx context.Context, client *hub.Client, req hub.Request, want int, result any) error {
	if client == nil {
		return errors.New("configure the Scion provider before accessing the Hub")
	}
	resp, err := client.Do(ctx, req, result)
	if resp.StatusCode >= 200 && resp.StatusCode < 300 && resp.StatusCode != want {
		message := fmt.Sprintf("Hub %s returned HTTP %d; expected HTTP %d", req.Method, resp.StatusCode, want)
		if resp.RequestID != "" {
			message += "; request ID " + resp.RequestID
		}
		return errors.New(message)
	}
	return err
}

func itemError(err error) error {
	var apiErr *hub.APIError
	if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound {
		return fmt.Errorf("%w. This client cannot prove item absence from this response; existing state is retained", err)
	}
	return err
}

func writeError(diags *diag.Diagnostics, summary, operation string, err error) {
	var apiErr *hub.APIError
	detail := err.Error()
	switch {
	case errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusConflict && operation == http.MethodPost:
		detail += ". Check the existing item and import it explicitly if it should be managed."
	case apiErr == nil || apiErr.StatusCode >= 500:
		detail += ". The write outcome may be unknown. Check the Hub before retrying; the provider did not retry."
	}
	diags.AddError(summary, detail)
}

func allKnown(values ...attr.Value) bool {
	for _, value := range values {
		if value.IsUnknown() {
			return false
		}
	}
	return true
}

func validateLimitInput(input limitSettings) error {
	if input.Name == "" || input.ResourceType == "" ||
		strings.TrimSpace(input.Name) != input.Name ||
		strings.TrimSpace(input.ResourceType) != input.ResourceType ||
		strings.TrimSpace(input.Unit) != input.Unit || input.DefaultValue < 0 {
		return errors.New("name and resource_type must be nonempty; name, resource_type, and unit must have no surrounding whitespace; default_value must be nonnegative")
	}
	return nil
}

func validateBindingInput(input entitlementSettings) error {
	switch input.SubjectType {
	case "user", "group":
		if strings.TrimSpace(input.SubjectID) == "" {
			return errors.New("subject_id is required for user and group subjects")
		}
	case "system_default":
	default:
		return errors.New("subject_type must be user, group, or system_default")
	}
	switch input.ScopeType {
	case "system", "project", "broker":
	default:
		return errors.New("scope_type must be system, project, or broker")
	}
	if input.Value < 0 {
		return errors.New("value must be nonnegative")
	}
	if input.TokenAction != nil {
		switch *input.TokenAction {
		case "pause_new", "suspend_and_pause", "notify_only":
		default:
			return errors.New("token_action must be pause_new, suspend_and_pause, or notify_only")
		}
	}
	return nil
}

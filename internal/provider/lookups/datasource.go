// Package lookups contains the read-only project lookups for the Scion baseline.
package lookups

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
)

type lookupDataSource struct {
	client *hub.Client
}

func (d *lookupDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	client, ok := req.ProviderData.(*hub.Client)
	if !ok || client == nil {
		resp.Diagnostics.AddError("Scion lookup configuration failed", "The provider did not supply a Hub client.")
		return
	}
	d.client = client
}

func (d *lookupDataSource) readConfig(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse, model any) bool {
	if d.client == nil {
		resp.Diagnostics.AddError("Scion lookup is not configured", "Configure a Scion Hub client before reading this data source.")
		return false
	}
	resp.Diagnostics.Append(req.Config.Get(ctx, model)...)
	return !resp.Diagnostics.HasError()
}

// All baseline lookup routes return exactly HTTP 200 with a JSON body.
func getHubJSON(ctx context.Context, client *hub.Client, segments []string, query url.Values, out any) error {
	response, err := client.Do(ctx, hub.Request{Method: http.MethodGet, Segments: segments, Query: query}, out)
	if response.StatusCode >= 200 && response.StatusCode < 300 && response.StatusCode != http.StatusOK {
		detail := fmt.Sprintf("Hub lookup returned HTTP %d; expected HTTP 200", response.StatusCode)
		if response.RequestID != "" {
			detail += "; request ID " + response.RequestID
		}
		return errors.New(detail)
	}
	return err
}

func lookupErrorDetail(err error, kind string) string {
	var apiError *hub.APIError
	if errors.As(err, &apiError) && apiError.StatusCode == http.StatusNotFound {
		return fmt.Sprintf("%v. A 404 can also mean the %s is not visible to this credential.", err, kind)
	}
	return err.Error()
}

var canonicalUUID = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

func projectUUID(value string) (string, error) {
	id, slug, hosted := strings.Cut(value, "__")
	if !canonicalUUID.MatchString(id) || (hosted && (slug == "" || strings.ContainsAny(slug, "/\\?#%"))) {
		return "", errors.New("expected a lowercase project UUID or a UUID__slug reference")
	}
	return id, nil
}

func verifyID(kind, expected, actual string) error {
	if actual != expected {
		return fmt.Errorf("the Hub response did not identify the requested %s UUID %s", kind, expected)
	}
	return nil
}

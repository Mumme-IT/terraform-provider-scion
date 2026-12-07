// Package lookups contains the read-only project lookups for the Scion baseline.
package lookups

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
)

// Reader decodes a GET response from a path relative to the Hub's /api/v1.
// Implementations return sanitized errors and must not make mutating requests.
type Reader interface {
	Get(ctx context.Context, path string, out any) error
}

type lookupDataSource struct {
	reader Reader
}

func (d *lookupDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	reader, ok := req.ProviderData.(Reader)
	if !ok {
		resp.Diagnostics.AddError("Scion lookup configuration failed", "The provider did not supply a Hub reader.")
		return
	}
	d.reader = reader
}

func (d *lookupDataSource) readConfig(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse, model any) bool {
	if d.reader == nil {
		resp.Diagnostics.AddError("Scion lookup is not configured", "Configure a Scion Hub reader before reading this data source.")
		return false
	}
	resp.Diagnostics.Append(req.Config.Get(ctx, model)...)
	return !resp.Diagnostics.HasError()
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

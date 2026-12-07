// Package githubrouting manages installation-scoped primary routes and reads
// project-scoped GitHub trigger settings and options.
package githubrouting

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"hash/maphash"
	"net/http"
	"regexp"
	"strings"
	"sync"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
)

var (
	projectUUID = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
	repoName    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*/[a-z0-9._-]+$`)
	writeLocks  [64]sync.Mutex
	lockSeed    = maphash.MakeSeed()
)

func lockWrite(key string) func() {
	lock := &writeLocks[maphash.String(lockSeed, key)%uint64(len(writeLocks))]
	lock.Lock()
	return lock.Unlock
}

func configureClient(data any, diags *diag.Diagnostics) *hub.Client {
	if data == nil {
		return nil
	}
	client, ok := data.(*hub.Client)
	if !ok || client == nil {
		diags.AddError("Unexpected Scion provider configuration", "This GitHub operation requires a configured Hub client.")
		return nil
	}
	return client
}

func request(ctx context.Context, client *hub.Client, req hub.Request, result any, expected int) error {
	if client == nil {
		return errors.New("configure the Scion provider before contacting the Hub")
	}
	resp, err := client.Do(ctx, req, result)
	if resp.StatusCode >= 200 && resp.StatusCode < 300 && resp.StatusCode != expected {
		return fmt.Errorf("%s /%s: Hub returned HTTP %d; expected HTTP %d", req.Method, strings.Join(req.Segments, "/"), resp.StatusCode, expected)
	}
	if err != nil {
		return fmt.Errorf("%s /%s: %w", req.Method, strings.Join(req.Segments, "/"), err)
	}
	return nil
}

func principalFingerprint(ctx context.Context, client *hub.Client) (string, error) {
	var principal struct {
		ID   string `json:"id"`
		Kind string `json:"principalKind"`
	}
	req := hub.Request{Method: http.MethodGet, Segments: []string{"auth", "me"}}
	if err := request(ctx, client, req, &principal, http.StatusOK); err != nil {
		return "", err
	}
	if principal.ID == "" || (principal.Kind != "user" && principal.Kind != "dev") {
		return "", errors.New("primary routing requires an identifiable Hub user")
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(principal.Kind+"\x00"+principal.ID))), nil
}

func validRepo(repo string) bool {
	_, name, _ := strings.Cut(repo, "/")
	return repoName.MatchString(repo) && name != "." && name != ".."
}

const (
	projectDescription = "Specify a canonical lowercase project UUID."
	repoDescription    = "Specify a lowercase GitHub owner/repo without a URL, query, or fragment."
	installationHelp   = "Specify a positive GitHub App installation ID."
)

type stringCheck struct {
	description string
	valid       func(string) bool
}

func (v stringCheck) Description(context.Context) string { return v.description }

func (v stringCheck) MarkdownDescription(ctx context.Context) string { return v.Description(ctx) }

func (v stringCheck) ValidateString(ctx context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if !req.ConfigValue.IsNull() && !req.ConfigValue.IsUnknown() && !v.valid(req.ConfigValue.ValueString()) {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid GitHub value", v.Description(ctx))
	}
}

type positiveInstallation struct{}

func (positiveInstallation) Description(context.Context) string { return installationHelp }

func (v positiveInstallation) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (v positiveInstallation) ValidateInt64(ctx context.Context, req validator.Int64Request, resp *validator.Int64Response) {
	if !req.ConfigValue.IsNull() && !req.ConfigValue.IsUnknown() && req.ConfigValue.ValueInt64() <= 0 {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid GitHub installation", v.Description(ctx))
	}
}

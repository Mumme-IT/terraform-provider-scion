// Package skills implements Scion skill metadata, lookups, and publication.
package skills

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/diag"
)

type hubClient interface {
	Do(context.Context, hub.Request, any) (hub.Response, error)
	PutFile(context.Context, []string, url.Values, []byte) (hub.Response, error)
	Endpoint() string
	EndpointFingerprint() string
}

var (
	uuid          = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
	skillName     = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,62}[a-z0-9])?$`)
	skillSlug     = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	registryName  = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]*[a-z0-9])?$`)
	versionNumber = regexp.MustCompile(`^v?(0|[1-9][0-9]*)(\.(0|[1-9][0-9]*)){0,2}(-[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?(\+[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?$`)
	hash256       = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

func configureClient(data any, diags *diag.Diagnostics) hubClient {
	if data == nil {
		return nil
	}
	client, ok := data.(hubClient)
	if !ok {
		diags.AddError("Scion skills configuration failed", "The provider did not supply a Hub client.")
		return nil
	}
	return client
}

func exchange(ctx context.Context, client hubClient, method string, route []string, query url.Values, body, result any, expected int) error {
	if client == nil {
		return errors.New("provider configuration did not supply a Hub client")
	}
	resp, err := client.Do(ctx, hub.Request{Method: method, Segments: route, Query: query, Body: body}, result)
	if err != nil {
		return err
	}
	if resp.StatusCode != expected {
		return fmt.Errorf("unexpected Hub HTTP status %d; expected %d", resp.StatusCode, expected)
	}
	return nil
}

func get(ctx context.Context, client hubClient, route []string, result any) error {
	return exchange(ctx, client, http.MethodGet, route, nil, nil, result, http.StatusOK)
}

func missing(err error) bool {
	var apiErr *hub.APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound
}

// The pinned Hub omits totalCount for empty collections.
func completeList(size int, total *int, next string) bool {
	return next == "" && (total == nil && size == 0 || total != nil && *total == size)
}

func report(diags *diag.Diagnostics, operation string, err error) {
	diags.AddError("Scion "+operation+" failed", err.Error()+".")
}

func actor(ctx context.Context, client hubClient) (string, error) {
	var me struct {
		ID   string `json:"id"`
		Kind string `json:"principalKind"`
	}
	if err := get(ctx, client, []string{"auth", "me"}, &me); err != nil {
		return "", fmt.Errorf("verify authenticated owner: %w", err)
	}
	if !uuid.MatchString(me.ID) || (me.Kind != "user" && me.Kind != "dev") {
		return "", errors.New("the credential does not identify a supported Hub user")
	}
	return me.ID, nil
}

type scope struct {
	Kind string `json:"scope"`
	ID   string `json:"scopeId,omitempty"`
}

func (s scope) valid() bool {
	switch s.Kind {
	case "global":
		return s.ID == ""
	case "project", "user":
		return uuid.MatchString(s.ID)
	default:
		return false
	}
}

type skill struct {
	scope
	ID            string   `json:"id"`
	Owner         string   `json:"ownerId"`
	Name          string   `json:"name"`
	Slug          string   `json:"slug"`
	Description   string   `json:"description,omitempty"`
	Tags          []string `json:"tags,omitempty"`
	Status        string   `json:"status"`
	StorageBucket string   `json:"storageBucket,omitempty"`
	StoragePath   string   `json:"storagePath,omitempty"`
}

func skillRoute(id string, tail ...string) []string {
	return append([]string{"skills", id}, tail...)
}

func readSkill(ctx context.Context, client hubClient, id string) (skill, error) {
	var item skill
	if !uuid.MatchString(id) {
		return item, errors.New("skill_id must be a canonical lowercase UUID")
	}
	err := get(ctx, client, skillRoute(id), &item)
	if missing(err) {
		return item, fmt.Errorf("%w; the Hub also returns 404 for denied reads, so absence cannot be verified", err)
	}
	if err != nil {
		return item, err
	}
	if item.ID != id || !item.scope.valid() || item.Name == "" || !skillSlug.MatchString(item.Slug) ||
		(item.Status != "active" && item.Status != "archived") {
		return item, errors.New("the Hub returned an invalid or different skill identity")
	}
	return item, nil
}

func (s skill) ownedBy(id string) bool {
	return s.Owner == id && (s.scope.Kind != "user" || s.scope.ID == id)
}

func httpsURL(raw string) (*url.URL, bool) {
	u, err := url.Parse(raw)
	return u, err == nil && u.Scheme == "https" && u.Hostname() != "" && u.Opaque == "" && u.User == nil && !strings.Contains(raw, "#")
}

func publicHTTPSURL(raw string) bool {
	u, ok := httpsURL(raw)
	return ok && u.RawQuery == "" && !u.ForceQuery
}

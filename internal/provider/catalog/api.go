// Package catalog manages catalog metadata and reads published file manifests.
package catalog

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/diag"
)

type catalogKind string

const (
	templateKind      catalogKind = "template"
	harnessConfigKind catalogKind = "harness-config"
)

func (k catalogKind) collection() string {
	return string(k) + "s"
}

func (k catalogKind) typeName() string {
	return strings.ReplaceAll(string(k), "-", "_")
}

type catalogScope struct {
	kind string
	id   string
}

var (
	uuidPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	slugPattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
)

func (s catalogScope) validate() error {
	switch s.kind {
	case "global":
		if s.id != "" {
			return errors.New("global scope must not set scope_id")
		}
	case "project", "user":
		if !uuidPattern.MatchString(s.id) {
			return errors.New("project and user scopes require a canonical lowercase UUID in scope_id")
		}
	default:
		return errors.New("scope must be global, project, or user")
	}
	return nil
}

func (s catalogScope) String() string {
	if s.id == "" {
		return s.kind
	}
	return s.kind + "/" + s.id
}

type catalogID struct {
	scope  catalogScope
	object string
}

func (id catalogID) String() string {
	return id.scope.String() + "/" + id.object
}

func parseCatalogID(raw string) (catalogID, error) {
	parts := strings.Split(raw, "/")
	var id catalogID
	switch len(parts) {
	case 2:
		id = catalogID{catalogScope{kind: parts[0]}, parts[1]}
	case 3:
		id = catalogID{catalogScope{parts[0], parts[1]}, parts[2]}
	}
	if id.scope.validate() != nil || !uuidPattern.MatchString(id.object) || raw != id.String() {
		return catalogID{}, errors.New("use global/UUID, project/PROJECT_UUID/UUID, or user/USER_UUID/UUID with lowercase UUIDs")
	}
	return id, nil
}

type metadataFields struct {
	Name        string `json:"name"`
	Slug        string `json:"slug"`
	DisplayName string `json:"displayName"`
	Description string `json:"description"`
}

type createRequest struct {
	metadataFields
	Scope   string `json:"scope"`
	ScopeID string `json:"scopeId,omitempty"`
	Harness string `json:"harness,omitempty"`
}

type manifestFile struct {
	Path string `json:"path" tfsdk:"path"`
	Size int64  `json:"size" tfsdk:"size"`
	Hash string `json:"hash" tfsdk:"hash"`
	Mode string `json:"mode" tfsdk:"mode"`
}

// catalogItem decodes metadata and the storage fields needed to verify uploads.
// Storage fields are never saved in Terraform state.
type catalogItem struct {
	metadataFields
	ID                   string         `json:"id"`
	Scope                string         `json:"scope"`
	ScopeID              string         `json:"scopeId"`
	ProjectID            string         `json:"projectId"`
	OwnerID              string         `json:"ownerId"`
	Status               string         `json:"status"`
	Harness              string         `json:"harness"`
	DefaultHarnessConfig string         `json:"defaultHarnessConfig"`
	BaseTemplate         string         `json:"baseTemplate"`
	ContentHash          string         `json:"contentHash"`
	Files                []manifestFile `json:"files"`
	StorageBucket        string         `json:"storageBucket"`
	StoragePath          string         `json:"storagePath"`
	Layout               string         `json:"layout"`
}

func (item catalogItem) catalogID(kind catalogKind) catalogID {
	scopeID := item.ScopeID
	if kind == templateKind && item.Scope == "project" && scopeID == "" {
		scopeID = item.ProjectID
	}
	return catalogID{catalogScope{item.Scope, scopeID}, item.ID}
}

func (item *catalogItem) validate(kind catalogKind, scope catalogScope, object string) error {
	id := item.catalogID(kind)
	if id.scope != scope || id.object != object || !uuidPattern.MatchString(id.object) ||
		(kind == templateKind && item.Scope == "project" && item.ProjectID != "" && item.ProjectID != id.scope.id) {
		return errors.New("Hub returned a different or invalid catalog identity")
	}
	if !validName(item.Name) || item.Slug == "" || !validStatus(item.Status) {
		return errors.New("Hub response is missing name, slug, or a supported status")
	}
	sort.Slice(item.Files, func(i, j int) bool { return item.Files[i].Path < item.Files[j].Path })
	for i := range item.Files {
		file := &item.Files[i]
		if file.Path == "" || file.Size < 0 || (i > 0 && file.Path == item.Files[i-1].Path) {
			return errors.New("Hub returned an invalid file manifest")
		}
		if file.Mode == "" {
			file.Mode = "0644"
		}
	}
	return nil
}

func validName(name string) bool {
	return name != "" && name != "." && name != ".." && utf8.ValidString(name) &&
		!strings.ContainsAny(name, "/\\\x00") && !strings.HasPrefix(name, ":")
}

var catalogStatuses = []string{"active", "pending", "archived"}

func validStatus(status string) bool {
	return status == "active" || status == "pending" || status == "archived"
}

func configuredClient(data any, diags *diag.Diagnostics) *hub.Client {
	if data == nil {
		return nil
	}
	client, ok := data.(*hub.Client)
	if !ok {
		diags.AddError("Invalid Hub Client", "Provider configuration did not supply a Hub client.")
	}
	return client
}

func request(ctx context.Context, client *hub.Client, req hub.Request, result any, expected int) error {
	if client == nil {
		return errors.New("provider configuration did not supply a Hub client")
	}
	resp, err := client.Do(ctx, req, result)
	if err != nil {
		return err
	}
	if resp.StatusCode != expected {
		if resp.RequestID != "" {
			return fmt.Errorf("unexpected Hub HTTP status %d; expected %d (request ID: %s)", resp.StatusCode, expected, resp.RequestID)
		}
		return fmt.Errorf("unexpected Hub HTTP status %d; expected %d", resp.StatusCode, expected)
	}
	return nil
}

func catalogError(diags *diag.Diagnostics, op string, kind catalogKind, scope catalogScope, err error) {
	diags.AddError("Catalog Operation Failed", fmt.Sprintf("%s %s in %s scope: %s.", op, kind, scope, err))
}

// verifyScope checks routes that substitute the authenticated user for scopeId.
// The Hub remains responsible for authorization, including credential scopes.
func verifyScope(ctx context.Context, client *hub.Client, scope catalogScope, write bool) error {
	if scope.kind != "user" {
		return nil
	}
	var me struct {
		ID   string `json:"id"`
		Kind string `json:"principalKind"`
	}
	err := request(ctx, client, hub.Request{Method: http.MethodGet, Segments: []string{"auth", "me"}}, &me, http.StatusOK)
	if err != nil {
		return fmt.Errorf("verify authenticated user: %w", err)
	}
	switch me.Kind {
	case "user", "dev":
	case "federated_user":
		if write {
			return errors.New("federated users cannot write profile catalog metadata")
		}
	default:
		return errors.New("Hub credential is not an authenticated user credential")
	}
	if me.ID != scope.id {
		return errors.New("scope_id does not match the authenticated Hub user")
	}
	return nil
}

type catalogAPI struct {
	client *hub.Client
	kind   catalogKind
}

func (api catalogAPI) read(ctx context.Context, id catalogID) (catalogItem, error) {
	item, _, err := api.readItem(ctx, id)
	return item, err
}

func (api catalogAPI) readItem(ctx context.Context, id catalogID) (catalogItem, hub.Response, error) {
	if api.client == nil {
		return catalogItem{}, hub.Response{}, errors.New("provider configuration did not supply a Hub client")
	}
	var item catalogItem
	resp, err := api.client.Do(ctx, hub.Request{
		Method: http.MethodGet, Segments: []string{api.kind.collection(), id.object},
	}, &item)
	if err != nil || resp.StatusCode != http.StatusOK {
		var failure *hub.APIError
		err = catalogHubFailure(resp, err)
		if errors.As(err, &failure) && failure.StatusCode == http.StatusNotFound {
			return catalogItem{}, resp, fmt.Errorf("%w; the Hub also returns 404 for denied reads, so absence cannot be verified", err)
		}
		return catalogItem{}, resp, err
	}
	if err := item.validate(api.kind, id.scope, id.object); err != nil {
		return catalogItem{}, resp, fmt.Errorf("%w (%s)", err, hubStatus(resp))
	}
	return item, resp, nil
}

type catalogPage struct {
	Templates      []catalogItem `json:"templates"`
	HarnessConfigs []catalogItem `json:"harnessConfigs"`
	Cursor         string        `json:"nextCursor"`
	Total          *int          `json:"totalCount"`
	Approximate    bool          `json:"totalCountApproximate"`
}

// list walks the entire caller-visible result for one exact scope and status.
// An approximate total is a lower bound, even after the last cursor.
func (api catalogAPI) list(ctx context.Context, scope catalogScope, status, name string) ([]catalogItem, error) {
	query := url.Values{"scope": {scope.kind}, "status": {status}}
	if scope.id != "" {
		query.Set("scopeId", scope.id)
	}
	if name != "" {
		query.Set("name", name)
	}
	items := []catalogItem{}
	cursors := map[string]bool{}
	objects := map[string]bool{}
	exactTotal, lowerBound := -1, 0
	for {
		var page catalogPage
		err := request(ctx, api.client, hub.Request{
			Method: http.MethodGet, Segments: []string{api.kind.collection()}, Query: query,
		}, &page, http.StatusOK)
		if err != nil {
			return nil, err
		}
		entries := page.Templates
		if api.kind == harnessConfigKind {
			entries = page.HarnessConfigs
		}
		if entries == nil || page.Total == nil || *page.Total < 0 {
			return nil, errors.New("Hub omitted catalog page entries or a valid total count")
		}
		lowerBound = max(lowerBound, *page.Total)
		if !page.Approximate {
			if exactTotal >= 0 && exactTotal != *page.Total {
				return nil, errors.New("Hub changed the catalog total during pagination; retry the read")
			}
			exactTotal = *page.Total
		}
		for i := range entries {
			entry := &entries[i]
			if err := entry.validate(api.kind, scope, entry.ID); err != nil {
				return nil, err
			}
			if entry.Status != status || (name != "" && entry.Name != name && entry.Slug != name) || objects[entry.ID] {
				return nil, errors.New("Hub returned a duplicate catalog item or an item outside the requested filters")
			}
			objects[entry.ID] = true
			if name == "" || entry.Name == name {
				items = append(items, *entry)
			}
		}
		if page.Cursor == "" {
			break
		}
		if cursors[page.Cursor] {
			return nil, errors.New("Hub repeated a catalog cursor")
		}
		cursors[page.Cursor] = true
		query.Set("cursor", page.Cursor)
	}
	if len(objects) < lowerBound || (exactTotal >= 0 && len(objects) != exactTotal) {
		return nil, errors.New("Hub returned a partial or inconsistent catalog listing")
	}
	sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
	return items, nil
}

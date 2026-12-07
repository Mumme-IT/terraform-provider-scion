package trigger

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/diag"
)

type triggerAPI struct {
	client    *hub.Client
	namespace string
}

func triggerRoute(projectID string, item ...string) []string {
	return append([]string{"projects", projectID, "triggers"}, item...)
}

func (api triggerAPI) item(ctx context.Context, projectID, id string) (Snapshot, error) {
	var raw json.RawMessage
	response, err := api.client.Do(ctx, hub.Request{
		Method: http.MethodGet, Segments: triggerRoute(projectID, id),
	}, &raw)
	if err != nil {
		return Snapshot{}, err
	}
	return readHTTPResponse(response, raw, http.StatusOK, projectID, id)
}

func readHTTPResponse(response hub.Response, raw json.RawMessage, status int, projectID, id string) (Snapshot, error) {
	if response.StatusCode != status {
		return Snapshot{}, unexpectedStatus(response)
	}
	if response.ETag == nil {
		return Snapshot{}, errors.New("Hub did not return one canonical revision ETag")
	}
	return DecodeResponse(raw, fmt.Sprintf(`"%d"`, *response.ETag), projectID, id)
}

func unexpectedStatus(response hub.Response) error {
	if response.RequestID != "" {
		return fmt.Errorf("unexpected Hub HTTP %d; request ID %s", response.StatusCode, response.RequestID)
	}
	return fmt.Errorf("unexpected Hub HTTP %d", response.StatusCode)
}

func triggerNotFound(err error) bool {
	var failure *hub.APIError
	return errors.As(err, &failure) && failure.TriggerNotFound
}

type objectScope struct {
	Namespace string `json:"namespace,omitempty"`
	User      string `json:"user,omitempty"`
}

type privateReader interface {
	GetKey(context.Context, string) ([]byte, diag.Diagnostics)
}

type privateWriter interface {
	SetKey(context.Context, string, []byte) diag.Diagnostics
}

const scopeKey = "trigger_scope_v1"

func getScope(ctx context.Context, private privateReader, diagnostics *diag.Diagnostics) objectScope {
	raw, diags := private.GetKey(ctx, scopeKey)
	diagnostics.Append(diags...)
	var scope objectScope
	if len(raw) != 0 && json.Unmarshal(raw, &scope) != nil {
		diagnostics.AddError("Unreadable trigger scope", "Restore the state or re-import the trigger in its verified project.")
	}
	return scope
}

func saveScope(ctx context.Context, private privateWriter, diagnostics *diag.Diagnostics, scope objectScope) {
	if scope.Namespace != "" {
		raw, _ := json.Marshal(scope)
		diagnostics.Append(private.SetKey(ctx, scopeKey, raw)...)
	}
}

func namespaceFingerprint(endpoint string) string {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		u.ForceQuery || u.RawQuery != "" || u.Fragment != "" {
		return ""
	}
	port := u.Port()
	if port == "" {
		port = "443"
	}
	return fingerprint("https://" + net.JoinHostPort(strings.ToLower(u.Hostname()), port) + u.Path)
}

func fingerprint(data string) string {
	sum := sha256.Sum256([]byte(data))
	return hex.EncodeToString(sum[:])
}

func (api triggerAPI) checkNamespace(scope objectScope) error {
	if scope.Namespace != "" && scope.Namespace != api.namespace {
		return errors.New("the configured Hub HTTPS namespace differs from the namespace recorded in state or cannot be verified")
	}
	return nil
}

// userFingerprint returns whether /auth/me was readable, separately from
// whether it identifies a supported non-agent user. Profile access is not
// mandatory for working with an item the Hub does allow this caller to read.
func (api triggerAPI) userFingerprint(ctx context.Context, projectID string) (string, bool) {
	var raw json.RawMessage
	response, err := api.client.Do(ctx, hub.Request{Method: http.MethodGet, Segments: []string{"auth", "me"}}, &raw)
	var user struct {
		ID        string `json:"id"`
		Principal string `json:"principalKind"`
		Kind      string `json:"credentialKind"`
		Scope     string `json:"credentialScope"`
	}
	if err != nil || response.StatusCode != http.StatusOK || json.Unmarshal(raw, &user) != nil {
		return "", false
	}
	if user.Principal != "user" || !canonicalUUID.MatchString(user.ID) {
		return "", true
	}
	if !((user.Kind == "interactive" && user.Scope == "hub") ||
		(user.Kind == "uat" && (user.Scope == "hub" || user.Scope == "project:"+projectID))) {
		return "", true
	}
	return fingerprint(user.ID), true
}

func (api triggerAPI) bindScope(ctx context.Context, projectID string, scope objectScope) (objectScope, error) {
	if api.namespace == "" {
		return scope, nil
	}
	user, readable := api.userFingerprint(ctx, projectID)
	if readable && scope.User != "" && user != scope.User {
		return scope, errors.New("the Hub user differs from the user recorded in state or no longer presents a supported user credential")
	}
	scope.Namespace = api.namespace
	if user != "" {
		scope.User = user
	}
	return scope, nil
}

// confirmAbsence is only called after an exact item GET 404 for canonical
// IDs. A prior positive read or write must have bound state to this namespace.
func (api triggerAPI) confirmAbsence(ctx context.Context, projectID string, scope objectScope) error {
	if api.namespace == "" || api.namespace != scope.Namespace || scope.User == "" {
		return errors.New("trigger absence is unconfirmed: state has no verified Hub namespace and user binding")
	}
	user, _ := api.userFingerprint(ctx, projectID)
	if user == "" || user != scope.User {
		return errors.New("trigger absence is unconfirmed: the Hub did not confirm the same non-agent user")
	}
	var project struct {
		ID string `json:"id"`
	}
	response, err := api.client.Do(ctx, hub.Request{Method: http.MethodGet, Segments: []string{"projects", projectID}}, &project)
	if err != nil {
		return fmt.Errorf("trigger absence is unconfirmed: cannot verify the parent project: %w", err)
	}
	if response.StatusCode != http.StatusOK || project.ID != projectID {
		return errors.New("trigger absence is unconfirmed: the Hub did not return the canonical parent project")
	}
	return nil
}

func sameDefinition(a, b Definition) bool {
	return reflect.DeepEqual(a, b)
}

func sameWriteBase(a, b Snapshot) bool {
	return a.Revision == b.Revision && a.Status == b.Status && a.StatusReason == b.StatusReason &&
		a.ResolvedNotifyID == b.ResolvedNotifyID && slices.Equal(a.ResolvedActionIDs, b.ResolvedActionIDs) &&
		slices.EqualFunc(a.ObservedUntrustedVars, b.ObservedUntrustedVars, slices.Equal[[]string]) &&
		definitionMatches(b.Definition, a.Definition, true) && slices.EqualFunc(a.ActionRoles, b.ActionRoles,
		func(a, b ActionRole) bool { return a.Stored == b.Stored && a.Source == b.Source })
}

// candidate describes an observation after an ambiguous create. It never
// assigns ownership, even if the exact-name item has the intended definition.
func (api triggerAPI) candidates(ctx context.Context, projectID string, desired Definition) string {
	const incomplete = "The exact-name lookup was incomplete or restricted."
	query := url.Values{"name": {desired.Name}}
	seenCursors, seenIDs := map[string]bool{}, map[string]bool{}
	var candidates []string
	finish := func(note string) string {
		if len(candidates) == 0 {
			return note
		}
		return " Visible candidates: " + strings.Join(candidates, "; ") + ". " + note
	}
	const maxProjectTriggers = 200
	total := -1
	for range maxProjectTriggers {
		var page struct {
			Triggers []struct {
				ID        string `json:"id"`
				ProjectID string `json:"projectId"`
				Name      string `json:"name"`
			} `json:"triggers"`
			Cursor string `json:"nextCursor"`
			Scope  string `json:"scope"`
			Total  *int   `json:"totalCount"`
		}
		response, err := api.client.Do(ctx, hub.Request{
			Method: http.MethodGet, Segments: triggerRoute(projectID), Query: query,
		}, &page)
		if err != nil || response.StatusCode != http.StatusOK || page.Triggers == nil {
			return finish(incomplete)
		}
		for _, row := range page.Triggers {
			if row.ProjectID != projectID || row.Name != desired.Name || !canonicalUUID.MatchString(row.ID) ||
				seenIDs[row.ID] || len(seenIDs) == maxProjectTriggers {
				return finish(incomplete)
			}
			seenIDs[row.ID] = true
			item, err := api.item(ctx, projectID, row.ID)
			switch {
			case err != nil, item.Definition.Name != desired.Name:
				candidates = append(candidates, projectID+"/"+row.ID+" (definition unconfirmed)")
			case !definitionMatches(item.Definition, desired, true):
				candidates = append(candidates, projectID+"/"+row.ID+" (definition differs)")
			default:
				candidates = append(candidates, projectID+"/"+row.ID+" (definition matches; ownership unconfirmed)")
			}
		}
		if page.Scope != "" || page.Total == nil || *page.Total < len(seenIDs) || *page.Total > maxProjectTriggers ||
			(total >= 0 && *page.Total != total) {
			return finish(incomplete)
		}
		total = *page.Total
		if page.Cursor == "" {
			if len(seenIDs) != total {
				return finish(incomplete)
			}
			return finish("The lookup does not prove ownership or absence.")
		}
		if seenCursors[page.Cursor] {
			return finish(incomplete)
		}
		seenCursors[page.Cursor] = true
		query.Set("cursor", page.Cursor)
	}
	return finish(incomplete)
}

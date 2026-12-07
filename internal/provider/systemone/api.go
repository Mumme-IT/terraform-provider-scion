// Package systemone implements the pinned Scion Hub System One API.
package systemone

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/diag"
)

const (
	gate              = "hub.system_one"
	adminAccess       = "The Hub System One admin routes require a pre-supplied interactive session credential and System One instance permissions. User access tokens cannot use these routes."
	callerDescription = "Fingerprint of the Hub API endpoint, principal, and credential boundary. Renewing a token within that boundary does not change the fingerprint. It does not detect DNS changes or a different Hub served at the same endpoint."
)

var (
	instanceNamePattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	uuidPattern         = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
	principalPattern    = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
)

type connection struct{ client *hub.Client }

func (c *connection) configure(data any, diags *diag.Diagnostics) {
	c.client = nil
	if data == nil {
		return
	}
	client, ok := data.(*hub.Client)
	if !ok || client == nil {
		diags.AddError("Unexpected Scion provider configuration", "System One requires a configured Hub client.")
		return
	}
	c.client = client
}

func validName(name string) bool {
	return len(name) <= 63 && instanceNamePattern.MatchString(name)
}

func instanceRoute(tail ...string) []string {
	return append([]string{"admin", "system-one", "instances"}, tail...)
}

func bindingRoute(project string, tail ...string) []string {
	return append([]string{"projects", project, "system-one", "instances"}, tail...)
}

func (c connection) request(ctx context.Context, req hub.Request, result any, expected int) (hub.Response, error) {
	if c.client == nil {
		return hub.Response{}, errors.New("System One requires a configured Hub client")
	}
	response, err := c.client.Do(ctx, req, result)
	if err == nil && response.StatusCode != expected {
		err = fmt.Errorf("unexpected Hub HTTP %d (expected %d)", response.StatusCode, expected)
	}
	if err == nil {
		return response, nil
	}
	if response.RequestID != "" && !strings.Contains(err.Error(), response.RequestID) {
		err = fmt.Errorf("%w; request ID %s", err, response.RequestID)
	}
	if response.StatusCode == http.StatusNotFound {
		err = fmt.Errorf("%w. Verify the Hub, target, and %s experiment; HTTP 404 alone does not confirm absence", err, gate)
	}
	if len(req.Segments) > 0 && req.Segments[0] == "admin" &&
		(response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden) {
		err = fmt.Errorf("%w. %s", err, adminAccess)
	}
	return response, err
}

func (c connection) read(ctx context.Context, segments []string, result any) error {
	_, err := c.request(ctx, hub.Request{Method: http.MethodGet, Segments: segments}, result, http.StatusOK)
	return err
}

func uncertain(response hub.Response) bool {
	return response.StatusCode < 400 || response.StatusCode >= 500 || response.StatusCode == http.StatusRequestTimeout
}

// caller verifies the configured endpoint and authenticated identity without
// storing the endpoint, principal ID, or credential in plaintext.
func (c connection) caller(ctx context.Context, prior string) (string, error) {
	var me struct {
		ID    string    `json:"id"`
		Kind  string    `json:"principalKind"`
		Cred  string    `json:"credentialKind"`
		Scope string    `json:"credentialScope"`
		Error *struct{} `json:"error"`
	}
	if err := c.read(ctx, []string{"auth", "me"}, &me); err != nil {
		return "", fmt.Errorf("cannot verify the Hub caller: %w", err)
	}
	project, projectScoped := strings.CutPrefix(me.Scope, "project:")
	if me.Error != nil || !principalPattern.MatchString(me.ID) || (me.Kind != "user" && me.Kind != "dev") ||
		(me.Cred != "interactive" && me.Cred != "dev" && me.Cred != "uat") ||
		!(me.Scope == "hub" || me.Cred == "uat" && projectScoped && uuidPattern.MatchString(project)) {
		return "", errors.New("the Hub did not confirm a user identity and credential boundary")
	}
	caller := callerFingerprint(c.client.EndpointFingerprint(), me.Kind, me.ID, me.Cred, me.Scope)
	if prior != "" && caller != prior {
		return "", errors.New("the current Hub endpoint, principal, or credential boundary differs from the stored fingerprint; verify the provider configuration")
	}
	return caller, nil
}

func callerFingerprint(endpoint, principalKind, principalID, credentialKind, scope string) string {
	identity := strings.Join([]string{endpoint, principalKind, principalID, credentialKind, scope}, "/")
	return fmt.Sprintf("%x", sha256.Sum256([]byte(identity)))
}

type instanceIdentity struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func (i instanceIdentity) matches(name string) bool {
	return i.Name == name && uuidPattern.MatchString(i.ID)
}

// getInstance checks the collection after a structured item 404. The pinned
// handler uses the same error code for a missing route and a missing instance.
// The admin collection is unfiltered and requires the same credential and gate.
func (c connection) getInstance(ctx context.Context, name string) (*instanceDTO, error) {
	var item instanceDTO
	err := c.read(ctx, instanceRoute(name), &item)
	if err == nil {
		if item.Error != nil {
			return nil, errors.New("the Hub returned an error in the instance response")
		}
		if !item.matches(name) {
			return nil, errors.New("the Hub returned a different instance name or an invalid UUID")
		}
		return &item, nil
	}
	var apiError *hub.APIError
	if !errors.As(err, &apiError) || apiError.StatusCode != http.StatusNotFound || apiError.Code != "not_found" {
		return nil, err
	}
	if checkErr := c.confirmInstanceAbsent(ctx, name); checkErr != nil {
		return nil, fmt.Errorf("%w. Collection verification failed: %v", err, checkErr)
	}
	return nil, nil
}

func (c connection) confirmInstanceAbsent(ctx context.Context, name string) error {
	names, ids, cursors := map[string]bool{}, map[string]bool{}, map[string]bool{}
	cursor, total := "", -1
	for {
		query := url.Values{"limit": {"500"}}
		if cursor != "" {
			query.Set("cursor", cursor)
		}
		var page struct {
			Instances []instanceIdentity `json:"instances"`
			Total     *int               `json:"totalCount"`
			Next      string             `json:"nextCursor"`
			Error     *struct{}          `json:"error"`
		}
		_, err := c.request(ctx, hub.Request{Method: http.MethodGet, Segments: instanceRoute(), Query: query}, &page, http.StatusOK)
		if err != nil {
			return err
		}
		if page.Error != nil || page.Instances == nil || page.Total == nil || *page.Total < 0 ||
			(total >= 0 && *page.Total != total) {
			return errors.New("the Hub returned an incomplete or inconsistent instance collection")
		}
		total = *page.Total
		for _, item := range page.Instances {
			if item.Name == name {
				return errors.New("the instance is still visible in the Hub collection")
			}
			if !validName(item.Name) || !uuidPattern.MatchString(item.ID) || names[item.Name] || ids[item.ID] {
				return errors.New("the Hub instance collection contains invalid or repeated identities")
			}
			names[item.Name], ids[item.ID] = true, true
		}
		if page.Next == "" && len(names) == total {
			return nil
		}
		if page.Next == "" || cursors[page.Next] || len(page.Instances) == 0 || len(names) >= total {
			return errors.New("the Hub returned incomplete or repeated instance pages")
		}
		cursor = page.Next
		cursors[cursor] = true
	}
}

type projectBindings struct {
	ProjectID string    `json:"projectId"`
	Instances []string  `json:"instances"`
	Error     *struct{} `json:"error"`
}

func (p projectBindings) complete(project string) bool {
	if p.Error != nil || p.ProjectID != project || p.Instances == nil {
		return false
	}
	seen := make(map[string]bool, len(p.Instances))
	for _, name := range p.Instances {
		if !validName(name) || seen[name] {
			return false
		}
		seen[name] = true
	}
	return true
}

// A successful, complete list is bound to the exact project UUID. The pinned
// handler authorizes access before returning the entire allowlist.
func (c connection) hasBinding(ctx context.Context, project, name string) (bool, error) {
	var list projectBindings
	if err := c.read(ctx, bindingRoute(project), &list); err != nil {
		return false, err
	}
	if !list.complete(project) {
		return false, errors.New("the Hub returned an incomplete list or a different project UUID")
	}
	return slices.Contains(list.Instances, name), nil
}

type projectRef struct {
	ID   string `json:"id" tfsdk:"id"`
	Name string `json:"name" tfsdk:"name"`
}

func (c connection) instanceProjects(ctx context.Context, name string) ([]projectRef, error) {
	var list struct {
		Instance string       `json:"instance"`
		Projects []projectRef `json:"projects"`
		Error    *struct{}    `json:"error"`
	}
	if err := c.read(ctx, instanceRoute(name, "projects"), &list); err != nil {
		return nil, err
	}
	if list.Error != nil || list.Instance != name || list.Projects == nil {
		return nil, errors.New("the Hub returned an incomplete project list or a different instance name")
	}
	seen := make(map[string]bool, len(list.Projects))
	for _, project := range list.Projects {
		if !uuidPattern.MatchString(project.ID) || project.Name == "" || seen[project.ID] {
			return nil, errors.New("the Hub returned an incomplete or duplicate project identity")
		}
		seen[project.ID] = true
	}
	return list.Projects, nil
}

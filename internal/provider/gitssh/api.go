// Package gitssh manages project Git SSH keys and separates host trust from key rotation.
package gitssh

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"time"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/Mumme-IT/scion-terraform-provider/internal/provider/credentials"
	"github.com/hashicorp/terraform-plugin-framework/diag"
)

var canonicalUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

type projectScope struct {
	endpoint  string
	principal string
}

func configure(data any, target **hub.Client, diagnostics *diag.Diagnostics) {
	if data == nil {
		return
	}
	client, ok := data.(*hub.Client)
	if !ok || client == nil {
		diagnostics.AddError("Unexpected Scion provider configuration", "Git SSH operations require a configured Hub client.")
		return
	}
	*target = client
}

func checkScope(ctx context.Context, client *hub.Client, id string, prior projectScope) (projectScope, error) {
	if !canonicalUUID.MatchString(id) {
		return projectScope{}, errors.New("use a canonical, lowercase project UUID")
	}
	if client == nil {
		return projectScope{}, errors.New("configure the Scion provider first")
	}
	endpoint := client.EndpointFingerprint()
	if prior.endpoint != "" && prior.endpoint != endpoint {
		return projectScope{}, errors.New("the configured Hub differs from the Hub recorded in state")
	}
	var actor struct {
		ID        string `json:"id"`
		Principal string `json:"principalKind"`
		Kind      string `json:"credentialKind"`
		Scope     string `json:"credentialScope"`
	}
	if err := exchange(ctx, client, hub.Request{Method: http.MethodGet, Segments: []string{"auth", "me"}}, http.StatusOK, &actor); err != nil {
		return projectScope{}, err
	}
	userCredential := (actor.Kind == "interactive" && actor.Scope == "hub") ||
		(actor.Kind == "uat" && (actor.Scope == "hub" || actor.Scope == "project:"+id))
	if actor.Principal != "user" || !userCredential || !canonicalUUID.MatchString(actor.ID) {
		return projectScope{}, errors.New("use an interactive Hub user credential or a user access token for this Hub or project")
	}
	if prior.principal != "" && prior.principal != actor.ID {
		return projectScope{}, errors.New("the authenticated Hub user differs from the user recorded in state")
	}
	var project struct {
		ID string `json:"id"`
	}
	if err := exchange(ctx, client, hub.Request{Method: http.MethodGet, Segments: []string{"projects", id}}, http.StatusOK, &project); err != nil {
		return projectScope{}, err
	}
	if project.ID != id {
		return projectScope{}, errors.New("the Hub did not confirm the requested project")
	}
	return projectScope{endpoint: endpoint, principal: actor.ID}, nil
}

func projectRoute(id, route, method string, body any) hub.Request {
	return hub.Request{Method: method, Segments: []string{"projects", id, "git", route}, Body: body}
}

func exchange(ctx context.Context, client *hub.Client, req hub.Request, want int, result any) error {
	response, err := client.Do(ctx, req, result)
	if err == nil && response.StatusCode == want {
		return nil
	}
	detail := credentials.RequestFailure(response.StatusCode, err)
	if response.StatusCode == http.StatusConflict {
		detail += " Verify the current version and ownership, then create a new plan."
	}
	return errors.New(detail)
}

type keyMetadata struct {
	Project     string    `json:"project_id"`
	Version     int64     `json:"version"`
	PublicKey   string    `json:"public_key"`
	Fingerprint string    `json:"fingerprint"`
	KeyType     string    `json:"key_type"`
	CreatedAt   time.Time `json:"created_at"`
}

type keyWrite struct {
	Generate        bool   `json:"generate,omitempty"`
	PrivateKey      string `json:"private_key,omitempty"`
	ExpectedVersion int64  `json:"expected_version"`
}

func readKey(ctx context.Context, client *hub.Client, id string) (keyMetadata, error) {
	var key keyMetadata
	if err := exchange(ctx, client, projectRoute(id, "ssh-key", http.MethodGet, nil), http.StatusOK, &key); err != nil {
		// The shared client does not distinguish the item 404 from a gate or route
		// 404. Treat it as ambiguous rather than removing state on refresh.
		return keyMetadata{}, err
	}
	return key, key.validate(id)
}

func (k keyMetadata) validate(id string) error {
	switch k.KeyType {
	case "ssh-ed25519", "ssh-rsa", "ecdsa-sha2-nistp256", "ecdsa-sha2-nistp384":
	default:
		return errors.New("the Hub returned an unsupported project SSH key type")
	}
	if k.Project != id || k.Version < 1 || k.CreatedAt.IsZero() ||
		!matchesPublicKey(k.PublicKey, k.KeyType, k.Fingerprint) {
		return errors.New("the Hub did not return valid project SSH public metadata")
	}
	return nil
}

func (k keyMetadata) equal(other keyMetadata) bool {
	return k.Project == other.Project && k.Version == other.Version && k.PublicKey == other.PublicKey &&
		k.Fingerprint == other.Fingerprint && k.CreatedAt.Equal(other.CreatedAt)
}

type hostsMetadata struct {
	Project    string `json:"project_id"`
	Version    int64  `json:"version"`
	KnownHosts string `json:"known_hosts"`
	Source     string `json:"known_hosts_source"`
}

type hostsWrite struct {
	KnownHosts      string `json:"known_hosts"`
	Source          string `json:"source,omitempty"`
	ExpectedVersion int64  `json:"expected_version"`
}

func readHosts(ctx context.Context, client *hub.Client, id string) (hostsMetadata, error) {
	var hosts hostsMetadata
	if err := exchange(ctx, client, projectRoute(id, "ssh-known-hosts", http.MethodGet, nil), http.StatusOK, &hosts); err != nil {
		return hostsMetadata{}, err
	}
	return hosts, hosts.validate(id)
}

func (h hostsMetadata) validate(id string) error {
	if h.Project != id || h.Version < 1 {
		return errors.New("the Hub did not confirm the project and version for Known Hosts")
	}
	if h.KnownHosts == "" && h.Source == "" {
		return nil
	}
	normalized, err := normalizeKnownHosts(h.KnownHosts)
	if err != nil || normalized == "" || normalized != h.KnownHosts || (h.Source != "pinned" && h.Source != "scanned") {
		return errors.New("the Hub did not return canonical Known Hosts pins and source")
	}
	return nil
}

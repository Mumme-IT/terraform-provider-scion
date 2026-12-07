package startsettings

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type addInjectedSkillRequest struct {
	SkillURI     string `json:"skillUri"`
	SkillAs      string `json:"skillAs,omitempty"`
	Optional     bool   `json:"optional,omitempty"`
	AllowProgeny bool   `json:"allowProgeny,omitempty"` // User scope only.
	SortOrder    int64  `json:"sortOrder,omitempty"`
}

type injectedSkillEntry struct {
	addInjectedSkillRequest
	ID        string `json:"id"`
	SkillName string `json:"skillName,omitempty"`
	SkillSlug string `json:"skillSlug,omitempty"`
}

type injectedSkillList struct {
	responseFlags
	Entries []injectedSkillEntry `json:"entries"`
}

type hubInjectedSkillReference struct {
	URI      string `json:"uri"`
	As       string `json:"as,omitempty"`
	Optional bool   `json:"optional,omitempty"`
	Scope    string `json:"scope,omitempty"`
}

type hubInjectedSkills struct {
	responseFlags
	System      []hubInjectedSkillReference `json:"system"`
	UserDefined []hubInjectedSkillReference `json:"user_defined"`
}

var (
	skillName    = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,62}[a-z0-9])?$`)
	skillLabel   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	skillVersion = regexp.MustCompile(`^[A-Za-z0-9.^~*+<>=,|-]+$`)
)

// Keep bank references verbatim. Exclude transport URLs, credentials and
// percent escapes; the Hub still parses and resolves the reference itself.
func bankSkillURI(uri string) bool {
	if !strings.HasPrefix(uri, "skill://") {
		return skillName.MatchString(uri) && !canonicalUUID.MatchString(uri)
	}
	address, version, hasVersion := strings.Cut(strings.TrimPrefix(uri, "skill://"), "@")
	if hasVersion && !skillVersion.MatchString(version) {
		return false
	}
	parts := strings.Split(address, "/")
	if len(parts) > 4 || !skillName.MatchString(parts[len(parts)-1]) {
		return false
	}
	for i, part := range parts[:len(parts)-1] {
		if i == 0 && part == "" {
			continue // The Hub supports an omitted registry: skill:///global/name.
		}
		if !skillLabel.MatchString(part) {
			return false
		}
	}
	return true
}

type injectionScope struct {
	Scope     types.String `tfsdk:"scope"`
	ProjectID types.String `tfsdk:"project_id"`
	UserID    types.String `tfsdk:"user_id"`
}

func (s injectionScope) validate(allowUnknown bool) error {
	if allowUnknown && s.Scope.IsUnknown() {
		return nil
	}
	switch s.Scope.ValueString() {
	case "project":
		if !(s.UserID.IsNull() || allowUnknown && s.UserID.IsUnknown()) ||
			!(validUUID(s.ProjectID.ValueString()) || allowUnknown && s.ProjectID.IsUnknown()) {
			return errors.New("project scope requires a canonical project_id UUID and no user_id")
		}
	case "user":
		if !(s.ProjectID.IsNull() || allowUnknown && s.ProjectID.IsUnknown()) ||
			!(validUUID(s.UserID.ValueString()) || allowUnknown && s.UserID.IsUnknown()) {
			return errors.New("user scope requires a canonical user_id UUID and no project_id")
		}
	default:
		return errors.New(`scope must be "project" or "user"`)
	}
	return nil
}

func (s injectionScope) segments() []string {
	if s.Scope.ValueString() == "project" {
		return []string{"projects", s.ProjectID.ValueString(), "injected-skills"}
	}
	return []string{"users", "me", "injected-skills"}
}

func (s injectionScope) profile(ctx context.Context, client *hub.Client) (injectionProfile, error) {
	var profile injectionProfile
	_, err := injectionRequest(ctx, client, hub.Request{Method: http.MethodGet, Segments: []string{"auth", "me"}}, &profile, http.StatusOK)
	if err != nil {
		return injectionProfile{}, err
	}
	if profile.incomplete() || !validUUID(profile.ID) {
		return injectionProfile{}, errors.New("Hub did not confirm a canonical principal UUID")
	}
	if s.Scope.ValueString() == "user" {
		switch profile.Principal {
		case "user", "dev", "visitor":
		default:
			return injectionProfile{}, errors.New("Hub did not confirm a user principal for /users/me")
		}
		if profile.ID != s.UserID.ValueString() {
			return injectionProfile{}, errors.New("authenticated Hub user differs from user_id")
		}
	}
	return profile, nil
}

type injectionProfile struct {
	responseFlags
	ID         string `json:"id"`
	Principal  string `json:"principalKind"`
	Credential string `json:"credentialKind"`
	Boundary   string `json:"credentialScope"`
}

func (s injectionScope) list(ctx context.Context, client *hub.Client) ([]injectedSkillEntry, error) {
	var list injectedSkillList
	_, err := injectionRequest(ctx, client, hub.Request{Method: http.MethodGet, Segments: s.segments()}, &list, http.StatusOK)
	if err != nil {
		return nil, err
	}
	if list.Entries == nil || list.incomplete() {
		return nil, errors.New("Hub returned an incomplete injected skill list")
	}
	seen := make(map[string]bool, len(list.Entries))
	for _, entry := range list.Entries {
		if !validUUID(entry.ID) || seen[entry.ID] || entry.SkillURI == "" ||
			s.Scope.ValueString() == "project" && entry.AllowProgeny {
			return nil, errors.New("Hub returned invalid or duplicate injected skill entries")
		}
		seen[entry.ID] = true
	}
	return list.Entries, nil
}

func (s injectionScope) find(ctx context.Context, client *hub.Client, id string) (injectedSkillEntry, error) {
	entries, err := s.list(ctx, client)
	if err != nil {
		return injectedSkillEntry{}, err
	}
	for _, entry := range entries {
		if entry.ID == id {
			return entry, nil
		}
	}
	return injectedSkillEntry{}, nil
}

func injectionRequest(ctx context.Context, client *hub.Client, request hub.Request, result any, expected int) (int, error) {
	response, err := client.Do(ctx, request, result)
	if err == nil && response.StatusCode != expected {
		err = fmt.Errorf("unexpected Hub response: HTTP %d, expected %d", response.StatusCode, expected)
	}
	return response.StatusCode, err
}

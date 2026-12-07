// Package startsettings exposes Scion pre-start hook metadata and injected skills.
package startsettings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
)

var canonicalUUID = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

func validUUID(id string) bool {
	return id != "00000000-0000-0000-0000-000000000000" && canonicalUUID.MatchString(id)
}

// hookMetadata deliberately excludes scripts, descriptions, and author identities.
type hookMetadata struct {
	ID     string `json:"id" tfsdk:"id"`
	Name   string `json:"name" tfsdk:"name"`
	Slug   string `json:"slug" tfsdk:"slug"`
	Status string `json:"status" tfsdk:"status"`
}

type hookResponse struct {
	hookMetadata
	Scope     string `json:"scope"`
	ProjectID string `json:"projectId"`
}

func (hook hookResponse) check(scope, projectID string) error {
	if hook.Scope != scope || hook.ProjectID != projectID {
		return errors.New("Hub returned a pre-start hook outside the requested scope")
	}
	if !validUUID(hook.ID) || hook.Name == "" || hook.Slug == "" {
		return errors.New("Hub returned invalid pre-start hook identity metadata")
	}
	if hook.Status != "active" && hook.Status != "archived" {
		return errors.New("Hub returned an unknown pre-start hook status")
	}
	return nil
}

type responseFlags struct {
	Error      *json.RawMessage  `json:"error"`
	Warnings   []json.RawMessage `json:"warnings"`
	NextCursor *json.RawMessage  `json:"nextCursor"`
	Partial    bool              `json:"partial"`
	Truncated  bool              `json:"truncated"`
}

func (f responseFlags) incomplete() bool {
	return f.Error != nil || len(f.Warnings) != 0 || f.NextCursor != nil || f.Partial || f.Truncated
}

func hookPath(projectID string) []string {
	if projectID != "" {
		return []string{"projects", projectID, "pre-start-hooks"}
	}
	return []string{"pre-start-hooks"}
}

func readHook(ctx context.Context, client *hub.Client, scope, projectID, id string) (hookMetadata, error) {
	var hook struct {
		hookResponse
		responseFlags
	}
	if err := getHookJSON(ctx, client, append(hookPath(projectID), id), &hook); err != nil {
		return hookMetadata{}, err
	}
	if hook.incomplete() {
		return hookMetadata{}, errors.New("Hub returned an incomplete pre-start hook response")
	}
	if err := hook.check(scope, projectID); err != nil {
		return hookMetadata{}, err
	}
	if hook.ID != id {
		return hookMetadata{}, errors.New("Hub returned a different pre-start hook identity")
	}
	return hook.hookMetadata, nil
}

func listHooks(ctx context.Context, client *hub.Client, scope, projectID string) ([]hookMetadata, error) {
	var list struct {
		responseFlags
		Hooks []hookResponse `json:"hooks"`
	}
	if err := getHookJSON(ctx, client, hookPath(projectID), &list); err != nil {
		return nil, err
	}
	if list.Hooks == nil || list.incomplete() {
		return nil, errors.New("Hub returned an incomplete pre-start hook list")
	}

	hooks := make([]hookMetadata, 0, len(list.Hooks))
	ids := make(map[string]bool, len(list.Hooks))
	for _, hook := range list.Hooks {
		if err := hook.check(scope, projectID); err != nil {
			return nil, err
		}
		if ids[hook.ID] {
			return nil, errors.New("Hub returned a duplicate pre-start hook ID")
		}
		ids[hook.ID] = true
		hooks = append(hooks, hook.hookMetadata)
	}
	return hooks, nil
}

func getHookJSON(ctx context.Context, client *hub.Client, segments []string, result any) error {
	response, err := client.Do(ctx, hub.Request{Method: http.MethodGet, Segments: segments}, result)
	if response.StatusCode >= 200 && response.StatusCode < 300 && response.StatusCode != http.StatusOK {
		err = fmt.Errorf("unexpected Hub response: HTTP %d, expected 200", response.StatusCode)
	}
	return err
}

package compatibility_test

import (
	"reflect"
	"testing"

	"github.com/Mumme-IT/scion-terraform-provider/internal/compatibility"
)

func TestProfileRequiresExactVerifiedCommit(t *testing.T) {
	for _, commit := range []string{
		"", "unknown", "main", "v0.4.0", "v0.4.0-preview.6", "121a720",
		"83d05462ba7e912ce172d542f3fd4c3b1df609f1", // nightly-20261207
		"e6f41dd03951a3574b5c1663949c518a4f3a8fdb", // later main
	} {
		if profile, ok := compatibility.ForVerifiedCommit(commit); ok || !reflect.DeepEqual(profile, compatibility.Profile{}) {
			t.Errorf("%q must not select a profile: %+v", commit, profile)
		}
	}
}

func TestPinnedProfiles(t *testing.T) {
	// Pins and expectations come from the router, DTOs and CEL environments
	// linked in docs/compatibility.md, not the running provider.
	for _, tc := range []struct {
		name   string
		commit string
		want   compatibility.Profile
	}{
		{
			name:   "baseline",
			commit: "8333e761f381d4baa0ea8019712aa76ec97ea03d",
			want: compatibility.Profile{
				CELVersion:       2,
				PresetSources:    map[string][]string{"github": {"hub.triggers", "hub.github_triggers"}},
				JiraAdminGate:    "hub.jira_integration",
				SCIMAdminGate:    "hub.scim_provisioning",
				ProjectBroadcast: true,
			},
		},
		{
			name:   "comparison",
			commit: "121a72072bdd650713b7950f142608e42efd844e",
			want: compatibility.Profile{
				CELVersion: 3,
				PresetSources: map[string][]string{
					"github": {"hub.triggers", "hub.github_triggers"},
					"chat":   {"hub.triggers", "hub.chat_triggers"},
					"jira":   {"hub.triggers", "hub.jira_integration", "hub.jira_triggers"},
				},
				PresetCompileProject:   true,
				IncludeAgentMessages:   true,
				MessageOfflineStart:    true,
				JiraAdminGate:          "hub.jira_integration",
				JiraWebhookGate:        "hub.jira_integration",
				SCIMAdminGate:          "hub.scim_provisioning",
				SCIMProtocolGate:       "hub.scim_provisioning",
				AppSnapshotsGates:      []string{"project.applications", "project.template_bundles"},
				ProjectAppGates:        []string{"project.applications", "project.template_bundles"},
				WorkspaceMigrationGate: "hub.workspace_migration",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := compatibility.ForVerifiedCommit(tc.commit)
			if !ok || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("profile for %s:\n got %+v\nwant %+v", tc.commit, got, tc.want)
			}
		})
	}
}

// Package compatibility describes the offline U01 comparison. These source
// facts do not detect deployments, authorize operations, or enable features.
package compatibility

const (
	BaselineCommit   = "8333e761f381d4baa0ea8019712aa76ec97ea03d"
	ComparisonCommit = "121a72072bdd650713b7950f142608e42efd844e"
)

// Profile records the Scion contract at one of the two studied revisions.
// Empty gates mark absent surfaces. Each nonempty gate list requires all its
// experiments. Preset routes open when at least one listed source is enabled.
type Profile struct {
	CELVersion             int
	PresetSources          map[string][]string
	PresetCompileProject   bool // compile accepts optional project_id
	IncludeAgentMessages   bool
	MessageOfflineStart    bool
	JiraAdminGate          string
	JiraWebhookGate        string // ingress registration, not routing eligibility
	SCIMAdminGate          string
	SCIMProtocolGate       string
	AppSnapshotsGates      []string
	ProjectAppGates        []string
	WorkspaceMigrationGate string
	ProjectBroadcast       bool
}

// ForVerifiedCommit looks up offline evidence by exact source revision.
// Callers must establish provenance separately. An unknown revision has no
// fallback profile, and even a match is not permission to read or mutate a hub.
func ForVerifiedCommit(commit string) (Profile, bool) {
	switch commit {
	case BaselineCommit:
		return Profile{
			CELVersion:       2,
			PresetSources:    map[string][]string{"github": {"hub.triggers", "hub.github_triggers"}},
			JiraAdminGate:    "hub.jira_integration",
			SCIMAdminGate:    "hub.scim_provisioning",
			ProjectBroadcast: true,
		}, true
	case ComparisonCommit:
		return Profile{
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
		}, true
	default:
		return Profile{}, false
	}
}

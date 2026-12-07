package githubapp

import (
	"context"
	"fmt"
	"net/http"
	"regexp"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
)

// NewInstallationReportDataSource returns the Hub's read-only association report.
func NewInstallationReportDataSource() datasource.DataSource {
	return &installationReportDataSource{}
}

type installationReportDataSource struct{ dataSourceClient }

type associationReport struct {
	Associations []association `json:"associations" tfsdk:"associations"`
	Total        *int64        `json:"total" tfsdk:"total"`
	Unauthorized *int64        `json:"unauthorized" tfsdk:"unauthorized"`
	GeneratedAt  string        `json:"generated_at" tfsdk:"generated_at"`
	Truncated    *bool         `json:"truncated" tfsdk:"truncated"`
}

type association struct {
	ProjectID       string  `json:"project_id" tfsdk:"project_id"`
	ProjectName     string  `json:"project_name" tfsdk:"project_name"`
	GitRemote       *string `json:"git_remote" tfsdk:"git_remote"`
	InstallationID  int64   `json:"installation_id" tfsdk:"installation_id"`
	Authorized      bool    `json:"authorized" tfsdk:"authorized"`
	Basis           *string `json:"basis" tfsdk:"basis"`
	WriteAllowed    bool    `json:"write_allowed" tfsdk:"write_allowed"`
	ExtraReposCount int64   `json:"extra_repos_count" tfsdk:"extra_repos_count"`
	ErrorCode       *string `json:"error_code" tfsdk:"error_code"`
	Reason          *string `json:"-" tfsdk:"reason"`
}

func (*installationReportDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_github_installation_report"
}

func (*installationReportDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Reads the Hub's association report without requesting a forced refresh. Requires " + readPermission + " in Hub scope.",
		Attributes: map[string]schema.Attribute{
			"associations": schema.ListNestedAttribute{
				Computed: true,
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"project_id":        schema.StringAttribute{Computed: true},
					"project_name":      schema.StringAttribute{Computed: true},
					"git_remote":        schema.StringAttribute{Computed: true, Description: "Git remote with user information, query and fragment removed."},
					"installation_id":   schema.Int64Attribute{Computed: true},
					"authorized":        schema.BoolAttribute{Computed: true},
					"basis":             schema.StringAttribute{Computed: true},
					"write_allowed":     schema.BoolAttribute{Computed: true},
					"extra_repos_count": schema.Int64Attribute{Computed: true},
					"error_code":        schema.StringAttribute{Computed: true},
					"reason":            schema.StringAttribute{Computed: true, Description: "Safe summary of the failure indicated by the Hub."},
				}},
			},
			"total":        schema.Int64Attribute{Computed: true, Description: "Number of associations in this report."},
			"unauthorized": schema.Int64Attribute{Computed: true, Description: "Number of reported associations that did not pass authorization."},
			"generated_at": schema.StringAttribute{Computed: true},
			"truncated":    schema.BoolAttribute{Computed: true, Description: "The report may omit associations when true."},
		},
	}
}

func (d *installationReportDataSource) Read(ctx context.Context, _ datasource.ReadRequest, resp *datasource.ReadResponse) {
	var result associationReport
	if !request(ctx, d.client, hub.Request{
		Method:   http.MethodGet,
		Segments: []string{"github-app", "installations", "association-report"},
	}, &result, "Cannot read GitHub installation association report", &resp.Diagnostics) {
		return
	}
	if result.Total == nil || *result.Total != int64(len(result.Associations)) ||
		result.Unauthorized == nil || result.Truncated == nil || result.GeneratedAt == "" {
		resp.Diagnostics.AddError("Incomplete GitHub installation association report", "The Hub did not return consistent report metadata.")
		return
	}
	if result.Associations == nil {
		result.Associations = []association{}
	}
	var unauthorized int64
	for i := range result.Associations {
		entry := &result.Associations[i]
		entry.GitRemote = gitRemote(entry.GitRemote)
		if !entry.Authorized {
			unauthorized++
			reason := "The Hub did not authorize this association."
			if entry.ErrorCode != nil && *entry.ErrorCode == "association_check_failed" {
				reason = "The Hub could not complete the association check."
			}
			entry.Reason = &reason
		}
	}
	if *result.Unauthorized != unauthorized {
		resp.Diagnostics.AddError("Inconsistent GitHub installation association report", "The unauthorized count does not match the associations returned by the Hub.")
		return
	}
	if *result.Truncated {
		resp.Diagnostics.AddWarning("GitHub installation association report truncated", "The Hub returned a partial report. Other associations can exist.")
	}
	if unauthorized > 0 {
		resp.Diagnostics.AddWarning("GitHub installation associations did not pass authorization",
			fmt.Sprintf("The report contains %d denied or unverified associations. Inspect their error codes.", unauthorized))
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &result)...)
}

var scpRemote = regexp.MustCompile(`^(?:[^@\s]+@)?([A-Za-z0-9._-]+):([A-Za-z0-9._-]+/[A-Za-z0-9._-]+)$`)

func gitRemote(raw *string) *string {
	if raw == nil {
		return nil
	}
	if parts := scpRemote.FindStringSubmatch(*raw); parts != nil {
		remote := "ssh://" + parts[1] + "/" + parts[2]
		return &remote
	}
	return metadataURL(raw)
}

package githubrouting

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const (
	optionsKindDescription = "Specify labels, branches, or commands_in_use."
	commandsInUse          = "commands_in_use"
	optionsFillTimeout     = 15 * time.Second // Cache fill timeout on the pinned Hub.
)

func validOptionsKind(kind string) bool {
	return kind == "labels" || kind == "branches" || kind == commandsInUse
}

// NewProjectOptionsDataSource returns the scoped GitHub trigger options lookup.
func NewProjectOptionsDataSource() datasource.DataSource { return &projectOptions{} }

type projectOptions struct{ lookupClient }

var _ datasource.DataSourceWithConfigure = (*projectOptions)(nil)

type optionsData struct {
	projectInput
	Kind      types.String   `tfsdk:"kind"`
	Values    []types.String `tfsdk:"values"`
	Truncated types.Bool     `tfsdk:"truncated"`
	Complete  types.Bool     `tfsdk:"complete"`
	Status    types.String   `tfsdk:"status"`
	FetchedAt types.String   `tfsdk:"fetched_at"`
}

func (*projectOptions) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_project_github_options"
}

func (*projectOptions) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	attributes := projectAttributes()
	attributes["kind"] = schema.StringAttribute{Required: true, Description: optionsKindDescription, Validators: []validator.String{stringCheck{optionsKindDescription, validOptionsKind}}}
	attributes["values"] = schema.ListAttribute{Computed: true, ElementType: types.StringType, Description: "Authorized option values. Incomplete results can omit values. State can contain private repository labels or branch names."}
	attributes["truncated"] = schema.BoolAttribute{Computed: true, Description: "Whether the Hub capped the option list."}
	attributes["complete"] = schema.BoolAttribute{Computed: true, Description: "Whether the lookup returned options without truncation, error, or ambiguous cache provenance."}
	attributes["status"] = schema.StringAttribute{Computed: true, Description: "ok, truncated, unavailable, unknown_error, or unverified_cache."}
	attributes["fetched_at"] = schema.StringAttribute{Computed: true, Description: "RFC3339 timestamp from the Hub, including for a cache hit, or null if absent."}
	resp.Schema = schema.Schema{Description: "Reads GitHub trigger options for a verified project scope. The endpoint requires trigger.create. Repository options can come from the Hub cache.", Attributes: attributes}
}

type optionsSnapshot struct {
	Kind      string     `json:"kind"`
	Values    []string   `json:"values"`
	Truncated *bool      `json:"truncated"`
	FetchedAt *time.Time `json:"fetched_at"`
	Error     string     `json:"error"`
}

func (p projectScope) readOptions(ctx context.Context, client *hub.Client, kind string) (optionsSnapshot, string, error) {
	if !validOptionsKind(kind) {
		return optionsSnapshot{}, "", errors.New(optionsKindDescription)
	}
	repoOptions := kind != commandsInUse
	checkScope := func() error {
		if repoOptions {
			return p.confirmAccess(ctx, client)
		}
		_, err := p.confirm(ctx, client)
		return err
	}
	if err := checkScope(); err != nil {
		return optionsSnapshot{}, "", err
	}
	var updated time.Time
	if repoOptions {
		var err error
		updated, err = p.updatedAt(ctx, client)
		if err != nil {
			return optionsSnapshot{}, "", err
		}
	}
	req := hub.Request{
		Method: http.MethodGet, Segments: p.path("github", "options"), Query: url.Values{"kind": {kind}},
	}
	var result optionsSnapshot
	if err := request(ctx, client, req, &result, http.StatusOK); err != nil {
		return optionsSnapshot{}, "", err
	}
	if result.Kind != kind || result.Values == nil || result.Truncated == nil {
		return optionsSnapshot{}, "", errors.New("the Hub did not return a complete response for the requested GitHub options kind")
	}
	if err := checkScope(); err != nil {
		return optionsSnapshot{}, "", err
	}
	var updatedDuringRead bool
	if repoOptions {
		after, err := p.updatedAt(ctx, client)
		if err != nil {
			return optionsSnapshot{}, "", err
		}
		updatedDuringRead = !after.Equal(updated)
	}
	switch {
	case result.Error == "unavailable":
		return result, "unavailable", nil
	case result.Error != "":
		return result, "unknown_error", nil
	case result.FetchedAt == nil || result.FetchedAt.IsZero():
		return optionsSnapshot{}, "", errors.New("the Hub did not provide a valid GitHub options fetch time")
	// FetchedAt is the original fill's completion time, even on a cache hit.
	// The time comparison assumes synchronized Hub clocks. It cannot prove the
	// installation that produced an entry or exclude concurrent writes.
	case repoOptions && (updatedDuringRead || !result.FetchedAt.After(updated.Add(optionsFillTimeout))):
		return result, "unverified_cache", nil
	case *result.Truncated:
		return result, "truncated", nil
	default:
		return result, "ok", nil
	}
}

func (l *projectOptions) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var data optionsData
	resp.Diagnostics.Append(req.Config.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}
	scope, err := data.projectInput.scope()
	if err != nil {
		resp.Diagnostics.AddError("Invalid project GitHub scope", err.Error())
		return
	}
	result, status, err := scope.readOptions(ctx, l.client, data.Kind.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Cannot read project GitHub options", err.Error())
		return
	}
	data.Values = make([]types.String, 0)
	if status == "ok" || status == "truncated" {
		for _, value := range result.Values {
			data.Values = append(data.Values, types.StringValue(value))
		}
	}
	data.Truncated = types.BoolValue(*result.Truncated)
	data.Complete = types.BoolValue(status == "ok")
	data.Status = types.StringValue(status)
	if result.FetchedAt != nil && !result.FetchedAt.IsZero() {
		data.FetchedAt = timestampValue(*result.FetchedAt)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

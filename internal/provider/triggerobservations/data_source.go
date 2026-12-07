// Package triggerobservations exposes Hub trigger metadata and explicit diagnostics.
package triggerobservations

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Mumme-IT/scion-terraform-provider/internal/hub"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type dataSource[M any] struct {
	client *hub.Client
	name   string
	schema schema.Schema
	read   func(context.Context, *hub.Client, *M) error
}

var _ datasource.DataSourceWithConfigure = (*dataSource[struct{}])(nil)

func (d *dataSource[M]) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_trigger" + d.name
}

func (d *dataSource[M]) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = d.schema
}

func (d *dataSource[M]) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	client, ok := req.ProviderData.(*hub.Client)
	if !ok || client == nil {
		resp.Diagnostics.AddError("Unexpected Scion provider configuration", "Trigger observations require a configured Hub client.")
		return
	}
	d.client = client
}

func (d *dataSource[M]) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var state M
	resp.Diagnostics.Append(req.Config.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if d.client == nil {
		resp.Diagnostics.AddError("Hub client not configured", "Configure the Scion provider before reading trigger metadata.")
		return
	}
	if err := d.read(ctx, d.client, &state); err != nil {
		resp.Diagnostics.AddError("Cannot read Hub trigger metadata", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func request(ctx context.Context, client *hub.Client, req hub.Request, result any) error {
	resp, err := client.Do(ctx, req, result)
	if resp.StatusCode >= 200 && resp.StatusCode < 300 && resp.StatusCode != http.StatusOK {
		detail := fmt.Sprintf("The Hub returned HTTP %d; expected HTTP 200.", resp.StatusCode)
		if resp.RequestID != "" {
			detail += " Request ID: " + resp.RequestID + "."
		}
		err = errors.New(detail)
	}
	if err != nil {
		// All route segments are fixed names or validated UUIDs. Queries may contain user values.
		return fmt.Errorf("%s /api/v1/%s: %w", req.Method, strings.Join(req.Segments, "/"), err)
	}
	return nil
}

func get(ctx context.Context, client *hub.Client, route []string, query url.Values, result any) error {
	return request(ctx, client, hub.Request{Method: http.MethodGet, Segments: route, Query: query}, result)
}

var uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

func validateID(id, attribute string) error {
	if !uuidPattern.MatchString(id) {
		return fmt.Errorf("Specify a UUID for %s.", attribute)
	}
	return nil
}

func optionalText(value *string) string {
	if value == nil {
		return ""
	}
	return strings.TrimSpace(*value)
}

func filterQuery(filters map[string]*string) url.Values {
	query := make(url.Values)
	for name, value := range filters {
		if value := optionalText(value); value != "" {
			query.Set(name, value)
		}
	}
	return query
}

func sinceFilter(query url.Values) (time.Time, error) {
	if since := query.Get("since"); since != "" {
		parsed, err := time.Parse(time.RFC3339Nano, since)
		if err != nil {
			return time.Time{}, errors.New("Specify an RFC3339 timestamp for since.")
		}
		return parsed, nil
	}
	return time.Time{}, nil
}

func matches(filter, actual string) bool {
	return filter == "" || filter == actual
}

func sameID(a, b string) bool {
	return strings.EqualFold(a, b)
}

type projectInput struct {
	ProjectID string `tfsdk:"project_id"`
}

func (p projectInput) route(segments ...string) ([]string, error) {
	if err := validateID(p.ProjectID, "project_id"); err != nil {
		return nil, err
	}
	return append([]string{"projects", strings.ToLower(p.ProjectID)}, segments...), nil
}

type pageState struct {
	PageSize   *int64  `tfsdk:"page_size"`
	Scope      *string `tfsdk:"scope"`
	TotalCount *int64  `tfsdk:"total_count"`
}

type pageInfo struct {
	Scope      *string `json:"scope"`
	NextCursor string  `json:"nextCursor"`
	TotalCount *int64  `json:"totalCount"`
}

type pageFetcher[T any] func(context.Context, *hub.Client, []string, url.Values) (pageInfo, []T, error)

// collect retains the same project and filters for every cursor. If the Hub
// changes visibility or the collection no longer agrees with its count, fail
// the whole read instead of returning partial state.
func collect[T any](ctx context.Context, client *hub.Client, route []string, query url.Values, state *pageState,
	fetch pageFetcher[T], rowID func(T) (string, error),
) ([]T, error) {
	if state.PageSize != nil {
		if *state.PageSize < 1 {
			return nil, errors.New("Specify a positive page_size.")
		}
		query.Set("limit", strconv.FormatInt(*state.PageSize, 10))
	}
	rows := make([]T, 0)
	cursors := make(map[string]bool)
	ids := make(map[string]bool)
	var first pageInfo
	for {
		info, page, err := fetch(ctx, client, route, query)
		if err != nil {
			return nil, err
		}
		if page == nil || info.TotalCount == nil || *info.TotalCount < 0 ||
			(info.Scope != nil && *info.Scope != "caller") {
			return nil, errors.New("The Hub returned incomplete pagination metadata.")
		}
		if first.TotalCount == nil {
			first = info
		} else if optionalText(info.Scope) != optionalText(first.Scope) || *info.TotalCount != *first.TotalCount {
			return nil, errors.New("Hub visibility or result count changed during pagination.")
		}
		for _, row := range page {
			id, err := rowID(row)
			if err != nil {
				return nil, err
			}
			id = strings.ToLower(id)
			if ids[id] {
				return nil, errors.New("The Hub returned a duplicate row during pagination.")
			}
			ids[id] = true
		}
		rows = append(rows, page...)
		count := int64(len(rows))
		if info.NextCursor == "" {
			if count != *info.TotalCount {
				return nil, errors.New("The Hub returned an incomplete result set.")
			}
			state.Scope, state.TotalCount = first.Scope, first.TotalCount
			return rows, nil
		}
		if cursors[info.NextCursor] || len(page) == 0 || count >= *info.TotalCount {
			return nil, errors.New("The Hub returned a repeated cursor or an inconsistent page.")
		}
		cursors[info.NextCursor] = true
		query.Set("cursor", info.NextCursor)
	}
}

func projectAttributes() map[string]schema.Attribute {
	return map[string]schema.Attribute{"project_id": schema.StringAttribute{Required: true, Description: "Hub project UUID."}}
}

func pagedAttributes() map[string]schema.Attribute {
	attrs := projectAttributes()
	attrs["page_size"] = schema.Int64Attribute{Optional: true, Description: "Requested page size. All pages are read."}
	attrs["scope"] = schema.StringAttribute{Computed: true, Description: "Hub visibility marker. Null when the Hub omits it."}
	attrs["total_count"] = schema.Int64Attribute{Computed: true, Description: "Number of matching rows visible to the caller."}
	return attrs
}

func stringsAttr(names ...string) map[string]schema.Attribute {
	attrs := make(map[string]schema.Attribute, len(names))
	for _, name := range names {
		attrs[name] = schema.StringAttribute{Computed: true}
	}
	return attrs
}

func addInts(attrs map[string]schema.Attribute, names ...string) {
	for _, name := range names {
		attrs[name] = schema.Int64Attribute{Computed: true}
	}
}

func listOfObjects(attrs map[string]schema.Attribute) schema.ListNestedAttribute {
	return schema.ListNestedAttribute{Computed: true, NestedObject: schema.NestedAttributeObject{Attributes: attrs}}
}

func listOfStrings() schema.ListAttribute {
	return schema.ListAttribute{Computed: true, ElementType: types.StringType}
}

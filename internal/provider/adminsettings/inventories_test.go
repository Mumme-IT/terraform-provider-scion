package adminsettings

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const inventoryTimestamp = "2026-04-03T02:01:00.123Z"

type inventoryFixture struct {
	newSource              func() datasource.DataSource
	suffix, route, listKey string
}

var inviteInventory = inventoryFixture{
	NewInvitesDataSource, "invites", "/api/v1/admin/invites", "items",
}

var workloadInventory = inventoryFixture{
	NewFederatedWorkloadsDataSource, "federated_workloads", "/api/v1/admin/federated-workloads", "workloads",
}

func inventoryUUID(i int) string { return fmt.Sprintf("72e9b71d-c2b6-44c9-b5e9-%012x", i) }

func (f inventoryFixture) rows(first, last int) []map[string]any {
	rows := make([]map[string]any, 0)
	for i := first; i <= last; i++ {
		row := map[string]any{"id": inventoryUUID(i)}
		if f.suffix == "invites" {
			row["expiresAt"] = "2026-04-03T04:01:00.123+02:00"
			row["maxUses"], row["useCount"], row["revoked"] = i-1, i-1, i%2 == 0
		} else {
			row["createdAt"], row["status"] = inventoryTimestamp, "active"
			if i != 51 {
				row["class"] = "service"
			}
		}
		// Treat all these fields as opaque, even if a future Hub adds them to
		// a collection response or changes their JSON type.
		for _, field := range []string{"code", "codeHash", "codePrefix", "token", "inviteUrl",
			"email", "createdBy", "note", "issuanceId", "issuer", "subject", "jwks", "displayName", "clientSecret"} {
			row[field] = map[string]string{"value": "https://local.invalid/" + marker}
		}
		rows = append(rows, row)
	}
	return rows
}

func (f inventoryFixture) cursor(i int) string {
	if f.suffix == "invites" {
		return inventoryUUID(i)
	}
	return base64.URLEncoding.EncodeToString([]byte(inventoryTimestamp + "," + inventoryUUID(i)))
}

func (f inventoryFixture) page(t *testing.T, rows []map[string]any, count int, cursor string) string {
	t.Helper()
	page := map[string]any{f.listKey: rows, "totalCount": count}
	if cursor != "" {
		page["nextCursor"] = cursor
	}
	body, err := json.Marshal(page)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func (f inventoryFixture) read(t *testing.T, steps ...step) datasource.ReadResponse {
	t.Helper()
	client := contractClient(t, steps...)
	d := f.newSource()
	var metadata datasource.MetadataResponse
	d.Metadata(t.Context(), datasource.MetadataRequest{ProviderTypeName: "scion"}, &metadata)
	if metadata.TypeName != "scion_"+f.suffix {
		t.Fatalf("unexpected type %q", metadata.TypeName)
	}
	var configured datasource.ConfigureResponse
	d.(datasource.DataSourceWithConfigure).Configure(t.Context(), datasource.ConfigureRequest{ProviderData: client}, &configured)
	noErrors(t, configured.Diagnostics)
	var schema datasource.SchemaResponse
	d.Schema(t.Context(), datasource.SchemaRequest{}, &schema)
	state := tfsdk.State{Schema: schema.Schema}
	state.RemoveResource(t.Context())
	resp := datasource.ReadResponse{State: state}
	d.Read(t.Context(), datasource.ReadRequest{Config: tfsdk.Config{Schema: state.Schema, Raw: state.Raw}}, &resp)
	if stateText := resp.State.Raw.String(); strings.Contains(stateText, marker) || strings.Contains(stateText, localToken) ||
		strings.Contains(stateText, client.Endpoint()) {
		t.Fatal("data source saved sensitive content")
	}
	return resp
}

func TestAdminInventoriesReadOnlyAndComplete(t *testing.T) {
	for _, f := range []inventoryFixture{inviteInventory, workloadInventory} {
		for _, count := range []int{0, 50, 51, 101} {
			t.Run(fmt.Sprintf("%s/%d", f.suffix, count), func(t *testing.T) {
				var requests []step
				switch count {
				case 51:
					firstCursor := f.cursor(50)
					requests = []step{get(f.route, f.page(t, f.rows(1, 50), count, firstCursor)),
						get(f.route+"?cursor="+url.QueryEscape(firstCursor), f.page(t, f.rows(51, 51), count, ""))}
				case 101:
					firstCursor, secondCursor := f.cursor(50), f.cursor(100)
					requests = []step{
						get(f.route, f.page(t, f.rows(1, 50), count, firstCursor)),
						get(f.route+"?cursor="+url.QueryEscape(firstCursor), f.page(t, f.rows(51, 100), count, secondCursor)),
						get(f.route+"?cursor="+url.QueryEscape(secondCursor), f.page(t, f.rows(101, 101), count, "")),
					}
				default:
					requests = []step{get(f.route, f.page(t, f.rows(1, count), count, ""))}
				}
				resp := f.read(t, requests...)
				noErrors(t, resp.Diagnostics)
				if f.suffix == "invites" {
					var got struct {
						Invites    map[string]inviteSummary `tfsdk:"invites"`
						TotalCount int                      `tfsdk:"total_count"`
					}
					noErrors(t, resp.State.Get(t.Context(), &got))
					want := make(map[string]inviteSummary)
					for i := 1; i <= count; i++ {
						want[inventoryUUID(i)] = inviteSummary{
							ExpiresAt: inventoryTimestamp, MaxUses: int64(i - 1), UseCount: int64(i - 1), Revoked: i%2 == 0,
						}
					}
					if got.TotalCount != count || !reflect.DeepEqual(got.Invites, want) {
						t.Fatal("unexpected invitation projection")
					}
				} else {
					var got struct {
						Workloads  map[string]workloadSummary `tfsdk:"workloads"`
						TotalCount int                        `tfsdk:"total_count"`
					}
					noErrors(t, resp.State.Get(t.Context(), &got))
					want := make(map[string]workloadSummary)
					for i := 1; i <= count; i++ {
						class := types.StringValue("service")
						if i == 51 {
							class = types.StringNull()
						}
						want[inventoryUUID(i)] = workloadSummary{Class: class, Status: "active"}
					}
					if got.TotalCount != count || !reflect.DeepEqual(got.Workloads, want) {
						t.Fatal("unexpected workload projection")
					}
				}
			})
		}
	}
}

func assertInventoryFailure(t *testing.T, resp datasource.ReadResponse, contains string) {
	t.Helper()
	cleanFailure(t, resp.Diagnostics, contains)
	if strings.Contains(fmt.Sprint(resp.Diagnostics), localToken) || !resp.State.Raw.IsNull() {
		t.Fatal("failed inventory read leaked credentials or saved partial state")
	}
}

func TestAdminInventoriesRejectPartialOrOutOfScopeResponses(t *testing.T) {
	for _, f := range []inventoryFixture{inviteInventory, workloadInventory} {
		t.Run(f.suffix, func(t *testing.T) {
			cursor := f.cursor(50)
			nextRoute := f.route + "?cursor=" + url.QueryEscape(cursor)
			first := get(f.route, f.page(t, f.rows(1, 50), 51, cursor))
			final := f.page(t, f.rows(51, 51), 51, "")
			withAPIError := func(route string, status int, code string) step {
				body := fmt.Sprintf(`{"error":{"code":%q,"message":%q,"details":{"value":%q}}}`, code, marker, marker)
				return step{method: http.MethodGet, target: route, status: status, response: body}
			}
			cases := []struct {
				name, detail string
				steps        []step
			}{
				{"missing authentication", "HTTP 401", []step{withAPIError(f.route, 401, "unauthorized")}},
				{"wrong scope or permission", "HTTP 403", []step{withAPIError(f.route, 403, "forbidden")}},
				{"route unavailable", "HTTP 404", []step{withAPIError(f.route, 404, "not_found")}},
				{"authorization lost mid-read", "HTTP 403", []step{first, withAPIError(nextRoute, 403, "forbidden")}},
				{"route unavailable mid-read", "HTTP 404", []step{first, withAPIError(nextRoute, 404, "not_found")}},
				{"cursor rejected by Hub", "invalid_cursor", []step{first, withAPIError(nextRoute, 400, "invalid_cursor")}},
				{"unexpected partial HTTP success", "HTTP 206", []step{{method: http.MethodGet, target: f.route, status: 206, response: final}}},
				{"wrong list envelope", "consistent inventory page", []step{get(f.route, `{"wrongScope":[],"totalCount":0}`)}},
				{"missing total", "consistent inventory page", []step{get(f.route, fmt.Sprintf(`{%q:[]}`, f.listKey))}},
				{"null list", "consistent inventory page", []step{get(f.route, f.page(t, nil, 0, ""))}},
				{"negative total", "consistent inventory page", []step{get(f.route, f.page(t, f.rows(1, 0), -1, ""))}},
				{"overfull page", "consistent inventory page", []step{get(f.route, f.page(t, f.rows(1, 51), 51, ""))}},
				{"page limit exceeded", "exceeds the supported page limit", []step{get(f.route, f.page(t, f.rows(1, 50), 50001, cursor))}},
				{"error on successful HTTP response", "consistent inventory page", []step{get(f.route, fmt.Sprintf(`{%q:[],"totalCount":0,"error":%q}`, f.listKey, marker))}},
				{"changed total", "consistent inventory page", []step{first, get(nextRoute, f.page(t, f.rows(51, 51), 50, ""))}},
				{"malformed second page", "invalid or unexpected JSON", []step{first, get(nextRoute, marker)}},
				{"duplicate ID across pages", "invalid or repeated UUID", []step{first, get(nextRoute, f.page(t, f.rows(50, 50), 51, ""))}},
				{"missing continuation", "inventory is incomplete", []step{get(f.route, f.page(t, f.rows(1, 50), 51, ""))}},
				{"empty final page", "inventory is incomplete", []step{first, get(nextRoute, f.page(t, f.rows(51, 50), 51, ""))}},
				{"unexpected cursor at exact boundary", "cursor does not advance", []step{get(f.route, f.page(t, f.rows(1, 50), 50, cursor))}},
				{"cursor for another row", "cursor does not advance", []step{get(f.route, f.page(t, f.rows(1, 50), 51, f.cursor(51)))}},
				{"secret substituted for cursor", "cursor does not advance", []step{get(f.route, f.page(t, f.rows(1, 50), 51, marker))}},
				{"repeated cursor", "cursor does not advance", []step{
					get(f.route, f.page(t, f.rows(1, 50), 101, cursor)),
					get(nextRoute, f.page(t, f.rows(51, 100), 101, cursor)),
				}},
			}
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					assertInventoryFailure(t, f.read(t, tc.steps...), tc.detail)
				})
			}
		})
	}
}

func TestAdminInventoriesRejectRedactedRequiredMetadata(t *testing.T) {
	cases := []struct {
		f             inventoryFixture
		field, detail string
		redactedValue any
	}{
		{inviteInventory, "id", "invalid or repeated UUID", marker},
		{inviteInventory, "expiresAt", "invalid or unexpected JSON", marker},
		{inviteInventory, "maxUses", "invitation metadata", nil},
		{inviteInventory, "useCount", "invitation metadata", -1},
		{inviteInventory, "revoked", "invitation metadata", nil},
		{workloadInventory, "id", "invalid or repeated UUID", marker},
		{workloadInventory, "createdAt", "workload creation timestamp", nil},
		{workloadInventory, "status", "known workload status", marker},
		{workloadInventory, "class", "known workload class", marker},
	}
	for _, tc := range cases {
		t.Run(tc.f.suffix+"/"+tc.field, func(t *testing.T) {
			cursor := tc.f.cursor(50)
			rows := tc.f.rows(51, 51)
			rows[0][tc.field] = tc.redactedValue
			resp := tc.f.read(t, get(tc.f.route, tc.f.page(t, tc.f.rows(1, 50), 51, cursor)),
				get(tc.f.route+"?cursor="+url.QueryEscape(cursor), tc.f.page(t, rows, 51, "")))
			assertInventoryFailure(t, resp, tc.detail)
		})
	}
}

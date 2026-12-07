package quota

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const (
	since = "2026-04-04T10:00:00Z"
	until = "2026-04-04T11:00:00Z"
)

func TestQuotaUsageAndTokenomicsAreSeparate(t *testing.T) {
	for _, withPricing := range []bool{false, true} {
		t.Run(fmt.Sprint(withPricing), func(t *testing.T) {
			client := fixture(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					t.Errorf("unexpected method %s", r.Method)
				}
				switch r.URL.Path {
				case "/api/v1/admin/usage/" + limitID:
					_, _ = fmt.Fprintf(w, `{"limitDefinition":{"id":%q,"name":"max_agents_per_broker"},"reservations":[{"scopeUnlisted":true}],"totalActive":0}`, limitID)
				case "/api/v1/projects/" + limitID + "/usage":
					if query := r.URL.Query(); len(query) != 2 || query.Get("since") != since || query.Get("until") != until {
						t.Errorf("unexpected ledger query %s", r.URL.RawQuery)
					}
					_, _ = fmt.Fprintf(w, `{"scope":{"kind":"project","id":%q},"window":{"since":%q,"until":"2026-04-04T11:59:59.999999Z","granularity":"hour"},
						"calls":4,"error_calls":0,"events":4,"null_token_events":2,"tokens":{"input":50,"output":null,"cache_read":0,"summable_tokens":50},
						"truncated":false,"measurement_status":"partial","unmeasured_agents":1,"stale_agents":0,"as_of":%q,"last_receipt_at":null`,
						limitID, since, until)
					if withPricing {
						_, _ = fmt.Fprint(w, `,"cost_usd_micros":null,"cost_priced_subtotal_usd_micros":18,"cost_unpriced_tokens":20,"cost_unpriced_events":1`)
					}
					_, _ = fmt.Fprint(w, `}`)
				default:
					t.Errorf("unexpected request %s", r.URL)
					w.WriteHeader(http.StatusInternalServerError)
				}
			})
			state, ds := readDataSource(t, client, NewQuotaUsageDataSource(), quotaUsageModel{LimitID: types.StringValue(limitID)})
			if ds.HasError() {
				t.Fatal(ds)
			}
			var count quotaUsageModel
			if ds := state.Get(t.Context(), &count); ds.HasError() || count.TotalActive.IsNull() || count.TotalActive.ValueInt64() != 0 {
				t.Fatalf("want reported zero, independent of rows: %+v; %v", count, ds)
			}
			state, ds = readDataSource(t, client, NewUsageDataSource(), usageModel{
				Scope: types.StringValue("project"), ScopeID: types.StringValue(limitID),
				Since: types.StringValue(since), Until: types.StringValue(until),
			})
			if ds.HasError() {
				t.Fatal(ds)
			}
			var usage usageModel
			if ds := state.Get(t.Context(), &usage); ds.HasError() {
				t.Fatal(ds)
			}
			if usage.Tokens == nil || usage.Tokens.Output != nil || usage.Tokens.CacheRead == nil || *usage.Tokens.CacheRead != 0 ||
				usage.LastReceiptAt != nil || usage.EffectiveUntil == nil || *usage.EffectiveUntil != "2026-04-04T11:59:59.999999Z" {
				t.Fatalf("ledger snapshot changed nulls, zeroes, or effective window: %+v", usage)
			}
			if withPricing {
				if usage.Cost == nil || usage.Cost.TotalUSDMicros != nil ||
					usage.Cost.PricedSubtotalUSDMicros == nil || *usage.Cost.PricedSubtotalUSDMicros != 18 {
					t.Fatalf("partial price must not appear as total: %+v", usage.Cost)
				}
			} else if usage.Cost != nil {
				t.Fatalf("omitted pricing became a cost object: %+v", usage.Cost)
			}
		})
	}
}

func TestGatedReadDistinguishesUnavailableAndDisabled(t *testing.T) {
	for _, test := range []struct {
		name        string
		status      int
		experiments string
		want        string
	}{
		{"disabled", 404, `{"experiments":{"tokenomics.usage_ledger":false}}`, "reports tokenomics.usage_ledger disabled"},
		{"enabled", 404, `{"experiments":{"tokenomics.usage_ledger":true}}`, "enabled, but the route or target could not be verified"},
		{"unknown", 404, `{"experiments":{"tokenomics.pricing":true}}`, "cannot distinguish"},
		{"probe forbidden", 404, "", "cannot distinguish"},
		{"forbidden", 403, "", "HTTP 403"},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := fixture(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /api/v1/usage":
					writeJSON(w, test.status, map[string]string{"code": "not_found", "message": "route not found"})
				case "GET /api/v1/experiments":
					if test.status != 404 {
						t.Error("attempted to probe experiments after a non-404")
					}
					if test.experiments == "" {
						w.WriteHeader(http.StatusForbidden)
						return
					}
					_, _ = fmt.Fprint(w, test.experiments)
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL)
					w.WriteHeader(http.StatusInternalServerError)
				}
			})
			_, ds := readDataSource(t, client, NewUsageDataSource(), usageModel{
				Scope: types.StringValue("global"), Since: types.StringValue(since), Until: types.StringValue(until),
			})
			requireDiagnostic(t, ds, test.want)
		})
	}
}

func TestPricingSnapshotsPreserveExactRates(t *testing.T) {
	client := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/admin/pricing/catalog":
			query := r.URL.Query()
			if query.Get("at") != since {
				t.Errorf("unexpected pricing time %s", query.Get("at"))
			}
			switch query.Get("model") {
			case "haiku":
				if query.Get("context_input_total") != "0" || query.Get("service_tier") != "default" {
					t.Errorf("unexpected pricing query %s", r.URL.RawQuery)
				}
				_, _ = fmt.Fprint(w, `{"pricing_revision":0,"resolution":{"status":"matched","canonical_model":"haiku-v4",
					"source":"catalog","snapshot_date":"2026-03-03","row":{"model_key":"haiku-v4","provider":"anthropic","service_tier":"default",
					"context_tier_threshold_tokens":0,"pricing_source":"litellm","priority":0,"input":"0.00000000123","output":"1",
					"cache_read":null,"cache_write_5m":"0","cache_write_1h":null}}}`)
			case "unknown":
				_, _ = fmt.Fprint(w, `{"pricing_revision":0,"resolution":{"status":"not_found"}}`)
			case "bad-config":
				_, _ = fmt.Fprint(w, `{"pricing_revision":0,"config_error":"operator details","resolution":{"status":"unpriced","reason":"config_invalid"}}`)
			default:
				t.Errorf("unknown fixture model %s", query.Get("model"))
				w.WriteHeader(http.StatusInternalServerError)
			}
		case "GET /api/v1/admin/pricing/overrides/" + limitID:
			w.Header().Set("ETag", `"`+revision+`"`)
			_, _ = fmt.Fprintf(w, `{"id":%q,"updated_at":%q,"effective_from":%q,"model_key":"haiku-v4","provider":"anthropic",
				"service_tier":"default","context_tier_threshold_tokens":0,"pricing_source":"operator_override","priority":123,
				"input_per_1m":"0.00000000123","output_per_1m":"1","cache_write_5m_per_1m":"0"}`, limitID, revision, revision)
		case "GET /api/v1/admin/pricing/aliases/" + bindingID:
			w.Header().Set("ETag", `"`+revision+`"`)
			_, _ = fmt.Fprintf(w, `{"id":%q,"updated_at":%q,"alias":"haiku","model_key":"haiku-v4"}`, bindingID, revision)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusInternalServerError)
		}
	})
	read := func(source datasource.DataSource, input, output any) {
		t.Helper()
		state, ds := readDataSource(t, client, source, input)
		if ds.HasError() {
			t.Fatal(ds)
		}
		if ds := state.Get(t.Context(), output); ds.HasError() {
			t.Fatal(ds)
		}
	}
	var matched, missing catalogModel
	read(NewPricingCatalogDataSource(), catalogModel{
		Model: types.StringValue("haiku"), At: types.StringValue(since),
		ServiceTier: types.StringValue("default"), ContextInputTotal: types.Int64Value(0),
	}, &matched)
	read(NewPricingCatalogDataSource(), catalogModel{Model: types.StringValue("unknown"), At: types.StringValue(since)}, &missing)
	if missing.Price != nil || missing.Status == nil || *missing.Status != "not_found" {
		t.Fatalf("no matching model must be a successful lookup without a price: %+v", missing)
	}
	var override pricingOverrideModel
	read(NewPricingOverrideDataSource(), pricingOverrideModel{ID: types.StringValue(limitID)}, &override)
	for _, price := range []*priceModel{matched.Price, override.Price} {
		if price == nil || price.Input == nil || *price.Input != "0.00000000123" ||
			price.CacheRead != nil || price.CacheWrite5m == nil || *price.CacheWrite5m != "0" {
			t.Fatalf("price lost decimal precision or absence: %+v", price)
		}
	}
	var alias pricingAliasModel
	read(NewPricingAliasDataSource(), pricingAliasModel{ID: types.StringValue(bindingID)}, &alias)
	if alias.Alias == nil || *alias.Alias != "haiku" {
		t.Fatalf("unexpected alias: %+v", alias)
	}
	_, ds := readDataSource(t, client, NewPricingCatalogDataSource(), catalogModel{Model: types.StringValue("bad-config"), At: types.StringValue(since)})
	requireDiagnostic(t, ds, "invalid or unavailable pricing configuration")
	for _, diagnostic := range ds {
		if strings.Contains(diagnostic.Detail(), "operator details") {
			t.Fatal("catalog leaked raw server error")
		}
	}
}

func TestMetricsSummaryAndBoundedLedger(t *testing.T) {
	client := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/agents/"+bindingID+"/metrics/summary" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = fmt.Fprintf(w, `{"agentId":%q,"totalSessions":2,"totalTokensInput":43,"totalTokensOutput":12,
			"totalTokensCached":11,"totalTokensReasoning":0,"totalToolCalls":3,"mostUsedTools":[{"name":"unneeded"}]}`, bindingID)
	})
	state, ds := readDataSource(t, client, NewMetricsSummaryDataSource(), metricsModel{
		Scope: types.StringValue("agent"), ScopeID: types.StringValue(bindingID),
	})
	if ds.HasError() {
		t.Fatal(ds)
	}
	var result metricsModel
	if ds := state.Get(t.Context(), &result); ds.HasError() ||
		result.TotalToolCalls == nil || *result.TotalToolCalls != 3 || result.ActiveAgents != nil {
		t.Fatalf("unexpected metrics: %+v; %v", result, ds)
	}
	_, ds = readDataSource(t, client, NewUsageDataSource(), usageModel{
		Scope: types.StringValue("global"), Since: types.StringValue("2026-01-01T00:00:00Z"), Until: types.StringValue(until),
	})
	requireDiagnostic(t, ds, "at most 31 days apart")
}

func requireDiagnostic(t *testing.T, ds diag.Diagnostics, text string) {
	t.Helper()
	for _, diagnostic := range ds.Errors() {
		if strings.Contains(diagnostic.Summary()+" "+diagnostic.Detail(), text) {
			return
		}
	}
	t.Fatalf("no diagnostic containing %q: %v", text, ds)
}

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestDashboardAccessAndPartialFailure(t *testing.T) {
	const upstreamKey = "private-test-bearer-key"
	var upstreamCalls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer "+upstreamKey {
			t.Errorf("unexpected upstream method or authorization: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusForbidden)
			return
		}
		var data string
		switch r.URL.Path {
		case "/api/health":
			data = `{"version":"v2","groups":[{"id":1,"enabled":true,"counts":{"available":2,"model_cooldown":1}}]}`
		case "/api/home":
			data = `{"concurrency":{"current":3,"limit":16},"access_keys":[{"masked_key":"private-detail"}]}`
		case "/api/access-keys/options":
			data = `[]`
		case "/api/modern/groups":
			data = `{"observed_at_ms":1763880840000,"items":[
				{"id":1,"name":"Codex","channel_id":"codex","channel_name":"Codex","connection_type":"subscription","enabled":true},
				{"id":2,"name":"Codex Paused","channel_id":"codex","channel_name":"Codex","connection_type":"subscription","enabled":false}
			]}`
		case "/api/modern/groups/1/credentials":
			data = `{"observed_at_ms":1763880840000,"pagination":{"page":1,"page_size":100,"total_items":4,"total_pages":1},"items":[
				{"credential_id":5,"name":" 中文测试号 ","auth_state":"ready","observation":{"state":"fresh","last_attempt_at_ms":123,"last_error_code":"private-detail","snapshot":{"reset_credits":[{"expires_at_ms":456}],"quota_windows":[{"label_key":"weekly"}]}},"configured_status":"active","effective_status":"available","weight":80,"account":{"email":"a@example.net","email_mask":"a***z@example.net"}},
				{"credential_id":6,"name":" ","configured_status":"active","effective_status":"available","weight":50,"account":{"email":"private-user@example.com","email_mask":"p***r@example.com"}},
				{"credential_id":7,"configured_status":"active","effective_status":"available","weight":25,"account":{"email":"private-detail"}},
				{"credential_id":8,"name":"停用账号","configured_status":"disabled","effective_status":"disabled","weight":10,"account":{"email":"disabled@example.com","email_mask":"d***d@example.com"}}
			]}`
		case "/api/modern/groups/2/credentials":
			data = `{"observed_at_ms":1763880840000,"pagination":{"page":1,"page_size":100,"total_items":1,"total_pages":1},"items":[
				{"credential_id":9,"name":"停用分组账号","configured_status":"active","effective_status":"disabled","weight":5,"account":{"email":"disabled-group@example.com","email_mask":"g***p@example.com"}}
			]}`
		case "/api/usage":
			from, _ := strconv.ParseInt(r.URL.Query().Get("from_ms"), 10, 64)
			to, _ := strconv.ParseInt(r.URL.Query().Get("to_ms"), 10, 64)
			if to-from == (30 * 24 * time.Hour).Milliseconds() {
				http.Error(w, "private-detail", http.StatusServiceUnavailable)
				return
			}
			data = fmt.Sprintf(`{"bucket_width_ms":3600000,"summary":{"request_count":15,"estimated_cost_nano_usd":"434"},"series":[{"bucket_start_ms":%d,"request_count":15}],
				"distributions":{"model":{"requests":{"items":[{"model":"model-a","request_count":10},{"model":"model-b","request_count":5}]}}}}`, from)
		case "/api/logs":
			q := r.URL.Query()
			if q.Get("status") != "success" || q.Get("usage_state") != "complete" || q.Get("limit") != "200" ||
				q.Get("output_tokens_min") != "1" || q.Get("duration_min_ms") != "1" {
				t.Errorf("unexpected model speed filters: %s", r.URL)
			}
			from, _ := strconv.ParseInt(q.Get("from_ms"), 10, 64)
			to, _ := strconv.ParseInt(q.Get("to_ms"), 10, 64)
			date := time.Date(2026, 11, 23, 6, 54, 0, 0, time.UTC)
			span := time.Duration(to-from) * time.Millisecond
			if to != date.UnixMilli() || (span != 6*time.Hour && span != 12*time.Hour && span != 24*time.Hour) {
				t.Errorf("unexpected model speed window: %s", r.URL)
			}
			if span == 6*time.Hour {
				http.Error(w, "private-detail", http.StatusServiceUnavailable)
				return
			}
			data = `{"items":[
				{"upstream_model":"model-a","client_model":"alias","masked_key":"private-detail","duration_ms":1000,"output_tokens":"50"},
				{"upstream_model":"model-a","duration_ms":2000,"output_tokens":"200"},
				{"upstream_model":"model-c","client_model":"alias","duration_ms":1000,"output_tokens":"10"},
				{"upstream_model":"model-c","client_model":"model-c","duration_ms":1000,"output_tokens":"10"},
				{"upstream_model":"model-c","client_model":"alias","duration_ms":1000,"output_tokens":"10"},
				{"upstream_model":"model-a","client_model":"invalid","duration_ms":0,"output_tokens":"100"},
				{"upstream_model":"model-b","duration_ms":1000,"output_tokens":"invalid"},
				{"upstream_model":"model-b","duration_ms":1000,"output_tokens":"0"}
			]}`
		default:
			t.Errorf("unexpected upstream URL: %s", r.URL)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		fmt.Fprintf(w, `{"code":0,"data":%s}`, data)
	}))
	defer upstream.Close()

	handler := newHandler(config{
		baseURL: upstream.URL, upstreamKey: upstreamKey, password: "viewer",
		sessionKey: strings.Repeat("k", 32), secureCookie: true,
	}, func() time.Time { return time.Date(2026, 11, 23, 6, 54, 0, 0, time.UTC) })
	request := func(method, path, password string, cookie *http.Cookie) *httptest.ResponseRecorder {
		t.Helper()
		values := url.Values{"password": {password}}
		r := httptest.NewRequest(method, path, strings.NewReader(values.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	if w := request(http.MethodGet, "/api/dashboard?range=24h", "", nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated dashboard: status %d", w.Code)
	}
	if w := request(http.MethodPost, "/login", "wrong", nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("incorrect password: status %d", w.Code)
	}
	if calls := upstreamCalls.Load(); calls != 0 {
		t.Fatalf("upstream called before login: %d", calls)
	}
	w := request(http.MethodPost, "/login", "viewer", nil)
	cookies := w.Result().Cookies()
	if w.Code != http.StatusSeeOther || len(cookies) != 1 || !cookies[0].HttpOnly || !cookies[0].Secure || cookies[0].SameSite != http.SameSiteStrictMode {
		t.Fatalf("login did not establish a secure session: status %d", w.Code)
	}
	cookie := cookies[0]
	page := request(http.MethodGet, "/", "", cookie)
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), `href="`+upstream.URL+`">主站</a>`) || strings.Contains(page.Body.String(), upstreamKey) {
		t.Fatal("dashboard should link to the configured upstream without exposing its key")
	}
	if w := request(http.MethodGet, "/api/dashboard?range=day", "", cookie); w.Code != http.StatusBadRequest {
		t.Fatalf("invalid range: status %d", w.Code)
	}
	if w := request(http.MethodPut, "/api/groups/1/credentials/5", "", cookie); w.Code != http.StatusNotFound && w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("dashboard must remain read-only, got status %d", w.Code)
	}
	for _, tc := range []struct {
		period, want string
		hours        int
	}{
		{"6h", `"request_count":15`, 6},
		{"12h", `"request_count":15`, 12},
		{"", `"range":"24h"`, 24},
		{"30d", "用量统计暂时无法更新", 0},
	} {
		w := request(http.MethodGet, "/api/dashboard?range="+tc.period, "", cookie)
		body := w.Body.String()
		if w.Code != http.StatusOK {
			t.Fatalf("range %s: status %d", tc.period, w.Code)
		}
		for _, want := range []string{tc.want, `"current":3`, `"credential_id":5`, `"available":2`, `"model_cooldown":1`, `"updated_at_ms":`} {
			if !strings.Contains(body, want) {
				t.Errorf("range %s response missing %q", tc.period, want)
			}
		}
		for _, private := range []string{"auth_state", "last_attempt_at_ms", "last_error_code", "expires_at_ms", "label_key", "private-detail", upstreamKey, "中文测试号", "private-user@example.com", "a***z@example.net", "a@example.net", "disabled@example.com", "disabled-group@example.com", "停用账号", "停用分组账号"} {
			if strings.Contains(body, private) {
				t.Errorf("range %s exposed data outside the dashboard projection (%q)", tc.period, private)
			}
		}
		if tc.period == "" {
			var result struct {
				Policy *resetCreditPolicyStatus `json:"reset_credit_policy"`
				Quota  section[struct {
					Items []struct {
						Credential subscriptionCredential `json:"credential"`
					} `json:"items"`
				}] `json:"quota"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if result.Policy == nil || result.Policy.Writable || result.Policy.resetCreditPolicy != defaultResetCreditPolicy() {
				t.Fatalf("dashboard reset credit policy = %+v", result.Policy)
			}
			if result.Quota.Data == nil || len(result.Quota.Data.Items) != 3 {
				t.Fatalf("dashboard should contain three active quota items, got %v", result.Quota.Data)
			}
			wantByID := map[int64]struct {
				name   string
				weight int
			}{
				5: {name: "中***号", weight: 80},
				6: {name: "p***r@example.com", weight: 50},
				7: {name: "", weight: 25},
			}
			for _, item := range result.Quota.Data.Items {
				credential := item.Credential
				want, ok := wantByID[credential.ID]
				if !ok {
					t.Fatalf("unexpected credential %d in dashboard quota", credential.ID)
				}
				if credential.DisplayName != want.name {
					t.Errorf("credential %d: display name %q != %q", credential.ID, credential.DisplayName, want.name)
				}
				if credential.Weight == nil || *credential.Weight != want.weight {
					t.Errorf("credential %d: weight = %v, want %d", credential.ID, credential.Weight, want.weight)
				}
				delete(wantByID, credential.ID)
			}
			if len(wantByID) != 0 {
				t.Errorf("missing credentials in dashboard quota: %+v", wantByID)
			}
		}
		if tc.hours > 0 {
			var result dashboardResponse
			if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			data := result.Usage.Data
			if data == nil || len(data.Series) == 0 || data.Series[0].Requests != 15 || data.Series[0].Start != data.From {
				t.Fatalf("range %q lost the requests from the clipped first bucket", tc.period)
			}
			if span := time.Duration(data.To-data.From) * time.Millisecond; span != time.Duration(tc.hours)*time.Hour {
				t.Errorf("range %q spans %s, want %d hours", tc.period, span, tc.hours)
			}
			models := data.Rankings.Models
			if len(models) != 2 || models[0].Model != "model-a" || models[1].Model != "model-b" {
				t.Fatalf("range %q lost model rankings: %+v", tc.period, models)
			}
			if tc.hours == 6 {
				if data.ModelRoutes != nil {
					t.Errorf("expected unavailable routes, got %+v", data.ModelRoutes)
				}
				if models[0].OutputTokensPerSecond != nil || models[0].SpeedSamples != 0 {
					t.Errorf("range %q produced speed when logs were unavailable: %+v", tc.period, models[0])
				}
			} else {
				want := []modelRoute{{"alias", "model-a", 1}, {"alias", "model-c", 2}, {"model-c", "model-c", 1}}
				if !slices.Equal(data.ModelRoutes, want) {
					t.Errorf("range %q routes: %+v, want %+v", tc.period, data.ModelRoutes, want)
				}
				if speed := models[0].OutputTokensPerSecond; speed == nil || *speed != 75 || models[0].SpeedSamples != 2 {
					t.Errorf("range %q expected 75 tokens/s from two samples: %+v", tc.period, models[0])
				}
			}
			if models[1].OutputTokensPerSecond != nil || models[1].SpeedSamples != 0 {
				t.Errorf("range %q produced speed for a model without valid samples: %+v", tc.period, models[1])
			}
		}
	}
}

func TestRelativeCostRatio(t *testing.T) {
	prices, err := subscriptionPrices("")
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]float64{
		"Plus": 20, "Pro 5x": 100, "pro100": 100, "PRO-5X": 100,
		"Pro": 200, "pro 20x": 200, "Pro200": 200,
	} {
		if got := prices[planKey(name)]; got != want {
			t.Errorf("%s costs %v, want %v", name, got, want)
		}
	}
	prices, err = subscriptionPrices(`{"pro-100":90,"Team":30}`)
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{`null`, `{"Plus":-5}`, `{"Pro":100,"Pro200":200}`, `{"Team":"30"}`} {
		if _, err := subscriptionPrices(raw); err == nil {
			t.Errorf("accepted invalid prices %s", raw)
		}
	}
	account := func(name string, windows ...quotaWindow) subscription {
		var obs observation
		if err := json.Unmarshal([]byte(`{"snapshot":{"plan_summary":{}}}`), &obs); err != nil {
			t.Fatal(err)
		}
		obs.Snapshot.Plan.Name = name
		obs.Snapshot.Windows = windows
		return subscription{Credential: subscriptionCredential{Observation: &obs}}
	}
	weekly := quotaWindow{Unit: "percent", Seconds: weekSeconds, EstimateUSD: roundedUSD(100)}
	partial := weekly
	partial.Incomplete = true
	short := weekly
	short.Seconds = 18000
	items := []subscription{{}, account("Unknown", weekly), account("Plus", short), account("Pro")}
	if got := relativeCostRatio(items, prices); got != 0 {
		t.Errorf("no usable accounts: got %v", got)
	}
	items = append(items, account("Pro 5x", partial), account("Team", weekly, weekly), account("Pro", weekly))
	if got, want := relativeCostRatio(items, prices), (90.+30+200)*12/(300*52); got != want {
		t.Errorf("ratio = %v, want %v", got, want)
	}
}

func TestFillBucketsClipsAndAlignsUnorderedSamples(t *testing.T) {
	report := usageReport{BucketWidth: 10}
	for _, start := range []int64{30, 0, 11, 40, 15} {
		report.Series = append(report.Series, usageReportBucket{
			usageBucket: usageBucket{Start: start, Requests: start},
		})
	}
	got := report.fillBuckets(usageSpan{from: 12, to: 36})
	want := []usageBucket{
		{Start: 12, End: 20, Requests: 15},
		{Start: 20, End: 30},
		{Start: 30, End: 36, Requests: 30},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d buckets, want %d", len(got), len(want))
	}
	for i, bucket := range want {
		if got[i].usageBucket != bucket {
			t.Errorf("bucket %d: got %+v, want %+v", i, got[i].usageBucket, bucket)
		}
	}
}

func TestDashboardQuotaAndAccessKeyWindow(t *testing.T) {
	// Monday 14:54 in Shanghai, 5 hours 54 minutes into a weekly window.
	now := time.Date(2026, 11, 23, 6, 54, 0, 0, time.UTC)
	start := now.Add(-5*time.Hour - 54*time.Minute)
	reset := start.Add(7 * 24 * time.Hour)
	yesterday := time.Date(2026, 11, 21, 16, 0, 0, 0, time.UTC)
	today := yesterday.Add(24 * time.Hour)
	var firstCredentialCalls, secondCredentialCalls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var data string
		switch r.URL.Path {
		case "/api/health":
			data = `{"groups":[{"id":1},{"id":2}]}`
		case "/api/home":
			data = `{"concurrency":{"current":3}}`
		case "/api/access-keys/options":
			data = `[{"id":3,"name":"Idle","status":"disabled"},{"id":2,"name":"Active"}]`
		case "/api/modern/groups":
			data = `{"observed_at_ms":` + strconv.FormatInt(now.UnixMilli(), 10) + `,"items":[
				{"id":1,"name":"Codex 1","channel_id":"codex","channel_name":"Codex","connection_type":"subscription","enabled":true},
				{"id":2,"name":"Codex 2","channel_id":"codex","channel_name":"Codex","connection_type":"subscription","enabled":true}
			]}`
		case "/api/modern/groups/1/credentials":
			data = fmt.Sprintf(`{"observed_at_ms":%d,"pagination":{"page":1,"page_size":100,"total_items":1,"total_pages":1},"items":[{"credential_id":5,"configured_status":"active","effective_status":"available","weight":40,"account":{"email":"shared@example.com"},"observation":{"observed_at_ms":%d,"snapshot":{"quota_windows":[{"unit":"percent","utilization":0.05,"window_seconds":604800,"reset_at_ms":%d}]}}}]}`, now.UnixMilli(), now.UnixMilli(), reset.UnixMilli())
		case "/api/modern/groups/2/credentials":
			data = fmt.Sprintf(`{"observed_at_ms":%d,"pagination":{"page":1,"page_size":100,"total_items":1,"total_pages":1},"items":[{"credential_id":6,"configured_status":"active","effective_status":"available","weight":80,"account":{"email":"shared@example.com"},"observation":{"observed_at_ms":%d,"snapshot":{"quota_windows":[{"unit":"percent","utilization":0.05,"window_seconds":604800,"reset_at_ms":%d}]}}}]}`, now.UnixMilli(), now.UnixMilli()-1000, reset.UnixMilli())
		case "/api/usage":
			q := r.URL.Query()
			wantFrom, wantTo := yesterday, today
			switch q.Get("credential_id") {
			case "5":
				firstCredentialCalls.Add(1)
				data = `{"summary":{"request_count":1,"estimated_cost_nano_usd":"23000000000"}}`
			case "6":
				secondCredentialCalls.Add(1)
				data = `{"summary":{"request_count":2,"estimated_cost_nano_usd":"25010000000","pricing_partial_count":1}}`
			default:
				data = `{"summary":{"estimated_cost_nano_usd":"0"}}`
				switch q.Get("access_key_id") {
				case "2":
					data = fmt.Sprintf(`{
						"bucket_width_ms":3600000,
						"summary":{"request_count":4,"total_tokens":2000,"uncached_input_tokens":50,"cache_read_tokens":60,
							"cache_write_5m_tokens":5,"cache_write_1h_tokens":3,"cache_write_unknown_tokens":2,
							"estimated_cost_nano_usd":"2400000000","unpriced_request_count":1},
						"series":[
							{"bucket_start_ms":%d,"request_count":3,"total_tokens":2000,"estimated_cost_nano_usd":"2400000000",
								"pricing_partial_count":1,"uncached_input_tokens":25,"cache_read_tokens":60,
								"cache_write_5m_tokens":5,"cache_write_1h_tokens":3,"cache_write_unknown_tokens":2},
							{"bucket_start_ms":%d,"request_count":1,"total_tokens":0,"estimated_cost_nano_usd":"0",
								"unpriced_request_count":1,"usage_missing_count":1,"uncached_input_tokens":25}
						]
					}`, yesterday.UnixMilli(), yesterday.Add(2*time.Hour).UnixMilli())
				case "4":
					data = fmt.Sprintf(`{"bucket_width_ms":3600000,"summary":{"request_count":1,"cache_read_tokens":100,"estimated_cost_nano_usd":"1000000000"},"series":[{"bucket_start_ms":%d,"request_count":1,"total_tokens":100,"cache_read_tokens":100,"estimated_cost_nano_usd":"1000000000"}]}`, yesterday.Add(time.Hour).UnixMilli())
				case "":
					data = `{"summary":{"estimated_cost_nano_usd":"0"},"distributions":{"access_key":{"requests":{"items":[{"access_key_id":4}]}}}}`
				}
			}
			if q.Has("credential_id") {
				wantFrom, wantTo = start, now
			}
			if q.Get("from_ms") != strconv.FormatInt(wantFrom.UnixMilli(), 10) || q.Get("to_ms") != strconv.FormatInt(wantTo.UnixMilli(), 10) {
				t.Errorf("unexpected usage window: %s", r.URL)
			}
		default:
			http.NotFound(w, r)
			return
		}
		fmt.Fprintf(w, `{"code":0,"data":%s}`, data)
	}))
	defer upstream.Close()

	handler := newHandler(config{baseURL: upstream.URL, upstreamKey: "test", password: "viewer", sessionKey: strings.Repeat("k", 32)}, func() time.Time { return now })
	login := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader("password=viewer"))
	login.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, login)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("login failed: %d", w.Code)
	}
	r := httptest.NewRequest(http.MethodGet, "/api/dashboard?range=yesterday", nil)
	r.AddCookie(w.Result().Cookies()[0])
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("dashboard yesterday: status %d", w.Code)
	}
	for _, want := range []string{`"used_amount_usd":48.01`, `"estimated_limit_usd":960.2`, `"safe_level_percent":11.8`, `"safe_amount_usd":65.29`, `"range":"yesterday"`} {
		if !strings.Contains(w.Body.String(), want) {
			t.Errorf("dashboard missing %s", want)
		}
	}
	if calls := firstCredentialCalls.Load(); calls != 1 || secondCredentialCalls.Load() != 1 {
		t.Errorf("expected each credential once, got %d and %d", calls, secondCredentialCalls.Load())
	}
	var response struct {
		Quota      section[quotaData] `json:"quota"`
		AccessKeys struct {
			Data struct {
				Items []map[string]any `json:"items"`
			} `json:"data"`
		} `json:"access_keys"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Quota.Data == nil || !response.Quota.Data.Items[0].Credential.Observation.Snapshot.Windows[0].Incomplete {
		t.Error("partially priced quota should be marked incomplete")
	}
	qItem := response.Quota.Data.Items[0]
	if qItem.GroupCount != 2 || qItem.AvailableGroupCount != 2 ||
		qItem.Credential.WeightMin == nil || *qItem.Credential.WeightMin != 40 ||
		qItem.Credential.WeightMax == nil || *qItem.Credential.WeightMax != 80 {
		t.Errorf("unexpected cross-group quota weight summary: item=%+v cred=%+v", qItem, qItem.Credential)
	}
	items := response.AccessKeys.Data.Items
	if len(items) != 3 || items[0]["name"] != "Active" || items[1]["id"] != float64(4) || items[1]["deleted"] != true || items[2]["name"] != "Idle" {
		t.Fatalf("unexpected AccessKey rows: %v", items)
	}
	for field, want := range map[string]any{
		"request_count": float64(4), "total_tokens": float64(2000), "estimated_cost_nano_usd": "2400000000",
		"cache_hit_rate": 0.5, "cost_per_million_tokens_usd": float64(1200),
		"cost_per_thousand_requests_usd": float64(600), "tokens_per_request": float64(500), "pricing_incomplete": true,
	} {
		if items[0][field] != want {
			t.Errorf("AccessKey %s: got %v, want %v", field, items[0][field], want)
		}
		if strings.Contains(field, "_per_") || field == "cache_hit_rate" {
			if items[2][field] != nil {
				t.Errorf("idle AccessKey %s should be unavailable", field)
			}
		}
	}

	for _, tc := range []struct {
		index int
		rates []any
	}{
		{0, []any{60.0 / 95.0, nil, float64(0)}},
		{1, []any{nil, float64(1), nil}},
	} {
		points, ok := items[tc.index]["series"].([]any)
		if !ok || len(points) != 24 {
			t.Fatalf("AccessKey %v has no aligned usage series", items[tc.index]["id"])
		}
		for hour, want := range tc.rates {
			point := points[hour].(map[string]any)
			start := yesterday.Add(time.Duration(hour) * time.Hour)
			rate, exists := point["cache_hit_rate"]
			if !exists || rate != want || point["bucket_start_ms"] != float64(start.UnixMilli()) ||
				point["bucket_end_ms"] != float64(start.Add(time.Hour).UnixMilli()) {
				t.Errorf("AccessKey %v hour %d: got %v, want rate %v", items[tc.index]["id"], hour, point, want)
			}
		}
	}
	points := items[0]["series"].([]any)
	for hour, want := range []map[string]any{
		{"request_count": float64(3), "total_tokens": float64(2000), "estimated_cost_nano_usd": "2400000000", "pricing_incomplete": true},
		{"request_count": float64(0), "total_tokens": float64(0), "estimated_cost_nano_usd": "0"},
		{"request_count": float64(1), "total_tokens": nil, "estimated_cost_nano_usd": nil, "pricing_incomplete": true},
	} {
		point := points[hour].(map[string]any)
		for field, value := range want {
			if point[field] != value {
				t.Errorf("AccessKey hour %d %s: got %v, want %v", hour, field, point[field], value)
			}
		}
	}
	if _, exists := items[2]["series"]; exists {
		t.Error("idle AccessKey should have no series")
	}
}

func TestDashboardWeightAdjustStatusAndAllAccounts(t *testing.T) {
	now := time.Date(2026, 11, 23, 6, 54, 0, 0, time.UTC)
	start := now.Add(-5*time.Hour - 54*time.Minute)
	reset := start.Add(7 * 24 * time.Hour)

	var failPut atomic.Bool
	failPut.Store(true)
	var weights [6]atomic.Int64
	for i := 1; i <= 5; i++ {
		weights[i].Store(50)
	}

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/health":
			fmt.Fprint(w, `{"code":0,"data":{"version":"v2","groups":[{"id":1,"name":"Codex","enabled":true}]}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/home":
			fmt.Fprint(w, `{"code":0,"data":{"concurrency":{"current":1,"limit":10}}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/access-keys/options":
			fmt.Fprint(w, `{"code":0,"data":[]}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/modern/groups":
			fmt.Fprintf(w, `{"code":0,"data":{"observed_at_ms":%d,"items":[{"id":1,"name":"Codex","channel_id":"codex","channel_name":"Codex","connection_type":"subscription","enabled":true}]}}`, now.UnixMilli())
		case r.Method == http.MethodGet && r.URL.Path == "/api/modern/groups/1/credentials":
			var items []string
			for i := 1; i <= 5; i++ {
				items = append(items, fmt.Sprintf(
					`{"credential_id":%d,"name":"账号%d","configured_status":"active","effective_status":"available","weight":%d,"account":{"email":"user%d@example.com","email_mask":"u***%d@example.com"},"observation":{"state":"fresh","observed_at_ms":%d,"snapshot":{"quota_windows":[{"id":"7d","unit":"percent","scope":"account","utilization":0.05,"window_seconds":604800,"reset_at_ms":%d}]}}}`,
					i, i, weights[i].Load(), i, i, now.UnixMilli(), reset.UnixMilli(),
				))
			}
			fmt.Fprintf(w, `{"code":0,"data":{"observed_at_ms":%d,"pagination":{"page":1,"page_size":100,"total_items":5,"total_pages":1},"items":[%s]}}`, now.UnixMilli(), strings.Join(items, ","))
		case r.Method == http.MethodGet && r.URL.Path == "/api/usage":
			cred := r.URL.Query().Get("credential_id")
			cost := "0"
			if cred != "" {
				id, _ := strconv.Atoi(cred)
				cost = strconv.FormatInt(int64(id)*10000000000, 10)
			}
			fmt.Fprintf(w, `{"code":0,"data":{"summary":{"request_count":1,"estimated_cost_nano_usd":%q}}}`, cost)
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/api/groups/1/credentials/"):
			idStr := strings.TrimPrefix(r.URL.Path, "/api/groups/1/credentials/")
			id, _ := strconv.Atoi(idStr)
			if id == 1 && failPut.Load() {
				http.Error(w, "raw-secret user1@example.com", http.StatusBadGateway)
				return
			}
			var body struct {
				WeightManual int64 `json:"weight_manual"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			weights[id].Store(body.WeightManual)
			fmt.Fprintf(w, `{"code":0,"data":{"credential_id":%d}}`, id)
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	a := newApp(config{
		baseURL:            upstream.URL,
		upstreamKey:        "raw-secret",
		password:           "viewer",
		sessionKey:         strings.Repeat("k", 32),
		autoWeightEnabled:  true,
		autoWeightInterval: 30 * time.Minute,
	}, func() time.Time { return now })
	handler := a.handler()

	_ = a.adjuster.RunOnce(context.Background())

	login := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader("password=viewer"))
	login.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	lw := httptest.NewRecorder()
	handler.ServeHTTP(lw, login)
	cookie := lw.Result().Cookies()[0]

	req := httptest.NewRequest(http.MethodGet, "/api/dashboard?range=24h", nil)
	req.AddCookie(cookie)
	rw := httptest.NewRecorder()
	handler.ServeHTTP(rw, req)
	if rw.Code != http.StatusOK {
		t.Fatalf("dashboard status %d", rw.Code)
	}
	body := rw.Body.String()
	for _, secret := range []string{"raw-secret", "user1@example.com", "账号1"} {
		if strings.Contains(body, secret) {
			t.Fatalf("dashboard leaked %q", secret)
		}
	}

	var resp dashboardResponse
	if err := json.Unmarshal(rw.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Quota.Data == nil || len(resp.Quota.Data.Items) != 5 {
		t.Fatalf("expected all 5 active subscription accounts (beyond home top-4), got %+v", resp.Quota.Data)
	}
	if resp.WeightAdjust == nil || !resp.WeightAdjust.Enabled || resp.WeightAdjust.LastRunAt != now.UnixMilli() || resp.WeightAdjust.Error == "" {
		t.Fatalf("unexpected weight_adjust status after partial failure: %+v", resp.WeightAdjust)
	}

	failPut.Store(false)
	if err := a.adjuster.RunOnce(context.Background()); err != nil {
		t.Fatalf("second RunOnce failed: %v", err)
	}
	req2 := httptest.NewRequest(http.MethodGet, "/api/dashboard?range=24h", nil)
	req2.AddCookie(cookie)
	rw2 := httptest.NewRecorder()
	handler.ServeHTTP(rw2, req2)
	var resp2 dashboardResponse
	if err := json.Unmarshal(rw2.Body.Bytes(), &resp2); err != nil {
		t.Fatal(err)
	}
	if resp2.WeightAdjust == nil || resp2.WeightAdjust.Error != "" {
		t.Fatalf("expected cleared weight_adjust error after recovery, got %+v", resp2.WeightAdjust)
	}
}

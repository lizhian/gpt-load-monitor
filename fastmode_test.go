package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"gpt-load-monitor/internal/fastmode"
	"gpt-load-monitor/internal/gptload"
)

func TestWeightAdjusterFastModeLifecycle(t *testing.T) {
	// Monday 14:00 in Shanghai -> 5h/9h * 18 = 10.0% safe_level_percent.
	// With util = 0.05, safeUSD = (0.10 - 0.05) * (cost / 0.05) = cost.
	now := time.Date(2026, 11, 23, 6, 0, 0, 0, time.UTC)
	start := now.Add(-5 * time.Hour)
	reset := start.Add(7 * 24 * time.Hour)

	var mu sync.Mutex
	weights := map[int64]int{11: 50, 12: 50, 21: 50, 31: 100}
	costs := map[string]string{
		"11": "10000000000",  // $10
		"21": "15000000000",  // $15 -> shared account total $25 -> safe $25.00
		"12": "76000000000",  // $76 -> peer1 safe $76.00; total = $101.00 (> $100)
		"31": "500000000000", // $500 -> non-target group (Claude), excluded from Fast mode total
	}
	utils := map[int64]float64{11: 0.05, 12: 0.05, 21: 0.05, 31: 0.05}
	usageErrorID := ""
	failPutGroupID := int64(0)
	overridesByGroup := map[int64]map[string]json.RawMessage{
		1: {"concurrency_limit": json.RawMessage(`50`)},
		2: {},
		3: {"parameter_overrides": json.RawMessage(`[{"match":{"model":"claude-sonnet-4"},"set":{"service_tier":"flex"}}]`)},
		4: {}, // disabled subscription group
		5: {}, // api_key group
	}
	var settingsPutGroups []int64

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/modern/groups":
			fmt.Fprintf(w, `{"code":0,"data":{"observed_at_ms":%d,"items":[
				{"id":1,"name":"Codex 1","channel_id":"codex","channel_name":"Codex","connection_type":"subscription","enabled":true,"model_names":["gpt-6.2-sol","gpt-6-luna","gpt-5.4"]},
				{"id":2,"name":"Codex 2","channel_id":"codex","channel_name":"Codex","connection_type":"subscription","enabled":true,"model_names":["gpt-6.1-terra"]},
				{"id":3,"name":"Claude","channel_id":"claude","channel_name":"Claude","connection_type":"subscription","enabled":true,"model_names":["claude-sonnet-4"]},
				{"id":4,"name":"Codex Disabled","channel_id":"codex","channel_name":"Codex","connection_type":"subscription","enabled":false,"model_names":["gpt-6.2-sol"]},
				{"id":5,"name":"OpenAI Key","channel_id":"openai","channel_name":"OpenAI","connection_type":"api_key","enabled":true,"model_names":["gpt-6.2-sol"]}
			]}}`, now.UnixMilli())
		case r.Method == http.MethodGet && r.URL.Path == "/api/modern/groups/1/credentials":
			fmt.Fprintf(w, `{"code":0,"data":{"observed_at_ms":%d,"pagination":{"page":1,"page_size":100,"total_items":2,"total_pages":1},"items":[
				{"credential_id":11,"account":{"email":"shared@example.com"},"configured_status":"active","effective_status":"available","weight":%d,"observation":{"state":"fresh","observed_at_ms":%d,"snapshot":{"quota_windows":[{"id":"7d","unit":"percent","scope":"account","utilization":%v,"window_seconds":604800,"reset_at_ms":%d}]}}},
				{"credential_id":12,"account":{"email":"peer1@example.com"},"configured_status":"active","effective_status":"available","weight":%d,"observation":{"state":"fresh","observed_at_ms":%d,"snapshot":{"quota_windows":[{"id":"7d","unit":"percent","scope":"account","utilization":%v,"window_seconds":604800,"reset_at_ms":%d}]}}}
			]}}`, now.UnixMilli(), weights[11], now.UnixMilli(), utils[11], reset.UnixMilli(), weights[12], now.UnixMilli(), utils[12], reset.UnixMilli())
		case r.Method == http.MethodGet && r.URL.Path == "/api/modern/groups/2/credentials":
			fmt.Fprintf(w, `{"code":0,"data":{"observed_at_ms":%d,"pagination":{"page":1,"page_size":100,"total_items":1,"total_pages":1},"items":[
				{"credential_id":21,"account":{"email":"shared@example.com"},"configured_status":"active","effective_status":"available","weight":%d,"observation":{"state":"fresh","observed_at_ms":%d,"snapshot":{"quota_windows":[{"id":"7d","unit":"percent","scope":"account","utilization":%v,"window_seconds":604800,"reset_at_ms":%d}]}}}
			]}}`, now.UnixMilli(), weights[21], now.UnixMilli(), utils[21], reset.UnixMilli())
		case r.Method == http.MethodGet && r.URL.Path == "/api/modern/groups/3/credentials":
			fmt.Fprintf(w, `{"code":0,"data":{"observed_at_ms":%d,"pagination":{"page":1,"page_size":100,"total_items":1,"total_pages":1},"items":[
				{"credential_id":31,"account":{"email":"claude@example.com"},"configured_status":"active","effective_status":"available","weight":%d,"observation":{"state":"fresh","observed_at_ms":%d,"snapshot":{"quota_windows":[{"id":"7d","unit":"percent","scope":"account","utilization":%v,"window_seconds":604800,"reset_at_ms":%d}]}}}
			]}}`, now.UnixMilli(), weights[31], now.UnixMilli(), utils[31], reset.UnixMilli())
		case r.Method == http.MethodGet && r.URL.Path == "/api/modern/groups/4/credentials":
			fmt.Fprintf(w, `{"code":0,"data":{"observed_at_ms":%d,"pagination":{"page":1,"page_size":100,"total_items":0,"total_pages":1},"items":[]}}`, now.UnixMilli())
		case r.Method == http.MethodGet && r.URL.Path == "/api/usage":
			credID := r.URL.Query().Get("credential_id")
			if usageErrorID != "" && credID == usageErrorID {
				http.Error(w, "usage unavailable", http.StatusServiceUnavailable)
				return
			}
			fmt.Fprintf(w, `{"code":0,"data":{"summary":{"request_count":1,"estimated_cost_nano_usd":%q}}}`, costs[credID])
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/api/groups/") && strings.Contains(r.URL.Path, "/credentials/"):
			parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/groups/"), "/")
			id, _ := strconv.ParseInt(parts[2], 10, 64)
			var body struct {
				WeightManual int `json:"weight_manual"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			weights[id] = body.WeightManual
			fmt.Fprintf(w, `{"code":0,"data":{"credential_id":%d}}`, id)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/groups/") && strings.HasSuffix(r.URL.Path, "/settings"):
			gidStr := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/groups/"), "/settings")
			gid, _ := strconv.ParseInt(gidStr, 10, 64)
			encoded, _ := json.Marshal(overridesByGroup[gid])
			fmt.Fprintf(w, `{"code":0,"data":{"overrides":%s}}`, encoded)
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/api/groups/") && strings.HasSuffix(r.URL.Path, "/settings"):
			gidStr := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/groups/"), "/settings")
			gid, _ := strconv.ParseInt(gidStr, 10, 64)
			if failPutGroupID == gid {
				http.Error(w, "secret-key upstream failure", http.StatusInternalServerError)
				return
			}
			var body struct {
				Overrides map[string]json.RawMessage `json:"overrides"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if body.Overrides == nil {
				http.Error(w, "overrides cannot be null", http.StatusBadRequest)
				return
			}
			overridesByGroup[gid] = body.Overrides
			settingsPutGroups = append(settingsPutGroups, gid)
			encoded, _ := json.Marshal(overridesByGroup[gid])
			fmt.Fprintf(w, `{"code":0,"data":{"overrides":%s}}`, encoded)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	up := gptload.New(srv.URL, "secret-key", nil)
	adjuster := newSubscriptionManager(up, testStores(t).fastMode, true, 30*time.Minute, func() time.Time { return now })

	// 1. Total = $25 + $76 = $101 > $100 -> enables Fast mode on groups 1 and 2 only.
	if err := adjuster.RunOnce(context.Background()); err != nil {
		t.Fatalf("run 1 failed: %v", err)
	}
	mu.Lock()
	if s1, _ := fastmode.Inspect(overridesByGroup[1], []string{"gpt-6-luna", "gpt-6.2-sol"}); s1 != fastmode.On {
		t.Errorf("group 1 fast mode = %q, want on", s1)
	}
	if s2, _ := fastmode.Inspect(overridesByGroup[2], []string{"gpt-6.1-terra"}); s2 != fastmode.On {
		t.Errorf("group 2 fast mode = %q, want on", s2)
	}
	if string(overridesByGroup[1]["concurrency_limit"]) != "50" {
		t.Errorf("group 1 concurrency_limit = %s, want 50", overridesByGroup[1]["concurrency_limit"])
	}
	for _, gid := range settingsPutGroups {
		if gid != 1 && gid != 2 {
			t.Errorf("unexpected group %d received settings PUT", gid)
		}
	}
	if len(settingsPutGroups) != 2 {
		t.Errorf("run 1 settings PUT count = %d, want 2", len(settingsPutGroups))
	}
	settingsPutGroups = nil
	mu.Unlock()

	// 2. Second run with same >$100 quota -> idempotent, zero settings PUTs.
	if err := adjuster.RunOnce(context.Background()); err != nil {
		t.Fatalf("run 2 failed: %v", err)
	}
	mu.Lock()
	if len(settingsPutGroups) != 0 {
		t.Errorf("run 2 settings PUTs = %v, want empty", settingsPutGroups)
	}
	// 3. Total == $100.00 (50.10 + 49.90) -> must keep unchanged (zero settings PUTs).
	costs["11"] = "35100000000"
	costs["21"] = "15000000000"
	costs["12"] = "49900000000"
	settingsPutGroups = nil
	mu.Unlock()

	if err := adjuster.RunOnce(context.Background()); err != nil {
		t.Fatalf("run 3 (==100) failed: %v", err)
	}
	mu.Lock()
	if len(settingsPutGroups) != 0 {
		t.Errorf("run 3 (==100) settings PUTs = %v, want empty", settingsPutGroups)
	}

	// 4. Incomplete safe quota (one account usage fetch error) -> skip toggle even if <100.
	costs["12"] = "40000000000" // $50.10 + $40 = $90.10 < $100 if complete
	usageErrorID = "12"
	settingsPutGroups = nil
	mu.Unlock()

	if err := adjuster.RunOnce(context.Background()); err != nil {
		t.Fatalf("run 4 (incomplete) failed: %v", err)
	}
	mu.Lock()
	if len(settingsPutGroups) != 0 {
		t.Errorf("run 4 (incomplete) settings PUTs = %v, want empty", settingsPutGroups)
	}

	// 5. Partial PUT failure when dropping < $100 (shared $50.10 + peer $40 = $90.10 < $100, Claude $500 ignored):
	//    Group 2 fails PUT while Group 1 still succeeds and blocks client tiers; FastModeError is recorded without setting Error.
	usageErrorID = ""
	failPutGroupID = 2
	settingsPutGroups = nil
	mu.Unlock()

	if err := adjuster.RunOnce(context.Background()); err == nil {
		t.Fatal("expected error when group 2 settings PUT fails")
	}
	mu.Lock()
	if rules := overridesByGroup[1]["parameter_overrides"]; strings.Count(string(rules), `"/service_tier"`) != 2 {
		t.Errorf("missing tier removal: %s", rules)
	}
	if s2, _ := fastmode.Inspect(overridesByGroup[2], []string{"gpt-6.1-terra"}); s2 != fastmode.On {
		t.Errorf("group 2 should remain on after failed PUT, got %q", s2)
	}
	st := adjuster.Status()
	if st.Error != "" || st.FastModeError == "" || strings.Contains(st.FastModeError, "secret-key") {
		t.Errorf("unexpected status after Fast mode PUT failure: %+v", st)
	}

	// 6. Healthy run finishes disabling group 2 and clears FastModeError.
	failPutGroupID = 0
	mu.Unlock()
	if err := adjuster.RunOnce(context.Background()); err != nil {
		t.Fatalf("run 6 recovery failed: %v", err)
	}
	mu.Lock()
	if rules := overridesByGroup[2]["parameter_overrides"]; strings.Count(string(rules), `"/service_tier"`) != 1 {
		t.Errorf("missing tier removal: %s", rules)
	}
	mu.Unlock()
	if st := adjuster.Status(); st.FastModeError != "" {
		t.Errorf("expected FastModeError cleared, got %q", st.FastModeError)
	}
}

func TestDashboardFastModeStatus(t *testing.T) {
	now := time.Date(2026, 11, 23, 6, 0, 0, 0, time.UTC)
	start := now.Add(-5 * time.Hour)
	reset := start.Add(7 * 24 * time.Hour)

	var settingsCalls atomic.Int32
	mode := "on" // "on", "partial", "error", "no_targets"

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/health":
			fmt.Fprint(w, `{"code":0,"data":{"version":"v2","groups":[]}}`)
		case "/api/home":
			fmt.Fprint(w, `{"code":0,"data":{"concurrency":{"current":1,"limit":10}}}`)
		case "/api/access-keys/options":
			fmt.Fprint(w, `{"code":0,"data":[]}`)
		case "/api/modern/groups":
			if mode == "no_targets" {
				fmt.Fprintf(w, `{"code":0,"data":{"observed_at_ms":%d,"items":[
					{"id":1,"name":"Codex","channel_id":"codex","connection_type":"subscription","enabled":true,"model_names":["gpt-5.4"]}
				]}}`, now.UnixMilli())
				return
			}
			fmt.Fprintf(w, `{"code":0,"data":{"observed_at_ms":%d,"items":[
				{"id":1,"name":"Codex 1","channel_id":"codex","connection_type":"subscription","enabled":true,"model_names":["gpt-6.2-sol"]},
				{"id":2,"name":"Codex 2","channel_id":"codex","connection_type":"subscription","enabled":true,"model_names":["gpt-6-luna"]}
			]}}`, now.UnixMilli())
		case "/api/modern/groups/1/credentials":
			fmt.Fprintf(w, `{"code":0,"data":{"observed_at_ms":%d,"pagination":{"page":1,"page_size":100,"total_items":1,"total_pages":1},"items":[
				{"credential_id":11,"account":{"email":"a@example.com"},"configured_status":"active","effective_status":"available","weight":100,"observation":{"state":"fresh","observed_at_ms":%d,"snapshot":{"quota_windows":[{"id":"7d","unit":"percent","scope":"account","utilization":0.05,"window_seconds":604800,"reset_at_ms":%d}]}}}
			]}}`, now.UnixMilli(), now.UnixMilli(), reset.UnixMilli())
		case "/api/modern/groups/2/credentials":
			fmt.Fprintf(w, `{"code":0,"data":{"observed_at_ms":%d,"pagination":{"page":1,"page_size":100,"total_items":1,"total_pages":1},"items":[
				{"credential_id":21,"account":{"email":"b@example.com"},"configured_status":"active","effective_status":"available","weight":100,"observation":{"state":"fresh","observed_at_ms":%d,"snapshot":{"quota_windows":[{"id":"7d","unit":"percent","scope":"account","utilization":0.05,"window_seconds":604800,"reset_at_ms":%d}]}}}
			]}}`, now.UnixMilli(), now.UnixMilli(), reset.UnixMilli())
		case "/api/usage":
			switch r.URL.Query().Get("credential_id") {
			case "11":
				fmt.Fprint(w, `{"code":0,"data":{"summary":{"request_count":1,"estimated_cost_nano_usd":"80000000000"}}}`) // $80
			case "21":
				fmt.Fprint(w, `{"code":0,"data":{"summary":{"request_count":1,"estimated_cost_nano_usd":"62500000000"}}}`) // $62.50 -> total $142.50
			default:
				fmt.Fprintf(w, `{"code":0,"data":{"bucket_width_ms":3600000,"summary":{"request_count":1,"estimated_cost_nano_usd":"100"},"series":[{"bucket_start_ms":%d,"request_count":1}]}}`, now.Add(-time.Hour).UnixMilli())
			}
		case "/api/groups/1/settings":
			settingsCalls.Add(1)
			if mode == "error" {
				http.Error(w, "settings failed", http.StatusServiceUnavailable)
				return
			}
			if mode == "off" {
				fmt.Fprint(w, `{"code":0,"data":{"overrides":{}}}`)
				return
			}
			fmt.Fprint(w, `{"code":0,"data":{"overrides":{"parameter_overrides":[{"match":{"model":"gpt-6.2-sol"},"set":{"service_tier":"priority"}}]}}}`)
		case "/api/groups/2/settings":
			settingsCalls.Add(1)
			if mode == "partial" || mode == "off" {
				fmt.Fprint(w, `{"code":0,"data":{"overrides":{}}}`)
				return
			}
			fmt.Fprint(w, `{"code":0,"data":{"overrides":{"parameter_overrides":[{"match":{"model":"gpt-6-luna"},"set":{"service_tier":"priority"}}]}}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	handler := testApp(t, config{
		baseURL: upstream.URL, upstreamKey: "k", password: "viewer",
		sessionKey: strings.Repeat("k", 32), secureCookie: false,
	}, func() time.Time { return now }).handler(t.Context())

	cookie := loginCookie(t, handler, "viewer")

	fetchDash := func() dashboardResponse {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/dashboard?range=24h", nil)
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("dashboard status = %d", rec.Code)
		}
		var out dashboardResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	// 1. On
	resOn := fetchDash()
	if resOn.Quota.Data == nil || resOn.Quota.Data.FastMode == nil {
		t.Fatalf("expected fast_mode present, got %+v", resOn.Quota.Data)
	}
	if fm := resOn.Quota.Data.FastMode; fm.State != fastmode.On || fm.ThresholdUSD != 100 || fm.TotalSafeUSD == nil || *fm.TotalSafeUSD != 142.5 {
		t.Errorf("unexpected fast_mode on: %+v", fm)
	}

	// 2. Partial
	mode = "partial"
	resPartial := fetchDash()
	if fm := resPartial.Quota.Data.FastMode; fm == nil || fm.State != fastmode.Partial {
		t.Errorf("unexpected fast_mode partial: %+v", fm)
	}

	// 3. Off
	mode = "off"
	resOff := fetchDash()
	if fm := resOff.Quota.Data.FastMode; fm == nil || fm.State != fastmode.Off || fm.ThresholdUSD != 100 || fm.TotalSafeUSD == nil || *fm.TotalSafeUSD != 142.5 {
		t.Errorf("unexpected fast_mode off: %+v", fm)
	}

	// 4. Error -> state "unknown", quota items preserved
	mode = "error"
	resErr := fetchDash()
	if resErr.Quota.Data == nil || len(resErr.Quota.Data.Items) != 2 {
		t.Errorf("quota items lost on fast_mode settings error: %+v", resErr.Quota.Data)
	}
	if fm := resErr.Quota.Data.FastMode; fm == nil || fm.State != fastmode.Unknown || fm.Error == "" {
		t.Errorf("unexpected fast_mode error state: %+v", fm)
	}

	// 5. No targets -> fast_mode omitted and zero settings calls
	mode = "no_targets"
	callsBefore := settingsCalls.Load()
	resNone := fetchDash()
	if resNone.Quota.Data == nil || resNone.Quota.Data.FastMode != nil {
		t.Errorf("expected fast_mode nil when no target groups, got %+v", resNone.Quota.Data)
	}
	if settingsCalls.Load() != callsBefore {
		t.Errorf("expected zero settings requests when no target groups, got %d", settingsCalls.Load()-callsBefore)
	}
}

func fullFastModeInput(cfg fastmode.Config) fastModeInput {
	return fastModeInput{Mode: &cfg.Mode, ThresholdUSD: ptr(exactUSD(cfg.ThresholdUSD)), ResetCreditThreshold: &cfg.ResetCreditThreshold}
}

func TestThresholdWirePrecision(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fast.json")
	for _, tc := range []struct {
		raw  string
		want float64
	}{
		{"550000000.05", 550000000.05}, {"1.2500e2", 125}, {"1.0000", 1}, {"1e-2", 0.01}, {"-0", 0},
	} {
		body := `{"mode":"auto","threshold_usd":` + tc.raw + `}`
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		stores, err := openStores(config{fastModeConfigFile: path})
		if err != nil || stores.fastMode.Snapshot().Value.ThresholdUSD != tc.want {
			t.Errorf("valid threshold %s: %v", tc.raw, err)
		}
	}
	for _, raw := range []string{"999999999.99000001", "1000000000.00000001", "550000000.05000001", "-1e-400", "1e-400", "0.0100000000000000001", `"1.25"`} {
		body := `{"mode":"auto","threshold_usd":` + raw + `}`
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := openStores(config{fastModeConfigFile: path}); err == nil {
			t.Errorf("accepted threshold %s", raw)
		}
	}
}

func TestFastModeStore(t *testing.T) {
	t.Run("atomic_persistence_and_startup_validation", func(t *testing.T) {
		cfgPath := filepath.Join(t.TempDir(), "nested", "fast-mode.json")

		store, err := openStores(config{fastModeConfigFile: cfgPath})
		if err != nil {
			t.Fatalf("openStores missing file failed: %v", err)
		}
		if got := store.fastMode.Snapshot().Value; got != fastmode.DefaultConfig() {
			t.Fatalf("default store = %+v, want %+v", got, fastmode.DefaultConfig())
		}

		want := fastmode.Config{ResetCreditThreshold: 1, Mode: fastmode.AlwaysOn, ThresholdUSD: 175.5}
		if _, err := store.fastMode.Apply(fullFastModeInput(want)); err != nil {
			t.Fatalf("store.Save failed: %v", err)
		}

		reloaded, err := openStores(config{fastModeConfigFile: cfgPath})
		if err != nil {
			t.Fatalf("reload store failed: %v", err)
		}
		if got := reloaded.fastMode.Snapshot().Value; got != want {
			t.Fatalf("reloaded store = %+v, want %+v", got, want)
		}

		if err := os.WriteFile(cfgPath, []byte(`{"mode":"auto","threshold_usd":77}`), 0600); err != nil {
			t.Fatal(err)
		}
		legacy, err := openStores(config{fastModeConfigFile: cfgPath})
		if err != nil || legacy.fastMode.Snapshot().Value.ResetCreditThreshold != 1 || legacy.fastMode.Snapshot().Value.ThresholdUSD != 77 {
			t.Fatalf("legacy config: %+v, %v", legacy, err)
		}

		// Corrupt/invalid files must fail startup fast.
		for name, raw := range map[string]string{
			"bad_json":       "{not json",
			"trailing_json":  `{"mode":"auto","threshold_usd":100}{"extra":1}`,
			"missing_field":  `{"mode":"auto"}`,
			"unknown_field":  `{"mode":"auto","threshold_usd":100,"extra":1}`,
			"invalid_values": `{"mode":"auto","threshold_usd":-5}`,
		} {
			badPath := filepath.Join(t.TempDir(), name+".json")
			if err := os.WriteFile(badPath, []byte(raw), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := openStores(config{fastModeConfigFile: badPath}); err == nil {
				t.Errorf("openStores(%s) succeeded, want error", name)
			}
		}

		// Save failure must leave in-memory config unchanged.
		blocker := filepath.Join(t.TempDir(), "file-not-dir")
		if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		failingStore, err := openStores(config{fastModeConfigFile: filepath.Join(blocker, "fast-mode.json")})
		if err == nil {
			if _, err := failingStore.fastMode.Apply(fullFastModeInput(fastmode.Config{ResetCreditThreshold: 1, Mode: fastmode.AlwaysOff, ThresholdUSD: 25})); err == nil {
				t.Error("expected disk Save failure when parent path is a file")
			} else if failingStore.fastMode.Snapshot().Value != fastmode.DefaultConfig() {
				t.Errorf("in-memory config mutated after failed Save: %+v", failingStore.fastMode.Snapshot().Value)
			}
		}
	})
}

func TestWeightAdjusterFastModePolicies(t *testing.T) {
	now := time.Date(2026, 11, 23, 6, 0, 0, 0, time.UTC)
	start := now.Add(-5 * time.Hour)
	reset := start.Add(7 * 24 * time.Hour)

	var mu sync.Mutex
	utilization := 0.05
	costNano := "150250000000" // safeUSD = $150.25 at util=0.05, 10% safe level
	usageErr := false
	credits := "null"
	overrides := map[string]json.RawMessage{}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/modern/groups":
			fmt.Fprintf(w, `{"code":0,"data":{"observed_at_ms":%d,"items":[
				{"id":1,"name":"Codex","channel_id":"codex","connection_type":"subscription","enabled":true,"model_names":["gpt-6.2-sol","gpt-6-luna"]}
			]}}`, now.UnixMilli())
		case r.Method == http.MethodGet && r.URL.Path == "/api/modern/groups/1/credentials":
			fmt.Fprintf(w, `{"code":0,"data":{"observed_at_ms":%d,"pagination":{"page":1,"page_size":100,"total_items":1,"total_pages":1},"items":[
				{"credential_id":11,"account":{"email":"a@example.com"},"configured_status":"active","effective_status":"available","weight":100,"observation":{"state":"fresh","observed_at_ms":%d,"snapshot":{"reset_credits_available":%s,"quota_windows":[{"id":"7d","unit":"percent","scope":"account","utilization":%v,"window_seconds":604800,"reset_at_ms":%d}]}}}
			]}}`, now.UnixMilli(), now.UnixMilli(), credits, utilization, reset.UnixMilli())
		case r.Method == http.MethodGet && r.URL.Path == "/api/usage":
			if usageErr {
				http.Error(w, "usage unavailable", http.StatusServiceUnavailable)
				return
			}
			fmt.Fprintf(w, `{"code":0,"data":{"summary":{"request_count":1,"estimated_cost_nano_usd":%q}}}`, costNano)
		case r.Method == http.MethodGet && r.URL.Path == "/api/groups/1/settings":
			encoded, _ := json.Marshal(overrides)
			fmt.Fprintf(w, `{"code":0,"data":{"overrides":%s}}`, encoded)
		case r.Method == http.MethodPut && r.URL.Path == "/api/groups/1/settings":
			var body struct {
				Overrides map[string]json.RawMessage `json:"overrides"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			overrides = body.Overrides
			encoded, _ := json.Marshal(overrides)
			fmt.Fprintf(w, `{"code":0,"data":{"overrides":%s}}`, encoded)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	store, err := openStores(config{fastModeConfigFile: ""})
	if err != nil {
		t.Fatal(err)
	}
	adjuster := newSubscriptionManager(gptload.New(srv.URL, "k", nil), store.fastMode, true, 30*time.Minute, func() time.Time { return now })

	checkState := func(want string) {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		got, err := fastmode.Inspect(overrides, []string{"gpt-6-luna", "gpt-6.2-sol"})
		if err != nil {
			t.Fatal(err)
		}
		if want == fastmode.Off && strings.Count(string(overrides["parameter_overrides"]), `"/service_tier"`) != 2 {
			t.Fatalf("missing tier removal: %s", overrides)
		}
		if got != want {
			t.Fatalf("group fast mode = %q, want %q", got, want)
		}
	}

	// 1. always_on forces on even when usage fails and utilization=0 (uncomputable quota).
	mu.Lock()
	usageErr = true
	utilization = 0
	mu.Unlock()
	if _, err := store.fastMode.Apply(fullFastModeInput(fastmode.Config{ResetCreditThreshold: 1, Mode: fastmode.AlwaysOn, ThresholdUSD: 100})); err != nil {
		t.Fatal(err)
	}
	if err := adjuster.RunOnce(context.Background()); err != nil {
		t.Fatalf("always_on RunOnce failed: %v", err)
	}
	checkState(fastmode.On)

	// Re-aligns if upstream drifted to off manually.
	mu.Lock()
	overrides = map[string]json.RawMessage{}
	mu.Unlock()
	if err := adjuster.RunOnce(context.Background()); err != nil {
		t.Fatalf("always_on drift repair failed: %v", err)
	}
	checkState(fastmode.On)

	// 2. always_off forces off even when quota is $500 or uncomputable.
	mu.Lock()
	usageErr = false
	utilization = 0.05
	costNano = "500000000000"
	mu.Unlock()
	if _, err := store.fastMode.Apply(fullFastModeInput(fastmode.Config{ResetCreditThreshold: 1, Mode: fastmode.AlwaysOff, ThresholdUSD: 100})); err != nil {
		t.Fatal(err)
	}
	if err := adjuster.RunOnce(context.Background()); err != nil {
		t.Fatalf("always_off RunOnce failed: %v", err)
	}
	checkState(fastmode.Off)

	// 3. auto with custom threshold ($150.25): == 150.25 keeps off, > 150.25 turns on, == 150.25 keeps on, < 150.25 turns off.
	mu.Lock()
	costNano = "150250000000" // exact $150.25
	mu.Unlock()
	if _, err := store.fastMode.Apply(fullFastModeInput(fastmode.Config{ResetCreditThreshold: 1, Mode: fastmode.Auto, ThresholdUSD: 150.25})); err != nil {
		t.Fatal(err)
	}
	if err := adjuster.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	checkState(fastmode.Off)

	mu.Lock()
	costNano = "150260000000" // $150.26 > $150.25
	mu.Unlock()
	if err := adjuster.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	checkState(fastmode.On)

	mu.Lock()
	costNano = "150250000000" // exact $150.25 keeps on
	mu.Unlock()
	if err := adjuster.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	checkState(fastmode.On)

	mu.Lock()
	costNano = "150240000000" // $150.24 < $150.25 turns off
	mu.Unlock()
	if err := adjuster.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	checkState(fastmode.Off)

	// auto with $0 threshold turns on whenever safeUSD > $0.
	if _, err := store.fastMode.Apply(fullFastModeInput(fastmode.Config{ResetCreditThreshold: 1, Mode: fastmode.Auto, ThresholdUSD: 0})); err != nil {
		t.Fatal(err)
	}
	if err := adjuster.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	checkState(fastmode.On)

	cfg := fastmode.DefaultConfig()
	cfg.Mode = fastmode.ResetCredits
	if _, err := store.fastMode.Apply(fullFastModeInput(cfg)); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ credits, want string }{
		{"null", fastmode.On}, {"0", fastmode.Off}, {"null", fastmode.Off},
		{"1", fastmode.On}, {"2", fastmode.On},
	} {
		mu.Lock()
		credits = tc.credits
		usageErr = true
		mu.Unlock()
		if err := adjuster.RunOnce(context.Background()); err != nil {
			t.Fatalf("credits %s: %v", tc.credits, err)
		}
		checkState(tc.want)
	}
}

func TestFastModeUpdateAPI(t *testing.T) {
	now := time.Date(2026, 11, 23, 6, 0, 0, 0, time.UTC)
	start := now.Add(-5 * time.Hour)
	reset := start.Add(7 * 24 * time.Hour)

	var mu sync.Mutex
	overrides := map[string]json.RawMessage{}
	failPut := false
	var credCalls, usageCalls, settingsPutCalls atomic.Int32

	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/health":
			fmt.Fprint(w, `{"code":0,"data":{"version":"v2","groups":[]}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/home":
			fmt.Fprint(w, `{"code":0,"data":{"concurrency":{"current":1,"limit":10}}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/access-keys/options":
			fmt.Fprint(w, `{"code":0,"data":[]}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/modern/groups":
			fmt.Fprintf(w, `{"code":0,"data":{"observed_at_ms":%d,"items":[
				{"id":1,"name":"Codex","channel_id":"codex","connection_type":"subscription","enabled":true,"model_names":["gpt-6.2-sol","gpt-6-luna"]}
			]}}`, now.UnixMilli())
		case r.Method == http.MethodGet && r.URL.Path == "/api/modern/groups/1/credentials":
			credCalls.Add(1)
			fmt.Fprintf(w, `{"code":0,"data":{"observed_at_ms":%d,"pagination":{"page":1,"page_size":100,"total_items":1,"total_pages":1},"items":[
				{"credential_id":11,"account":{"email":"a@example.com"},"configured_status":"active","effective_status":"available","weight":100,"observation":{"state":"fresh","observed_at_ms":%d,"snapshot":{"reset_credits_available":2,"quota_windows":[{"id":"7d","unit":"percent","scope":"account","utilization":0.05,"window_seconds":604800,"reset_at_ms":%d}]}}}
			]}}`, now.UnixMilli(), now.UnixMilli(), reset.UnixMilli())
		case r.Method == http.MethodGet && r.URL.Path == "/api/usage":
			if r.URL.Query().Has("credential_id") {
				usageCalls.Add(1)
				fmt.Fprint(w, `{"code":0,"data":{"summary":{"request_count":1,"estimated_cost_nano_usd":"120000000000"}}}`) // $120 safe
				return
			}
			fmt.Fprintf(w, `{"code":0,"data":{"bucket_width_ms":3600000,"summary":{"request_count":1,"estimated_cost_nano_usd":"100"},"series":[{"bucket_start_ms":%d,"request_count":1}]}}`, now.Add(-time.Hour).UnixMilli())
		case r.Method == http.MethodGet && r.URL.Path == "/api/groups/1/settings":
			encoded, _ := json.Marshal(overrides)
			fmt.Fprintf(w, `{"code":0,"data":{"overrides":%s}}`, encoded)
		case r.Method == http.MethodPut && r.URL.Path == "/api/groups/1/settings":
			settingsPutCalls.Add(1)
			if failPut {
				http.Error(w, "upstream failure", http.StatusInternalServerError)
				return
			}
			var body struct {
				Overrides map[string]json.RawMessage `json:"overrides"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			overrides = body.Overrides
			encoded, _ := json.Marshal(overrides)
			fmt.Fprintf(w, `{"code":0,"data":{"overrides":%s}}`, encoded)
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstreamSrv.Close()

	t.Run("readonly_when_auto_weight_disabled", func(t *testing.T) {
		handler := testApp(t, config{
			baseURL: upstreamSrv.URL, upstreamKey: "k", password: "viewer",
			sessionKey: strings.Repeat("k", 32), autoWeightEnabled: false,
		}, func() time.Time { return now }).handler(t.Context())
		cookie := loginCookie(t, handler, "viewer")

		putsBefore := settingsPutCalls.Load()
		req := httptest.NewRequest(http.MethodPut, "/api/fast-mode", strings.NewReader(`{"mode":"always_on"}`))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("readonly PUT /api/fast-mode status = %d, want 403", rec.Code)
		}
		if settingsPutCalls.Load() != putsBefore {
			t.Fatal("readonly mode made upstream settings PUT")
		}

		dashReq := httptest.NewRequest(http.MethodGet, "/api/dashboard?range=24h", nil)
		dashReq.AddCookie(cookie)
		dashRec := httptest.NewRecorder()
		handler.ServeHTTP(dashRec, dashReq)
		var dash dashboardResponse
		if err := json.Unmarshal(dashRec.Body.Bytes(), &dash); err != nil {
			t.Fatal(err)
		}
		if dash.Quota.Data == nil || dash.Quota.Data.FastMode == nil || dash.Quota.Data.FastMode.Writable {
			t.Fatalf("expected fast_mode.writable = false, got %+v", dash.Quota.Data)
		}
	})

	t.Run("auth_csrf_validation_persistence_and_immediate_sync", func(t *testing.T) {
		cfgPath := filepath.Join(t.TempDir(), "fast-mode.json")
		handler := testApp(t, config{
			baseURL: upstreamSrv.URL, upstreamKey: "k", password: "viewer",
			sessionKey: strings.Repeat("k", 32), autoWeightEnabled: true,
			autoWeightInterval: 30 * time.Minute, fastModeConfigFile: cfgPath,
		}, func() time.Time { return now }).handler(t.Context())

		// Unauthenticated -> 401
		unauthReq := httptest.NewRequest(http.MethodPut, "/api/fast-mode", strings.NewReader(`{"mode":"always_on"}`))
		unauthReq.Header.Set("Content-Type", "application/json")
		unauthRec := httptest.NewRecorder()
		handler.ServeHTTP(unauthRec, unauthReq)
		if unauthRec.Code != http.StatusUnauthorized {
			t.Fatalf("unauthenticated status = %d, want 401", unauthRec.Code)
		}

		cookie := loginCookie(t, handler, "viewer")

		// Cross-origin -> 403 via CrossOriginProtection
		csrfReq := httptest.NewRequest(http.MethodPut, "/api/fast-mode", strings.NewReader(`{"mode":"always_on"}`))
		csrfReq.Header.Set("Content-Type", "application/json")
		csrfReq.Header.Set("Sec-Fetch-Site", "cross-site")
		csrfReq.Header.Set("Origin", "https://evil.example")
		csrfReq.AddCookie(cookie)
		csrfRec := httptest.NewRecorder()
		handler.ServeHTTP(csrfRec, csrfReq)
		if csrfRec.Code != http.StatusForbidden {
			t.Fatalf("cross-origin status = %d, want 403", csrfRec.Code)
		}

		// Invalid payloads -> 400
		for _, body := range []string{
			`{bad`,
			`{"mode":"auto","unknown":1}`,
			`{"mode":"auto"}{"mode":"always_on"}`,
			`{"mode":"bad"}`,
			`{"mode":"reset_credits","reset_credit_threshold":0}`,
			`{"mode":"reset_credits","reset_credit_threshold":1.5}`,
			`{"mode":"auto","threshold_usd":-1}`,
			`{"mode":"auto","threshold_usd":10.123}`,
			`{"mode":"auto","threshold_usd":550000000.05000001}`,
			`{"mode":"auto","threshold_usd":1000000000.00000001}`,
			`{"mode":"auto","threshold_usd":-1e-400}`,
		} {
			req := httptest.NewRequest(http.MethodPut, "/api/fast-mode", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.AddCookie(cookie)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Errorf("payload %s status = %d, want 400", body, rec.Code)
			}
		}

		putFastMode := func(payload string) (int, struct {
			FastMode  *fastModeStatus `json:"fast_mode"`
			SyncError string          `json:"sync_error"`
			Error     string          `json:"error"`
		}) {
			t.Helper()
			req := httptest.NewRequest(http.MethodPut, "/api/fast-mode", strings.NewReader(payload))
			req.Header.Set("Content-Type", "application/json")
			req.AddCookie(cookie)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			var out struct {
				FastMode  *fastModeStatus `json:"fast_mode"`
				SyncError string          `json:"sync_error"`
				Error     string          `json:"error"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				t.Fatalf("decode response (%s): %v", rec.Body.String(), err)
			}
			return rec.Code, out
		}

		// 1. Auto with threshold $150 -> safe quota is $120 < $150 -> Fast mode stays off.
		code, resp := putFastMode(`{"mode":"auto","threshold_usd":150}`)
		if code != http.StatusOK || resp.SyncError != "" || resp.FastMode == nil ||
			resp.FastMode.Mode != fastmode.Auto || resp.FastMode.State != fastmode.Off ||
			resp.FastMode.ThresholdUSD != 150 || !resp.FastMode.Writable {
			t.Fatalf("auto($150) unexpected response: code=%d resp=%+v", code, resp)
		}

		code, resp = putFastMode(`{"mode":"reset_credits","reset_credit_threshold":3}`)
		if code != http.StatusOK || resp.FastMode == nil || resp.FastMode.TotalResetCredits == nil ||
			*resp.FastMode.TotalResetCredits != 2 || resp.FastMode.State != fastmode.Off ||
			resp.FastMode.ResetCreditThreshold != 3 || resp.FastMode.ThresholdUSD != 150 {
			t.Fatalf("reset credits: code=%d resp=%+v", code, resp)
		}

		// 2. Switch to always_on (omitting threshold_usd) -> preserves $150, turns on without credential/usage calls!
		credsBefore := credCalls.Load()
		usageBefore := usageCalls.Load()
		code, resp = putFastMode(`{"mode":"always_on"}`)
		if code != http.StatusOK || resp.SyncError != "" || resp.FastMode == nil ||
			resp.FastMode.Mode != fastmode.AlwaysOn || resp.FastMode.State != fastmode.On ||
			resp.FastMode.ThresholdUSD != 150 {
			t.Fatalf("always_on unexpected response: code=%d resp=%+v", code, resp)
		}
		if credCalls.Load() != credsBefore || usageCalls.Load() != usageBefore {
			t.Errorf("always_on queried credentials (%d) or usage (%d)", credCalls.Load()-credsBefore, usageCalls.Load()-usageBefore)
		}

		// Verify disk persistence reflects always_on + preserved $150 across restart.
		reloaded, err := openStores(config{fastModeConfigFile: cfgPath})
		if err != nil {
			t.Fatalf("reload store failed: %v", err)
		}
		if got := reloaded.fastMode.Snapshot().Value; got != (fastmode.Config{ResetCreditThreshold: 3, Mode: fastmode.AlwaysOn, ThresholdUSD: 150}) {
			t.Fatalf("persisted config = %+v, want always_on/$150", got)
		}

		// 3. Switch to always_off while upstream PUT fails -> config still saved, returns sync_error & records weight_adjust.fast_mode_error.
		mu.Lock()
		failPut = true
		mu.Unlock()
		code, resp = putFastMode(`{"mode":"always_off"}`)
		if code != http.StatusOK || resp.SyncError == "" {
			t.Fatalf("expected 200 with sync_error on upstream failure, got code=%d resp=%+v", code, resp)
		}
		if reloaded2, err := openStores(config{fastModeConfigFile: cfgPath}); err != nil || reloaded2.fastMode.Snapshot().Value.Mode != fastmode.AlwaysOff {
			t.Fatalf("expected always_off persisted despite sync failure, err=%v got=%+v", err, reloaded2)
		}

		dashReq := httptest.NewRequest(http.MethodGet, "/api/dashboard?range=24h", nil)
		dashReq.AddCookie(cookie)
		dashRec := httptest.NewRecorder()
		handler.ServeHTTP(dashRec, dashReq)
		var dash dashboardResponse
		if err := json.Unmarshal(dashRec.Body.Bytes(), &dash); err != nil {
			t.Fatal(err)
		}
		if dash.WeightAdjust == nil || dash.WeightAdjust.FastModeError == "" {
			t.Fatalf("expected weight_adjust.fast_mode_error populated, got %+v", dash.WeightAdjust)
		}
		if dash.Quota.Data == nil || dash.Quota.Data.FastMode == nil || dash.Quota.Data.FastMode.Mode != fastmode.AlwaysOff || !dash.Quota.Data.FastMode.Writable {
			t.Fatalf("unexpected dashboard fast_mode after failed sync: %+v", dash.Quota.Data)
		}
	})
}

func TestFastModeSavesCannotApplyOutOfOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started, release := make(chan struct{}), make(chan struct{})
		var mu sync.Mutex
		settings := "{}"
		transport := transportFunc(func(req *http.Request) (*http.Response, error) {
			switch req.URL.Path {
			case "/api/modern/groups":
				return upstreamData(`{"items":[{"id":1,"enabled":true,"connection_type":"subscription","model_names":["astra"]}]}`)
			case "/api/groups/1/settings":
				if req.Method == "PUT" {
					raw, err := io.ReadAll(req.Body)
					if err != nil {
						return nil, err
					}
					if strings.Contains(string(raw), `"priority"`) {
						close(started)
						<-release
					}
					mu.Lock()
					settings = string(raw)
					mu.Unlock()
				}
				mu.Lock()
				defer mu.Unlock()
				return upstreamData(settings)
			default:
				t.Errorf("unexpected path %s", req.URL.Path)
				return upstreamResponse(404, "")
			}
		})
		a, err := newApp(config{baseURL: "https://upstream.test", upstreamKey: "admin", autoWeightEnabled: true, password: "viewer"}, time.Now, transport)
		if err != nil {
			t.Fatal(err)
		}
		h := a.handler(t.Context())
		cookie := loginCookie(t, h, "viewer")
		save := func(mode string) {
			req := httptest.NewRequest("PUT", "/api/fast-mode", strings.NewReader(`{"mode":"`+mode+`"}`))
			req.AddCookie(cookie)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != 200 || strings.Contains(w.Body.String(), "sync_error") {
				t.Errorf("%s: %d %s", mode, w.Code, w.Body)
			}
		}
		go save("always_on")
		<-started
		go save("always_off")
		synctest.Wait()
		close(release)
		synctest.Wait()
		if !strings.Contains(settings, `"/service_tier"`) || strings.Contains(settings, `"priority"`) {
			t.Fatalf("older save overwrote the newer policy: %s", settings)
		}
	})
}

func TestFastModeScheduledSnapshotCannotUndoNewSave(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started, release := make(chan struct{}), make(chan struct{})
		var reads atomic.Int32
		settings := "{}"
		client := gptload.New("https://upstream.test", "admin", transportFunc(func(req *http.Request) (*http.Response, error) {
			switch req.URL.Path {
			case "/api/modern/groups":
				return upstreamData(`{"items":[{"id":1,"enabled":true,"connection_type":"subscription","model_names":["astra"]}]}`)
			case "/api/modern/groups/1/credentials":
				credits := 2
				if reads.Add(1) == 1 {
					credits = 0
					close(started)
					<-release
				}
				return upstreamData(fmt.Sprintf(`{"items":[{"credential_id":1,"observation":{"snapshot":{"reset_credits_available":%d}}}]}`, credits))
			case "/api/groups/1/settings":
				if req.Method == "PUT" {
					raw, err := io.ReadAll(req.Body)
					if err != nil {
						return nil, err
					}
					settings = string(raw)
				}
				return upstreamData(settings)
			default:
				t.Errorf("unexpected path %s", req.URL.Path)
				return upstreamResponse(404, "")
			}
		}))
		manager := newSubscriptionManager(client, testStores(t).fastMode, true, time.Hour, time.Now)
		done := make(chan error, 1)
		go func() { done <- manager.RunOnce(t.Context()) }()
		<-started
		result, err := manager.UpdateFastMode(t.Context(), fastModeInput{Mode: ptr("reset_credits")})
		if err != nil || result.SyncError != "" || result.FastMode == nil || result.FastMode.State != "on" {
			t.Errorf("immediate sync failed: %+v %v", result, err)
		}
		close(release)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(settings, `"priority"`) {
			t.Fatalf("scheduled snapshot undid latest save: %s", settings)
		}
	})
}

func TestFastModeWaitDeadlineKeepsSavedPolicyAndError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started, release := make(chan struct{}), make(chan struct{})
		client := gptload.New("https://upstream.test", "admin", transportFunc(func(req *http.Request) (*http.Response, error) {
			close(started)
			<-release
			return upstreamData(`{"items":[]}`)
		}))
		store := testStores(t).fastMode
		manager := newSubscriptionManager(client, store, true, time.Hour, time.Now)
		go func() { _, _ = manager.UpdateFastMode(t.Context(), fastModeInput{Mode: ptr("always_on")}) }()
		<-started
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		result, err := manager.UpdateFastMode(ctx, fastModeInput{Mode: ptr("always_off")})
		close(release)
		synctest.Wait()
		if err != nil || result.FastMode == nil || result.FastMode.State != "unknown" || store.Snapshot().Value.Mode != "always_off" || result.SyncError == "" {
			t.Fatalf("commit should survive sync deadline: %+v %v", result, err)
		}
		if manager.Status().FastModeError != result.SyncError {
			t.Fatalf("older result erased latest sync error: %+v", manager.Status())
		}
	})
}

func TestNewPolicyInvalidatesFastWriteAfterSettingsRead(t *testing.T) {
	for _, queued := range []bool{false, true} {
		t.Run(fmt.Sprintf("waiting_for_slot=%t", queued), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				reading, release := make(chan struct{}), make(chan struct{})
				block := make(chan struct{})
				var reads, writes, occupied atomic.Int32
				client := gptload.New("https://upstream.test", "admin", transportFunc(func(req *http.Request) (*http.Response, error) {
					switch req.URL.Path {
					case "/api/health":
						occupied.Add(1)
						<-block
						return upstreamData(`{}`)
					case "/api/modern/groups":
						return upstreamData(`{"items":[{"id":1,"enabled":true,"connection_type":"subscription","model_names":["astra"]}]}`)
					case "/api/modern/groups/1/credentials":
						// With no quota information, the new automatic policy must
						// leave the settings exactly as they were.
						return upstreamData(`{"items":[]}`)
					case "/api/groups/1/settings":
						if req.Method == http.MethodPut {
							writes.Add(1)
						} else if reads.Add(1) == 1 {
							close(reading)
							<-release
						}
						return upstreamData(`{"overrides":{}}`)
					default:
						t.Errorf("unexpected path %s", req.URL.Path)
						return upstreamResponse(404, "")
					}
				}))
				store := testStores(t).fastMode
				if _, err := store.Apply(fastModeInput{Mode: ptr("always_on")}); err != nil {
					t.Fatal(err)
				}
				m := newSubscriptionManager(client, store, true, time.Hour, time.Now)
				go m.RunOnce(t.Context())
				<-reading
				if queued {
					// Seven requests fill the spare slots. The last one takes the
					// slot released by the settings GET, so the PUT must queue.
					for range gptload.MaxConcurrentRequests {
						go func() { _, _ = client.Health(t.Context()) }()
					}
					synctest.Wait()
					close(release)
					synctest.Wait()
					if occupied.Load() != gptload.MaxConcurrentRequests {
						t.Error("transport not saturated")
					}
				}
				go func() {
					status, err := m.UpdateFastMode(t.Context(), fastModeInput{Mode: ptr("auto")})
					if err != nil || status.SyncError != "" || status.FastMode == nil || status.FastMode.Mode != "auto" {
						t.Errorf("new policy: %+v %v", status, err)
					}
				}()
				synctest.Wait()
				if queued {
					close(block)
				} else {
					close(release)
				}
				synctest.Wait()
				if writes.Load() != 0 || reads.Load() != 2 {
					t.Errorf("superseded scan made %d writes, total reads=%d", writes.Load(), reads.Load())
				}
			})
		})
	}
}

func TestQueuedFastSaveEndsWhenSuperseded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var requests atomic.Int32
		client := gptload.New("https://upstream.test", "admin", transportFunc(func(r *http.Request) (*http.Response, error) {
			requests.Add(1)
			if r.URL.Path != "/api/modern/groups" {
				t.Errorf("unexpected request %s", r.URL)
			}
			return upstreamData(`{"items":[]}`)
		}))
		m := newSubscriptionManager(client, testStores(t).fastMode, true, time.Hour, time.Now)
		m.recordFastSync(m.fastMode.Snapshot(), errFastModeBusy)
		m.fastSync <- struct{}{}
		queue := func(mode string) <-chan fastModeResponse {
			result := make(chan fastModeResponse, 1)
			go func() {
				got, err := m.UpdateFastMode(t.Context(), fastModeInput{Mode: ptr(mode)})
				if err != nil {
					t.Errorf("save %s: %v", mode, err)
				}
				result <- got
			}()
			synctest.Wait()
			return result
		}
		first := queue("always_on")
		if got := m.Status().FastModeError; got != "" {
			t.Errorf("new policy retained prior error: %q", got)
		}
		second := queue("always_off")
		if len(first) != 1 || len(second) != 0 || requests.Load() != 0 {
			t.Errorf("old save still queued or new one ran early: first=%d second=%d requests=%d", len(first), len(second), requests.Load())
		}
		<-m.fastSync
		stale, current := <-first, <-second
		if stale.FastMode == nil || stale.FastMode.Mode != "always_off" || stale.FastMode.State != "unknown" || stale.SyncError != "" {
			t.Errorf("superseded response must identify the current unverified policy: %+v", stale)
		}
		if current.FastMode != nil || current.SyncError != "" || requests.Load() != 1 {
			t.Errorf("only the current save can report no targets: %+v, requests=%d", current, requests.Load())
		}
	})
}

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"gpt-load-monitor/internal/gptload"
)

func TestIsFastModeModelAndExtract(t *testing.T) {
	positives := []string{
		"GPT-6-ASTRA-mini",
		"astra",
		"gpt-6.2-sol",
		"gpt-6.1-sol",
		"gpt-6.1-terra",
		"gpt-6-luna",
		"GPT-6-LUNA",
		"luna",
		"gpt_6_terra_max",
	}
	for _, name := range positives {
		if !isFastModeModel(name) {
			t.Errorf("isFastModeModel(%q) = false, want true", name)
		}
	}

	negatives := []string{
		"astral",
		"solution-v1",
		"console",
		"terracotta",
		"gpt-6-lunar",
		"gpt-5.4",
		"claude-sonnet-4",
		"",
		"   ",
	}
	for _, name := range negatives {
		if isFastModeModel(name) {
			t.Errorf("isFastModeModel(%q) = true, want false", name)
		}
	}

	got := extractFastModeModels([]string{
		"gpt-5.4",
		" gpt-6.2-sol ",
		"gpt-6-luna",
		"gpt-6.2-sol",
		"solution-v1",
		"gpt-6.1-terra",
	})
	want := []string{"gpt-6-luna", "gpt-6.1-terra", "gpt-6.2-sol"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("extractFastModeModels = %v, want %v", got, want)
	}
}

func TestApplyAndInspectGroupFastMode(t *testing.T) {
	models := []string{"gpt-6-luna", "gpt-6.1-terra", "gpt-6.2-sol"}

	t.Run("enable_preserves_other_overrides_and_rules_and_is_idempotent", func(t *testing.T) {
		overrides := map[string]json.RawMessage{
			"concurrency_limit": json.RawMessage(`100`),
			"affinity_enabled":  json.RawMessage(`true`),
			"header_rules":      json.RawMessage(`{"set":{"X-Custom":"1"},"remove":[]}`),
			"parameter_overrides": json.RawMessage(`[
				{"match":{"model":"gpt-5.4"},"set":{"service_tier":"flex"}},
				{"match":{"protocol":"openai","model":"gpt-6.2-sol"},"set":{"service_tier":"flex"}},
				{"match":{"model":"gpt-6.2-sol"},"set":{"max_output_tokens":4096,"reasoning":{"effort":"high"}},"remove":["/service_tier","/metadata"]},
				{"match":{"model":"gpt-6.1-terra"},"set":{"service_tier":"priority","temperature":0.5}}
			]`),
		}

		next, changed, err := applyGroupFastMode(overrides, models, true)
		if err != nil {
			t.Fatalf("applyGroupFastMode enable error: %v", err)
		}
		if !changed {
			t.Fatal("expected changed = true on first enable")
		}
		if string(next["concurrency_limit"]) != "100" {
			t.Errorf("concurrency_limit = %s, want exact raw 100", next["concurrency_limit"])
		}
		if string(next["header_rules"]) != string(overrides["header_rules"]) {
			t.Errorf("header_rules mutated: got %s", next["header_rules"])
		}

		state, err := inspectGroupFastMode(next, models)
		if err != nil {
			t.Fatalf("inspectGroupFastMode error: %v", err)
		}
		if state != fastModeStateOn {
			t.Errorf("state = %q, want %q", state, fastModeStateOn)
		}

		var rules []map[string]json.RawMessage
		if err := json.Unmarshal(next["parameter_overrides"], &rules); err != nil {
			t.Fatalf("unmarshal updated rules: %v", err)
		}
		if len(rules) != 5 {
			t.Fatalf("rules count = %d, want 5", len(rules))
		}
		// Rule 0 (unrelated model) and Rule 1 (protocol-specific) must stay intact.
		if !strings.Contains(string(rules[0]["set"]), `"flex"`) {
			t.Errorf("unrelated rule mutated: %s", rules[0]["set"])
		}
		if !strings.Contains(string(rules[1]["match"]), `"openai"`) || !strings.Contains(string(rules[1]["set"]), `"flex"`) {
			t.Errorf("protocol-specific rule mutated: %+v", rules[1])
		}
		// Rule 2 should preserve max_output_tokens as integer 4096, keep reasoning, set service_tier=priority, and keep /metadata only in remove.
		if !strings.Contains(string(rules[2]["set"]), `"max_output_tokens":4096`) || !strings.Contains(string(rules[2]["set"]), `"service_tier":"priority"`) {
			t.Errorf("updated rule 2 set unexpected: %s", rules[2]["set"])
		}
		if string(rules[2]["remove"]) != `["/metadata"]` {
			t.Errorf("updated rule 2 remove = %s, want [\"/metadata\"]", rules[2]["remove"])
		}

		// Re-applying enable must be idempotent.
		_, changedAgain, err := applyGroupFastMode(next, models, true)
		if err != nil {
			t.Fatalf("second enable error: %v", err)
		}
		if changedAgain {
			t.Fatal("expected changed = false on second enable")
		}
	})

	t.Run("disable_strips_client_tier_and_preserves_other_parameters", func(t *testing.T) {
		overrides := map[string]json.RawMessage{
			"concurrency_limit": json.RawMessage(`64`),
			"parameter_overrides": json.RawMessage(`[
				{"match":{"model":"gpt-5.4"},"set":{"service_tier":"priority"}},
				{"match":{"protocol":"openai","model":"gpt-6.2-sol"},"set":{"service_tier":"priority"}},
				{"match":{"model":"gpt-6.2-sol"},"set":{"service_tier":"priority","reasoning":{"effort":"high"}}},
				{"match":{"model":"gpt-6.1-terra"},"set":{"service_tier":"priority"},"remove":["/metadata"]},
				{"match":{"model":"gpt-6-luna"},"set":{"service_tier":"priority"}}
			]`),
		}

		next, changed, err := applyGroupFastMode(overrides, models, false)
		if err != nil {
			t.Fatalf("applyGroupFastMode disable error: %v", err)
		}
		if !changed {
			t.Fatal("expected changed = true on disable")
		}

		state, err := inspectGroupFastMode(next, models)
		if err != nil {
			t.Fatalf("inspectGroupFastMode error: %v", err)
		}
		if state != fastModeStateOff {
			t.Errorf("state = %q, want %q", state, fastModeStateOff)
		}

		var rules []map[string]json.RawMessage
		if err := json.Unmarshal(next["parameter_overrides"], &rules); err != nil {
			t.Fatalf("unmarshal disabled rules: %v", err)
		}
		if len(rules) != 5 {
			t.Fatalf("rules count = %d, want 5", len(rules))
		}
		if !strings.Contains(string(rules[0]["set"]), `"priority"`) || !strings.Contains(string(rules[1]["set"]), `"priority"`) {
			t.Errorf("unrelated or protocol-specific rules modified: %+v", rules[:2])
		}
		if strings.Contains(string(rules[2]["set"]), "service_tier") || !strings.Contains(string(rules[2]["set"]), `"reasoning"`) {
			t.Errorf("gpt-6.2-sol rule should keep reasoning only: %s", rules[2]["set"])
		}
		if _, hasSet := rules[3]["set"]; hasSet || string(rules[3]["remove"]) != `["/metadata","/service_tier"]` {
			t.Errorf("gpt-6.1-terra rule should drop empty set and keep remove: %+v", rules[3])
		}

		// Idempotent on second disable.
		_, changedAgain, err := applyGroupFastMode(next, models, false)
		if err != nil {
			t.Fatalf("second disable error: %v", err)
		}
		if changedAgain {
			t.Fatal("expected changed = false on second disable")
		}

		if string(next["concurrency_limit"]) != "64" {
			t.Fatal("concurrency_limit lost")
		}
		for _, idx := range []int{2, 4} {
			if string(rules[idx]["remove"]) != `["/service_tier"]` {
				t.Errorf("missing tier removal in %s", rules[idx])
			}
		}
	})

	t.Run("disable_after_wildcard_preserves_other_parameters", func(t *testing.T) {
		target := []string{"gpt-6-astra"}
		overrides := map[string]json.RawMessage{
			"parameter_overrides": json.RawMessage(`[
				{"match":{"model":"gpt-6-astra"},"set":{"service_tier":"priority","temperature":0.5}},
				{"match":{"model":"gpt-6-*"},"set":{"service_tier":"priority"}}
			]`),
		}
		off, _, err := applyGroupFastMode(overrides, target, false)
		if err != nil {
			t.Fatal(err)
		}
		state, err := inspectGroupFastMode(off, target)
		if err != nil || state != fastModeStateOff {
			t.Fatalf("wildcard overrode disable: %s, %v", off, err)
		}
		rules := string(off["parameter_overrides"])
		if !strings.Contains(rules, `"temperature":0.5`) || strings.Count(rules, `"priority"`) != 1 {
			t.Fatalf("unexpected overrides: %s", rules)
		}
	})

	t.Run("disable_without_existing_rule_and_reenable", func(t *testing.T) {
		target := []string{"gpt-6-astra"}
		off, changed, err := applyGroupFastMode(nil, target, false)
		if err != nil || !changed || string(off["parameter_overrides"]) != `[{"match":{"model":"gpt-6-astra"},"remove":["/service_tier"]}]` {
			t.Fatalf("disable: %s, %v", off, err)
		}
		on, changed, err := applyGroupFastMode(off, target, true)
		if err != nil || !changed || string(on["parameter_overrides"]) != `[{"match":{"model":"gpt-6-astra"},"set":{"service_tier":"priority"}}]` {
			t.Fatalf("enable: %s, %v", on, err)
		}
	})

	t.Run("inspect_states_and_rule_precedence", func(t *testing.T) {
		partial := map[string]json.RawMessage{
			"parameter_overrides": json.RawMessage(`[
				{"match":{"model":"gpt-6.1*"},"set":{"service_tier":"priority"}},
				{"match":{"model":"gpt-6.1-terra"},"remove":["/service_tier"]},
				{"match":{"model":"gpt-6.2-sol"},"remove":["/service_tier"],"set":{"service_tier":"priority"}}
			]`),
		}
		// gpt-6-luna -> off; gpt-6.1-terra -> prefix on then removed -> off; gpt-6.2-sol -> remove then set -> on => partial.
		state, err := inspectGroupFastMode(partial, models)
		if err != nil {
			t.Fatalf("inspectGroupFastMode error: %v", err)
		}
		if state != fastModeStatePartial {
			t.Errorf("state = %q, want %q", state, fastModeStatePartial)
		}
	})
}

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
	if s1, _ := inspectGroupFastMode(overridesByGroup[1], []string{"gpt-6-luna", "gpt-6.2-sol"}); s1 != fastModeStateOn {
		t.Errorf("group 1 fast mode = %q, want on", s1)
	}
	if s2, _ := inspectGroupFastMode(overridesByGroup[2], []string{"gpt-6.1-terra"}); s2 != fastModeStateOn {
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
	if s2, _ := inspectGroupFastMode(overridesByGroup[2], []string{"gpt-6.1-terra"}); s2 != fastModeStateOn {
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
	}, func() time.Time { return now }).handler()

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
	if fm := resOn.Quota.Data.FastMode; fm.State != fastModeStateOn || fm.ThresholdUSD != 100 || fm.TotalSafeUSD == nil || *fm.TotalSafeUSD != 142.5 {
		t.Errorf("unexpected fast_mode on: %+v", fm)
	}

	// 2. Partial
	mode = "partial"
	resPartial := fetchDash()
	if fm := resPartial.Quota.Data.FastMode; fm == nil || fm.State != fastModeStatePartial {
		t.Errorf("unexpected fast_mode partial: %+v", fm)
	}

	// 3. Off
	mode = "off"
	resOff := fetchDash()
	if fm := resOff.Quota.Data.FastMode; fm == nil || fm.State != fastModeStateOff || fm.ThresholdUSD != 100 || fm.TotalSafeUSD == nil || *fm.TotalSafeUSD != 142.5 {
		t.Errorf("unexpected fast_mode off: %+v", fm)
	}

	// 4. Error -> state "unknown", quota items preserved
	mode = "error"
	resErr := fetchDash()
	if resErr.Quota.Data == nil || len(resErr.Quota.Data.Items) != 2 {
		t.Errorf("quota items lost on fast_mode settings error: %+v", resErr.Quota.Data)
	}
	if fm := resErr.Quota.Data.FastMode; fm == nil || fm.State != fastModeStateUnknown || fm.Error == "" {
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

func fullFastModeInput(cfg fastModeConfig) fastModeInput {
	return fastModeInput{Mode: &cfg.Mode, ThresholdUSD: &cfg.ThresholdUSD, ResetCreditThreshold: &cfg.ResetCreditThreshold}
}

func TestFastModeStoreAndValidation(t *testing.T) {
	t.Run("validation", func(t *testing.T) {
		validCases := []struct {
			in   fastModeConfig
			want fastModeConfig
		}{
			{fastModeConfig{ResetCreditThreshold: 1, Mode: "auto", ThresholdUSD: 0}, fastModeConfig{ResetCreditThreshold: 1, Mode: "auto", ThresholdUSD: 0}},
			{fastModeConfig{ResetCreditThreshold: 1, Mode: "auto", ThresholdUSD: 50}, fastModeConfig{ResetCreditThreshold: 1, Mode: "auto", ThresholdUSD: 50}},
			{fastModeConfig{ResetCreditThreshold: 1, Mode: "always_on", ThresholdUSD: 100}, fastModeConfig{ResetCreditThreshold: 1, Mode: "always_on", ThresholdUSD: 100}},
			{fastModeConfig{ResetCreditThreshold: 1, Mode: "always_off", ThresholdUSD: 125.5}, fastModeConfig{ResetCreditThreshold: 1, Mode: "always_off", ThresholdUSD: 125.5}},
			{fastModeConfig{ResetCreditThreshold: 1, Mode: "auto", ThresholdUSD: 125.25}, fastModeConfig{ResetCreditThreshold: 1, Mode: "auto", ThresholdUSD: 125.25}},
			{fastModeConfig{ResetCreditThreshold: 1, Mode: "auto", ThresholdUSD: maxFastModeThresholdUSD}, fastModeConfig{ResetCreditThreshold: 1, Mode: "auto", ThresholdUSD: maxFastModeThresholdUSD}},
		}
		for _, tc := range validCases {
			got, err := validateFastModeConfig(tc.in)
			if err != nil {
				t.Fatalf("validateFastModeConfig(%+v) failed: %v", tc.in, err)
			}
			if got != tc.want {
				t.Errorf("validateFastModeConfig(%+v) = %+v, want %+v", tc.in, got, tc.want)
			}
		}

		invalidCases := []fastModeConfig{
			{ResetCreditThreshold: 1, Mode: "", ThresholdUSD: 100},
			{ResetCreditThreshold: 1, Mode: "manual", ThresholdUSD: 100},
			{ResetCreditThreshold: 1, Mode: "auto", ThresholdUSD: -0.01},
			{ResetCreditThreshold: 1, Mode: "auto", ThresholdUSD: -10},
			{ResetCreditThreshold: 1, Mode: "auto", ThresholdUSD: math.NaN()},
			{ResetCreditThreshold: 1, Mode: "auto", ThresholdUSD: math.Inf(1)},
			{ResetCreditThreshold: 1, Mode: "auto", ThresholdUSD: 10.123},
			{ResetCreditThreshold: 1, Mode: "auto", ThresholdUSD: maxFastModeThresholdUSD + 1},
		}
		for _, tc := range invalidCases {
			if _, err := validateFastModeConfig(tc); err == nil {
				t.Errorf("validateFastModeConfig(%+v) succeeded, want error", tc)
			}
		}
	})

	t.Run("atomic_persistence_and_startup_validation", func(t *testing.T) {
		cfgPath := filepath.Join(t.TempDir(), "nested", "fast-mode.json")

		store, err := openStores(config{fastModeConfigFile: cfgPath})
		if err != nil {
			t.Fatalf("openStores missing file failed: %v", err)
		}
		if got := store.fastMode.Get(); got != defaultFastModeConfig() {
			t.Fatalf("default store = %+v, want %+v", got, defaultFastModeConfig())
		}

		want := fastModeConfig{ResetCreditThreshold: 1, Mode: fastModePolicyAlwaysOn, ThresholdUSD: 175.5}
		if _, err := store.fastMode.Apply(fullFastModeInput(want)); err != nil {
			t.Fatalf("store.Save failed: %v", err)
		}

		reloaded, err := openStores(config{fastModeConfigFile: cfgPath})
		if err != nil {
			t.Fatalf("reload store failed: %v", err)
		}
		if got := reloaded.fastMode.Get(); got != want {
			t.Fatalf("reloaded store = %+v, want %+v", got, want)
		}

		if err := os.WriteFile(cfgPath, []byte(`{"mode":"auto","threshold_usd":77}`), 0600); err != nil {
			t.Fatal(err)
		}
		legacy, err := openStores(config{fastModeConfigFile: cfgPath})
		if err != nil || legacy.fastMode.Get().ResetCreditThreshold != 1 || legacy.fastMode.Get().ThresholdUSD != 77 {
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
			if _, err := failingStore.fastMode.Apply(fullFastModeInput(fastModeConfig{ResetCreditThreshold: 1, Mode: fastModePolicyAlwaysOff, ThresholdUSD: 25})); err == nil {
				t.Error("expected disk Save failure when parent path is a file")
			} else if failingStore.fastMode.Get() != defaultFastModeConfig() {
				t.Errorf("in-memory config mutated after failed Save: %+v", failingStore.fastMode.Get())
			}
		}
	})
}

func TestLoadConfigFastModeFile(t *testing.T) {
	t.Setenv("GPT_LOAD_BASE_URL", "https://gpt-load.example.com")
	t.Setenv("GPT_LOAD_AUTH_KEY", "admin-key")
	t.Setenv("VIEWER_PASSWORD", "viewer-pass")
	t.Setenv("SESSION_SECRET", strings.Repeat("s", 32))
	t.Setenv("FAST_MODE_CONFIG_FILE", "  /data/fast-mode.json  ")

	cfg, err := loadConfig()
	if err != nil {
		t.Fatalf("loadConfig failed: %v", err)
	}
	if cfg.fastModeConfigFile != "/data/fast-mode.json" {
		t.Fatalf("fastModeConfigFile = %q, want /data/fast-mode.json", cfg.fastModeConfigFile)
	}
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
		got, err := inspectGroupFastMode(overrides, []string{"gpt-6-luna", "gpt-6.2-sol"})
		if err != nil {
			t.Fatal(err)
		}
		if want == fastModeStateOff && strings.Count(string(overrides["parameter_overrides"]), `"/service_tier"`) != 2 {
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
	if _, err := store.fastMode.Apply(fullFastModeInput(fastModeConfig{ResetCreditThreshold: 1, Mode: fastModePolicyAlwaysOn, ThresholdUSD: 100})); err != nil {
		t.Fatal(err)
	}
	if err := adjuster.RunOnce(context.Background()); err != nil {
		t.Fatalf("always_on RunOnce failed: %v", err)
	}
	checkState(fastModeStateOn)

	// Re-aligns if upstream drifted to off manually.
	mu.Lock()
	overrides = map[string]json.RawMessage{}
	mu.Unlock()
	if err := adjuster.RunOnce(context.Background()); err != nil {
		t.Fatalf("always_on drift repair failed: %v", err)
	}
	checkState(fastModeStateOn)

	// 2. always_off forces off even when quota is $500 or uncomputable.
	mu.Lock()
	usageErr = false
	utilization = 0.05
	costNano = "500000000000"
	mu.Unlock()
	if _, err := store.fastMode.Apply(fullFastModeInput(fastModeConfig{ResetCreditThreshold: 1, Mode: fastModePolicyAlwaysOff, ThresholdUSD: 100})); err != nil {
		t.Fatal(err)
	}
	if err := adjuster.RunOnce(context.Background()); err != nil {
		t.Fatalf("always_off RunOnce failed: %v", err)
	}
	checkState(fastModeStateOff)

	// 3. auto with custom threshold ($150.25): == 150.25 keeps off, > 150.25 turns on, == 150.25 keeps on, < 150.25 turns off.
	mu.Lock()
	costNano = "150250000000" // exact $150.25
	mu.Unlock()
	if _, err := store.fastMode.Apply(fullFastModeInput(fastModeConfig{ResetCreditThreshold: 1, Mode: fastModePolicyAuto, ThresholdUSD: 150.25})); err != nil {
		t.Fatal(err)
	}
	if err := adjuster.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	checkState(fastModeStateOff)

	mu.Lock()
	costNano = "150260000000" // $150.26 > $150.25
	mu.Unlock()
	if err := adjuster.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	checkState(fastModeStateOn)

	mu.Lock()
	costNano = "150250000000" // exact $150.25 keeps on
	mu.Unlock()
	if err := adjuster.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	checkState(fastModeStateOn)

	mu.Lock()
	costNano = "150240000000" // $150.24 < $150.25 turns off
	mu.Unlock()
	if err := adjuster.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	checkState(fastModeStateOff)

	// auto with $0 threshold turns on whenever safeUSD > $0.
	if _, err := store.fastMode.Apply(fullFastModeInput(fastModeConfig{ResetCreditThreshold: 1, Mode: fastModePolicyAuto, ThresholdUSD: 0})); err != nil {
		t.Fatal(err)
	}
	if err := adjuster.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	checkState(fastModeStateOn)

	cfg := defaultFastModeConfig()
	cfg.Mode = fastModePolicyResetCredits
	if _, err := store.fastMode.Apply(fullFastModeInput(cfg)); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ credits, want string }{
		{"null", fastModeStateOn}, {"0", fastModeStateOff}, {"null", fastModeStateOff},
		{"1", fastModeStateOn}, {"2", fastModeStateOn},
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
		}, func() time.Time { return now }).handler()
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
		}, func() time.Time { return now }).handler()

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
			resp.FastMode.Mode != fastModePolicyAuto || resp.FastMode.State != fastModeStateOff ||
			resp.FastMode.ThresholdUSD != 150 || !resp.FastMode.Writable {
			t.Fatalf("auto($150) unexpected response: code=%d resp=%+v", code, resp)
		}

		code, resp = putFastMode(`{"mode":"reset_credits","reset_credit_threshold":3}`)
		if code != http.StatusOK || resp.FastMode == nil || resp.FastMode.TotalResetCredits == nil ||
			*resp.FastMode.TotalResetCredits != 2 || resp.FastMode.State != fastModeStateOff ||
			resp.FastMode.ResetCreditThreshold != 3 || resp.FastMode.ThresholdUSD != 150 {
			t.Fatalf("reset credits: code=%d resp=%+v", code, resp)
		}

		// 2. Switch to always_on (omitting threshold_usd) -> preserves $150, turns on without credential/usage calls!
		credsBefore := credCalls.Load()
		usageBefore := usageCalls.Load()
		code, resp = putFastMode(`{"mode":"always_on"}`)
		if code != http.StatusOK || resp.SyncError != "" || resp.FastMode == nil ||
			resp.FastMode.Mode != fastModePolicyAlwaysOn || resp.FastMode.State != fastModeStateOn ||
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
		if got := reloaded.fastMode.Get(); got != (fastModeConfig{ResetCreditThreshold: 3, Mode: fastModePolicyAlwaysOn, ThresholdUSD: 150}) {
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
		if reloaded2, err := openStores(config{fastModeConfigFile: cfgPath}); err != nil || reloaded2.fastMode.Get().Mode != fastModePolicyAlwaysOff {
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
		if dash.Quota.Data == nil || dash.Quota.Data.FastMode == nil || dash.Quota.Data.FastMode.Mode != fastModePolicyAlwaysOff || !dash.Quota.Data.FastMode.Writable {
			t.Fatalf("unexpected dashboard fast_mode after failed sync: %+v", dash.Quota.Data)
		}
	})
}

func TestFastModeSavesCannotApplyOutOfOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started, release := make(chan struct{}), make(chan struct{})
		var mu sync.Mutex
		settings := "{}"
		transport := creditTransport(func(req *http.Request) (*http.Response, error) {
			switch req.URL.Path {
			case "/api/modern/groups":
				return creditData(`{"items":[{"id":1,"enabled":true,"connection_type":"subscription","model_names":["astra"]}]}`)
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
				return creditData(settings)
			default:
				t.Errorf("unexpected path %s", req.URL.Path)
				return creditResponse(404, "")
			}
		})
		a := testApp(t, config{autoWeightEnabled: true, password: "viewer"}, time.Now)
		a.subscriptions.upstream = gptload.New("https://upstream.test", "admin", transport)
		h := a.handler()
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
		client := gptload.New("https://upstream.test", "admin", creditTransport(func(req *http.Request) (*http.Response, error) {
			switch req.URL.Path {
			case "/api/modern/groups":
				return creditData(`{"items":[{"id":1,"enabled":true,"connection_type":"subscription","model_names":["astra"]}]}`)
			case "/api/modern/groups/1/credentials":
				credits := 2
				if reads.Add(1) == 1 {
					credits = 0
					close(started)
					<-release
				}
				return creditData(fmt.Sprintf(`{"items":[{"credential_id":1,"observation":{"snapshot":{"reset_credits_available":%d}}}]}`, credits))
			case "/api/groups/1/settings":
				if req.Method == "PUT" {
					raw, err := io.ReadAll(req.Body)
					if err != nil {
						return nil, err
					}
					settings = string(raw)
				}
				return creditData(settings)
			default:
				t.Errorf("unexpected path %s", req.URL.Path)
				return creditResponse(404, "")
			}
		}))
		manager := newSubscriptionManager(client, testStores(t).fastMode, true, time.Hour, time.Now)
		done := make(chan error, 1)
		go func() { done <- manager.RunOnce(t.Context()) }()
		<-started
		result, err := manager.UpdateFastMode(t.Context(), fastModeInput{Mode: strPtr("reset_credits")})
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
		client := gptload.New("https://upstream.test", "admin", creditTransport(func(req *http.Request) (*http.Response, error) {
			close(started)
			<-release
			return creditData(`{"items":[]}`)
		}))
		store := testStores(t).fastMode
		manager := newSubscriptionManager(client, store, true, time.Hour, time.Now)
		go func() { _, _ = manager.UpdateFastMode(t.Context(), fastModeInput{Mode: strPtr("always_on")}) }()
		<-started
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		result, err := manager.UpdateFastMode(ctx, fastModeInput{Mode: strPtr("always_off")})
		close(release)
		synctest.Wait()
		if err != nil || result.FastMode == nil || result.FastMode.State != "unknown" || store.Get().Mode != "always_off" || result.SyncError == "" {
			t.Fatalf("commit should survive sync deadline: %+v %v", result, err)
		}
		if manager.Status().FastModeError != result.SyncError {
			t.Fatalf("older result erased latest sync error: %+v", manager.Status())
		}
	})
}

//go:build browser

package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"gpt-load-monitor/internal/detection"
	"gpt-load-monitor/internal/gptload"
)

// Exercise the embedded page, login, JSON handlers and projections together.
// Only the upstream service and the fingerprint probe are simulated.
func TestBrowser(t *testing.T) {
	now := time.Date(2026, 12, 29, 6, 30, 0, 0, time.UTC)
	start := func(writable bool) string {
		up := httptest.NewServer(browserUpstream(t, now))
		t.Cleanup(up.Close)
		cfg := config{
			baseURL: up.URL, upstreamKey: "synthetic-admin", modelDetectEndpointURL: up.URL,
			password: "viewer", sessionKey: strings.Repeat("s", 32), autoWeightEnabled: writable,
			monthlyPrices: map[string]float64{"plus": 20},
		}
		if !writable {
			cfg.modelDetectConfigFile = savedDetectionFile(t)
		}
		a := testApp(t, cfg, func() time.Time { return now })
		a.modelDetect.useProbe(func(_ context.Context, req detection.Request) (detection.Result, string, error) {
			return scoredResult(req.Model, "Synthetic", .9), "test-bank", nil
		})
		t.Cleanup(a.modelDetect.Wait)
		server := httptest.NewServer(a.handler(t.Context()))
		t.Cleanup(server.Close)
		return server.URL
	}
	cmd := exec.CommandContext(t.Context(), "node", "--test", "web/tests/browser.mjs")
	cmd.Env = append(os.Environ(),
		"DASHBOARD_TEST_WRITABLE="+start(true), "DASHBOARD_TEST_READONLY="+start(false),
		"DASHBOARD_TEST_NOW_MS="+strconv.FormatInt(now.UnixMilli(), 10),
	)
	output, err := cmd.CombinedOutput()
	t.Logf("\n%s", output)
	if err != nil {
		t.Fatal(err)
	}
}

func browserUpstream(t *testing.T, now time.Time) http.Handler {
	keys := newFakeAccessKeyUpstream()
	keys.keys = []gptload.AccessKey{
		{ID: 1, Name: "First <sample>", Status: "active"},
		{ID: 7, Name: modelDetectAccessKeyName, Status: "disabled"},
	}
	keys.plaintext[7] = "synthetic-probe"
	keyHandler := keys.handler()
	var rankings []string
	for i := 1; i <= maxCacheModels+2; i++ {
		rankings = append(rankings, fmt.Sprintf(`{"model":"m%d","request_count":1}`, i))
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var data string
		switch r.URL.Path {
		case "/api/health":
			data = `{"version":"test","groups":[]}`
		case "/api/home":
			data = `{"concurrency":{"current":1,"limit":5}}`
		case "/api/modern/groups":
			data = `{"items":[{"id":1,"enabled":true,"connection_type":"subscription","channel_id":"codex","model_names":["test-sol"]}]}`
		case "/api/modern/groups/1/credentials":
			data = fmt.Sprintf(`{"items":[{"credential_id":5,"configured_status":"active","effective_status":"available",
				"observation":{"state":"fresh","observed_at_ms":%d,"snapshot":{"plan_summary":{"name":"Plus"},"quota_windows":[
				{"unit":"percent","scope":"account","window_seconds":604800,"reset_at_ms":%d,"utilization":0.1}]}}}]}`,
				now.UnixMilli(), now.Add(6*24*time.Hour).UnixMilli())
		case "/api/groups/1/settings":
			data = `{"overrides":{}}`
		case "/api/logs":
			data = `{"items":[{"upstream_model":"m1","client_model":"alias","duration_ms":1000,"output_tokens":"50"}]}`
		case "/api/usage":
			q := r.URL.Query()
			from, _ := strconv.ParseInt(q.Get("from_ms"), 10, 64)
			cost := "1000000000"
			switch q.Get("access_key_id") {
			case "1":
				cost = "9007199254740992"
			case "7":
				cost = "9007199254740993"
			}
			data = fmt.Sprintf(`{"bucket_width_ms":3600000,
				"summary":{"request_count":15,"success_count":15,"estimated_cost_nano_usd":"%s","uncached_input_tokens":5,"cache_read_tokens":5},
				"series":[{"bucket_start_ms":%d,"request_count":15,"total_tokens":20,"estimated_cost_nano_usd":"%s","uncached_input_tokens":5,"cache_read_tokens":5}],
				"distributions":{"model":{"requests":{"items":[%s]}}}}`, cost, from, cost, strings.Join(rankings, ","))
		default:
			if strings.HasPrefix(r.URL.Path, "/api/access-keys") {
				keyHandler.ServeHTTP(w, r)
				return
			}
			t.Errorf("unexpected upstream call: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		fmt.Fprintf(w, `{"code":0,"data":%s}`, data)
	})
}

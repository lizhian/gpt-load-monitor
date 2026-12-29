package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gpt-load-monitor/internal/period"
	"gpt-load-monitor/internal/usage"
)

func TestModelCacheRates(t *testing.T) {
	var calls, active atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if active.Add(1) > 2 {
			t.Error("more than two model usage queries in flight")
		}
		defer active.Add(-1)
		time.Sleep(10 * time.Millisecond)
		if r.URL.Path != "/api/usage" || r.Header.Get("Authorization") != "Bearer test" {
			t.Errorf("unexpected upstream request: %s", r.URL)
		}
		var summary string
		switch r.URL.Query().Get("upstream_model") {
		case "model+a":
			summary = `{"uncached_input_tokens":20,"cache_read_tokens":60,"cache_write_5m_tokens":10,"cache_write_1h_tokens":5,"cache_write_unknown_tokens":5}`
		case "model-b":
			summary = `{"uncached_input_tokens":80}`
		case "empty":
			summary = `{"output_tokens":10}`
		case "broken":
			http.Error(w, "private upstream details", http.StatusBadGateway)
			return
		default:
			t.Errorf("unexpected upstream filter: %s", r.URL)
			return
		}
		fmt.Fprintf(w, `{"code":0,"data":{"summary":%s}}`, summary)
	}))
	defer upstream.Close()

	var clock atomic.Int64
	beforeMidnight := time.Date(2026, 11, 30, 23, 59, 30, 0, period.Beijing)
	clock.Store(beforeMidnight.UnixMilli())
	a := testApp(t, config{baseURL: upstream.URL, upstreamKey: "test", password: "viewer", sessionKey: strings.Repeat("k", 32)}, func() time.Time {
		return time.UnixMilli(clock.Load())
	})
	handler := a.handler()
	cookie := loginCookie(t, handler, "viewer")
	get := func(query string, authenticated bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/api/model-cache-rates?"+query, nil)
		if authenticated {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	if w := get("range=today&model=model-b", false); w.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated endpoint returned %d", w.Code)
	}
	for _, query := range []string{"range=all&model=model-b", "range=today", "range=today&model=%00", "range=today&model=%FF", "range=today&range=24h&model=model-b"} {
		if w := get(query, true); w.Code != http.StatusBadRequest {
			t.Errorf("invalid query %q returned %d", query, w.Code)
		}
	}
	if calls.Load() != 0 {
		t.Fatal("invalid or unauthenticated request reached GPT-Load")
	}

	const complete = "range=today&model=model%2Ba&model=model-b&model=empty&model=broken"
	const reordered = "range=today&model=broken&model=empty&model=model-b&model=model%2Ba&model=model-b"
	check := func(w *httptest.ResponseRecorder, span usage.Span) {
		t.Helper()
		var data modelCacheData
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &data) != nil {
			t.Errorf("invalid response: %d %s", w.Code, w.Body.String())
			return
		}
		if data.From != span.From || data.To != span.To || len(data.Items) != 4 {
			t.Errorf("unexpected batch: %+v", data)
		}
		hit, miss := 0.6, 0.0
		want := map[string]*float64{"model+a": &hit, "model-b": &miss, "empty": nil, "broken": nil}
		for _, item := range data.Items {
			rate, found := want[item.Model]
			if !found || (rate == nil) != (item.Rate == nil) || (rate != nil && *item.Rate != *rate) {
				t.Errorf("unexpected cache rate for %q: %v", item.Model, item.Rate)
			}
			delete(want, item.Model)
		}
	}

	var clients sync.WaitGroup
	for _, query := range []string{complete, reordered} {
		clients.Go(func() { check(get(query, true), selectedUsageSpan("today", beforeMidnight)) })
	}
	clients.Wait()
	if calls.Load() != 4 {
		t.Fatalf("concurrent viewers triggered %d upstream calls, want 4", calls.Load())
	}

	clock.Store(beforeMidnight.Add(10 * time.Second).UnixMilli())
	check(get(reordered, true), selectedUsageSpan("today", beforeMidnight))
	if calls.Load() != 4 {
		t.Fatal("a fresh cached batch was queried again")
	}

	afterMidnight := beforeMidnight.Add(time.Minute)
	clock.Store(afterMidnight.UnixMilli())
	check(get(complete, true), selectedUsageSpan("today", afterMidnight))
	if calls.Load() != 8 {
		t.Fatal("yesterday's batch was reused after midnight")
	}

	expired := afterMidnight.Add(modelCacheTTL)
	clock.Store(expired.UnixMilli())
	check(get(complete, true), selectedUsageSpan("today", expired))
	if calls.Load() != 12 {
		t.Fatal("an expired batch was reused")
	}
}

func TestModelCacheTimeoutDoesNotHoldDashboard(t *testing.T) {
	slowStarted := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data := "{}"
		switch r.URL.Path {
		case "/api/usage":
			switch r.URL.Query().Get("upstream_model") {
			case "slow":
				close(slowStarted)
				<-r.Context().Done()
				return
			case "fast":
				data = `{"summary":{"cache_read_tokens":50,"uncached_input_tokens":50}}`
			case "":
				data = `{"distributions":{"model":{"requests":{"items":[{"model":"fast"},{"model":"slow"}]}}}}`
			}
		case "/api/access-keys/options":
			data = "[]"
		}
		fmt.Fprintf(w, `{"code":0,"data":%s}`, data)
	}))
	defer upstream.Close()
	a := testApp(t, config{baseURL: upstream.URL, upstreamKey: "test", password: "viewer", sessionKey: strings.Repeat("k", 32)}, time.Now)
	handler := a.handler()
	cookie := loginCookie(t, handler, "viewer")
	get := func(path string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.AddCookie(cookie)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}

	modelResponse := make(chan *httptest.ResponseRecorder, 1)
	go func() { modelResponse <- get("/api/model-cache-rates?range=24h&model=slow&model=fast") }()
	select {
	case <-slowStarted:
	case <-time.After(modelCacheTimeout):
		t.Fatal("slow upstream query never started")
	}
	dashboard := make(chan *httptest.ResponseRecorder, 1)
	go func() { dashboard <- get("/api/dashboard?range=24h") }()
	select {
	case w := <-dashboard:
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"model":"slow"`) {
			t.Errorf("dashboard response missing model rankings: %d %s", w.Code, w.Body.String())
		}
	case <-modelResponse:
		t.Fatal("model cache query finished before the dashboard")
	case <-time.After(modelCacheTimeout):
		t.Fatal("dashboard did not finish while model cache query was pending")
	}
	select {
	case w := <-modelResponse:
		var data modelCacheData
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &data) != nil || len(data.Items) != 2 ||
			data.Items[0].Rate == nil || *data.Items[0].Rate != 0.5 || data.Items[1].Rate != nil {
			t.Errorf("expected partial data after timeout: %d %s", w.Code, w.Body.String())
		}
	case <-time.After(modelCacheTimeout + time.Second):
		t.Fatal("slow query did not time out")
	}
}

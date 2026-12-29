package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"gpt-load-monitor/internal/detection"
	"gpt-load-monitor/internal/fingerprint"
	"gpt-load-monitor/internal/gptload"
	"gpt-load-monitor/internal/period"
)

type fakeAccessKeyUpstream struct {
	mu                 sync.Mutex
	keys               []gptload.AccessKey
	nextID             int64
	plaintext          map[int64]string
	actions            []string
	createBodies       []map[string]any
	updateBodies       []map[string]any
	disableFailCount   int
	createIdempHeaders []string
}

func newFakeAccessKeyUpstream() *fakeAccessKeyUpstream {
	return &fakeAccessKeyUpstream{
		nextID:    10,
		plaintext: make(map[int64]string),
	}
}

var uuidV4Pattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func (f *fakeAccessKeyUpstream) server(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(f.handler())
	t.Cleanup(srv.Close)
	return srv
}

func (f *fakeAccessKeyUpstream) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		writeOK := func(data any) {
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": data})
		}
		f.mu.Lock()
		defer f.mu.Unlock()

		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/access-keys/options":
			f.actions = append(f.actions, "list")
			out := make([]gptload.AccessKey, len(f.keys))
			copy(out, f.keys)
			writeOK(out)

		case r.Method == http.MethodPost && r.URL.Path == "/api/access-keys":
			f.actions = append(f.actions, "create")
			idempKey := r.Header.Get("Idempotency-Key")
			f.createIdempHeaders = append(f.createIdempHeaders, idempKey)
			if !uuidV4Pattern.MatchString(idempKey) {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 1, "error_code": "INVALID_IDEMPOTENCY_KEY", "message": "idempotency key must be a canonical lowercase UUID v4"})
				return
			}
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.createBodies = append(f.createBodies, body)
			id := f.nextID
			f.nextID++
			name, _ := body["name"].(string)
			status, _ := body["status"].(string)
			f.keys = append(f.keys, gptload.AccessKey{ID: id, Name: name, Status: status})
			f.plaintext[id] = fmt.Sprintf("sk-gl-secret-plaintext-%d", id)
			writeOK(map[string]any{"id": id, "status": status, "key": f.plaintext[id]})

		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/api/access-keys/"):
			idStr := strings.TrimPrefix(r.URL.Path, "/api/access-keys/")
			var id int64
			_, _ = fmt.Sscanf(idStr, "%d", &id)
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.updateBodies = append(f.updateBodies, body)
			status, _ := body["status"].(string)
			f.actions = append(f.actions, "update:"+status)
			if status == "disabled" && f.disableFailCount > 0 {
				f.disableFailCount--
				w.WriteHeader(http.StatusBadGateway)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 1, "message": "boom"})
				return
			}
			for i := range f.keys {
				if f.keys[i].ID == id {
					f.keys[i].Status = status
				}
			}
			writeOK(map[string]any{"id": id, "status": status})

		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/reveal"):
			trimmed := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/access-keys/"), "/reveal")
			var id int64
			_, _ = fmt.Sscanf(trimmed, "%d", &id)
			f.actions = append(f.actions, "reveal")
			writeOK(map[string]any{"id": id, "key": f.plaintext[id]})

		default:
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 1, "message": "not found"})
		}
	})
}

func scoredResult(model, name string, prob float64) detection.Result {
	return detection.Result{Decision: "scored", Prediction: model, PredictionName: name, FamilyName: "Family",
		Probability: ptr(prob), UsableSamples: 3, TotalSamples: 3,
		Candidates: []detection.Candidate{{Model: model, DisplayName: name, Score: 3.5, Probability: ptr(prob)}},
	}
}

func (r *modelDetectRunner) useProbe(probe fingerprint.Probe) {
	r.prepare = func(context.Context) (fingerprint.Probe, error) { return probe, nil }
}

func runManualDetection(t *testing.T, runner *modelDetectRunner, ctx context.Context) {
	t.Helper()
	if _, err := runner.StartManualRun(ctx); err != nil {
		t.Fatal(err)
	}
	runner.Wait()
}

func TestModelDetectAccessKeyLifecycle(t *testing.T) {
	fake := newFakeAccessKeyUpstream()
	srv := fake.server(t)
	cfgPath := filepath.Join(t.TempDir(), "model-detect.json")
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, period.Beijing)

	cfg := config{modelDetectEndpointURL: "http://gpt-load:3001", modelDetectConfigFile: cfgPath, autoWeightEnabled: true}
	stores, err := openStores(cfg)
	if err != nil {
		t.Fatalf("openStores: %v", err)
	}
	runner := newModelDetectRunner(gptload.New(srv.URL, "admin-key", nil), cfg, stores.modelDetect, func() time.Time { return now })
	runner.key.disableRetryDelay = 0

	var seenKey string
	var seenBaseURL string
	var seenAPI string
	runner.useProbe(func(_ context.Context, cfg detection.Request) (detection.Result, string, error) {
		seenKey = cfg.APIKey
		seenBaseURL = cfg.BaseURL
		seenAPI = cfg.API
		return scoredResult("claude-opus-4-6", "Claude Opus 4.6", 0.85), "2026-12-14", nil
	})

	if _, err := runner.SaveConfig(modelDetectConfigInput{
		Enabled:  ptr(true),
		ModelID:  ptr("claude-opus-4-6"),
		Protocol: ptr("auto"),
	}); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}

	runManualDetection(t, runner, context.Background())

	if seenKey != "sk-gl-secret-plaintext-10" {
		t.Fatalf("probe saw key %q, want revealed plaintext", seenKey)
	}
	if seenBaseURL != "http://gpt-load:3001" {
		t.Fatalf("probe base URL = %q, want http://gpt-load:3001", seenBaseURL)
	}
	if seenAPI != "messages" {
		t.Fatalf("probe API = %q, want messages", seenAPI)
	}

	wantActions := []string{"list", "create", "update:active", "reveal", "update:disabled"}
	if !slices.Equal(fake.actions, wantActions) {
		t.Fatalf("actions = %v, want %v", fake.actions, wantActions)
	}
	if len(fake.createIdempHeaders) != 1 || !uuidV4Pattern.MatchString(fake.createIdempHeaders[0]) {
		t.Fatalf("expected canonical lowercase UUID v4 Idempotency-Key header on create, got %v", fake.createIdempHeaders)
	}
	createBody := fake.createBodies[0]
	if createBody["status"] != "disabled" || createBody["name"] != modelDetectAccessKeyName {
		t.Fatalf("unexpected create body: %#v", createBody)
	}
	createFilters := createBody["filters"].(map[string]any)
	if models := createFilters["models"].([]any); len(models) != 1 || models[0] != "claude-opus-4-6" {
		t.Fatalf("unexpected create filters.models: %#v", models)
	}

	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read persisted file: %v", err)
	}
	if strings.Contains(string(raw), "sk-gl-secret-plaintext") {
		t.Fatalf("persisted JSON leaked plaintext key: %s", string(raw))
	}
	status := runner.Status()
	if status.AccessKeyStatus != "disabled" || status.KeyError != "" || status.BankBuiltAt != "2026-12-14" {
		t.Fatalf("unexpected status after success: %+v", status)
	}

	// Cancel the actual probe context. Cleanup still needs a live context.
	fake.actions = nil
	probeCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	runner.useProbe(func(ctx context.Context, _ detection.Request) (detection.Result, string, error) {
		cancel()
		return detection.Result{}, "", ctx.Err()
	})
	runManualDetection(t, runner, probeCtx)
	if !slices.Equal(fake.actions, []string{"list", "update:active", "reveal", "update:disabled"}) {
		t.Fatalf("actions after probe error = %v", fake.actions)
	}
	if got := runner.Status(); got.AccessKeyStatus != "disabled" || got.Error == "" {
		t.Fatalf("expected disabled key and status error after probe error, got %+v", got)
	}

	// Disable failure retries 3 times and sets key_error.
	fake.actions = nil
	fake.disableFailCount = 3
	runner.useProbe(func(_ context.Context, _ detection.Request) (detection.Result, string, error) {
		return scoredResult("claude-opus-4-6", "Claude Opus 4.6", 0.9), "2026-12-14", nil
	})
	runManualDetection(t, runner, context.Background())
	disableCalls := 0
	for _, a := range fake.actions {
		if a == "update:disabled" {
			disableCalls++
		}
	}
	if disableCalls != 3 {
		t.Fatalf("disable calls = %d, want 3 (actions=%v)", disableCalls, fake.actions)
	}
	if got := runner.Status(); got.AccessKeyStatus != "active" || !strings.Contains(got.KeyError, "重试 3 次") {
		t.Fatalf("expected active key alert after 3 failed disables, got %+v", got)
	}

	// Startup safeguard disables leftover active key.
	fake.actions = nil
	fake.disableFailCount = 0
	runner.key.ensureDisabled(context.Background())
	if !slices.Equal(fake.actions, []string{"list", "update:disabled"}) {
		t.Fatalf("startup safeguard actions = %v", fake.actions)
	}
	if got := runner.Status(); got.AccessKeyStatus != "disabled" || got.KeyError != "" {
		t.Fatalf("expected clean disabled state after startup safeguard, got %+v", got)
	}
}

func TestModelDetectSchedule(t *testing.T) {
	t.Run("BeijingWindowBoundaries", func(t *testing.T) {
		cases := []struct {
			hour, min int
			wantIn    bool
		}{
			{7, 59, false},
			{8, 0, true},
			{20, 59, true},
			{21, 0, false},
			{23, 30, false},
		}
		for _, tc := range cases {
			ts := time.Date(2026, 12, 21, tc.hour, tc.min, 0, 0, period.Beijing)
			if got := detection.InWindow(ts); got != tc.wantIn {
				t.Errorf("%02d:%02d detection.InWindow = %v, want %v", tc.hour, tc.min, got, tc.wantIn)
			}
		}

		early := time.Date(2026, 12, 21, 7, 59, 0, 0, period.Beijing)
		wantToday8 := time.Date(2026, 12, 21, 8, 0, 0, 0, period.Beijing)
		if got := detection.NextTime(early, time.Time{}, 30*time.Minute); !got.Equal(wantToday8) {
			t.Fatalf("early next = %v, want %v", got, wantToday8)
		}
		late := time.Date(2026, 12, 21, 21, 0, 0, 0, period.Beijing)
		wantNext8 := time.Date(2026, 12, 22, 8, 0, 0, 0, period.Beijing)
		if got := detection.NextTime(late, time.Time{}, 30*time.Minute); !got.Equal(wantNext8) {
			t.Fatalf("late next = %v, want %v", got, wantNext8)
		}
		mid := time.Date(2026, 12, 21, 10, 0, 0, 0, period.Beijing)
		lastRecent := time.Date(2026, 12, 21, 9, 45, 0, 0, period.Beijing)
		if got := detection.NextTime(mid, lastRecent, 30*time.Minute); !got.Equal(lastRecent.Add(30 * time.Minute)) {
			t.Fatalf("resume next = %v, want %v", got, lastRecent.Add(30*time.Minute))
		}
		lastOld := time.Date(2026, 12, 21, 9, 0, 0, 0, period.Beijing)
		if got := detection.NextTime(mid, lastOld, 30*time.Minute); !got.Equal(mid) {
			t.Fatalf("overdue next = %v, want %v", got, mid)
		}
	})

	t.Run("SaveDoesNotRunAndManualBypassesWindowWithSingleFlight", func(t *testing.T) {
		fake := newFakeAccessKeyUpstream()
		srv := fake.server(t)
		outside := time.Date(2026, 12, 21, 22, 30, 0, 0, period.Beijing)
		cfg := config{modelDetectEndpointURL: srv.URL, autoWeightEnabled: true}
		stores, err := openStores(cfg)
		if err != nil {
			t.Fatalf("openStores: %v", err)
		}
		runner := newModelDetectRunner(gptload.New(srv.URL, "admin-key", nil), cfg, stores.modelDetect, func() time.Time { return outside })
		runner.key.disableRetryDelay = 0

		started := make(chan struct{})
		release := make(chan struct{})
		var runs atomic.Int32
		runner.useProbe(func(_ context.Context, _ detection.Request) (detection.Result, string, error) {
			runs.Add(1)
			close(started)
			<-release
			return scoredResult("gpt-5", "GPT-5", 0.8), "2026-12-14", nil
		})

		if _, err := runner.SaveConfig(modelDetectConfigInput{
			Enabled:         ptr(true),
			ModelID:         ptr("gpt-5"),
			IntervalMinutes: ptr(30),
		}); err != nil {
			t.Fatalf("SaveConfig: %v", err)
		}
		if runs.Load() != 0 {
			t.Fatalf("SaveConfig triggered unexpected probe run (%d)", runs.Load())
		}

		// Manual run succeeds outside 08:00-21:00.
		if st, err := runner.StartManualRun(t.Context()); err != nil || !st.Running {
			t.Fatalf("StartManualRun failed: status=%+v err=%v", st, err)
		}
		<-started

		// Second concurrent manual run returns errModelDetectRunning.
		if _, err := runner.StartManualRun(t.Context()); !errors.Is(err, errModelDetectRunning) {
			t.Fatalf("concurrent StartManualRun err = %v, want errModelDetectRunning", err)
		}
		close(release)

		runner.Wait()
		if runner.Status().Running || runs.Load() != 1 {
			t.Fatalf("expected 1 completed run, running=%v runs=%d", runner.Status().Running, runs.Load())
		}
	})
}

func TestModelDetectConfigAndProtocol(t *testing.T) {
	cases := []struct {
		proto, model string
		want         string
	}{
		{"auto", "claude-opus-4-6", "messages"},
		{"auto", "anthropic/CLAUDE-sonnet-4", "messages"},
		{"auto", "gemini-2.5-pro", "gemini"},
		{"auto", "gpt-5.2", "responses"},
		{"auto", "custom-alias", "responses"},
		{"chat_completions", "claude-opus-4-6", "chat_completions"},
		{"responses", "gemini-2.5-pro", "responses"},
		{"messages", "gpt-5", "messages"},
		{"gemini", "gpt-5", "gemini"},
	}
	for _, tc := range cases {
		if got := detection.ResolveProtocol(tc.proto, tc.model); got != tc.want {
			t.Errorf("detection.ResolveProtocol(%q, %q) = %q, want %q", tc.proto, tc.model, got, tc.want)
		}
	}

	// Config validation edge cases.
	for _, bad := range []detection.Config{
		{Enabled: true, ModelID: " ", IntervalMinutes: 30, Protocol: "auto"},
		{Enabled: false, ModelID: "gpt-5", IntervalMinutes: 0, Protocol: "auto"},
		{Enabled: false, ModelID: "gpt-5", IntervalMinutes: 10081, Protocol: "auto"},
		{Enabled: false, ModelID: "gpt-5", IntervalMinutes: 30, Protocol: "invalid"},
	} {
		if _, err := detection.Validate(bad); err == nil {
			t.Errorf("expected validation error for %+v", bad)
		}
	}
}

func TestModelDetectHistoryAndDrift(t *testing.T) {
	path := filepath.Join(t.TempDir(), "model-detect.json")
	store, err := openStores(config{modelDetectConfigFile: path})
	if err != nil {
		t.Fatalf("openStores: %v", err)
	}

	r1, err := store.modelDetect.AppendRecord(detection.Record{
		ID: "1", ModelID: "alias-a", Result: detection.Result{Decision: "scored", Prediction: "gpt-5", PredictionName: "GPT-5"}, FinishedAt: 1000,
	})
	if err != nil || r1.Drifted {
		t.Fatalf("r1 = %+v, err = %v", r1, err)
	}

	// Non-scored record should not trigger drift.
	rPartial, err := store.modelDetect.AppendRecord(detection.Record{
		ID: "2", ModelID: "alias-a", Result: detection.Result{Decision: "partial", Prediction: "gpt-4o", PredictionName: "GPT-4o"}, FinishedAt: 2000,
	})
	if err != nil || rPartial.Drifted {
		t.Fatalf("partial record should not drift: %+v err=%v", rPartial, err)
	}

	// Same top-1 scored model should not drift.
	rSame, err := store.modelDetect.AppendRecord(detection.Record{
		ID: "3", ModelID: "alias-a", Result: detection.Result{Decision: "scored", Prediction: "gpt-5", PredictionName: "GPT-5"}, FinishedAt: 3000,
	})
	if err != nil || rSame.Drifted {
		t.Fatalf("same model should not drift: %+v err=%v", rSame, err)
	}

	// Different top-1 scored model for same target model triggers drift.
	rDrift, err := store.modelDetect.AppendRecord(detection.Record{
		ID: "4", ModelID: "alias-a", Result: detection.Result{Decision: "scored", Prediction: "gpt-4.1", PredictionName: "GPT-4.1"}, FinishedAt: 4000,
	})
	if err != nil || !rDrift.Drifted || rDrift.PreviousPrediction != "gpt-5" {
		t.Fatalf("expected drift from gpt-5 -> gpt-4.1, got %+v err=%v", rDrift, err)
	}

	// Different target model starts fresh (no drift against alias-a).
	rOther, err := store.modelDetect.AppendRecord(detection.Record{
		ID: "5", ModelID: "alias-b", Result: detection.Result{Decision: "scored", Prediction: "claude-opus-4-6", PredictionName: "Claude Opus 4.6"}, FinishedAt: 5000,
	})
	if err != nil || rOther.Drifted {
		t.Fatalf("other target model should not drift: %+v err=%v", rOther, err)
	}

	// Append 35 more records and confirm cap at 30 + persistence reload.
	for i := 6; i <= 40; i++ {
		if _, err := store.modelDetect.AppendRecord(detection.Record{
			ID: fmt.Sprintf("%d", i), ModelID: "alias-b", Result: detection.Result{Decision: "scored", Prediction: "claude-opus-4-6"}, FinishedAt: int64(i * 1000),
		}); err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
	}
	reloaded, err := openStores(config{modelDetectConfigFile: path})
	if err != nil {
		t.Fatalf("reload store: %v", err)
	}
	hist := reloaded.modelDetect.Snapshot().History
	if len(hist) != detection.MaxHistory {
		t.Fatalf("history len = %d, want %d", len(hist), detection.MaxHistory)
	}
	if hist[0].ID != "40" || hist[len(hist)-1].ID != "11" {
		t.Fatalf("unexpected history bounds: first=%s last=%s", hist[0].ID, hist[len(hist)-1].ID)
	}
}

func TestModelDetectHTTP(t *testing.T) {
	fake := newFakeAccessKeyUpstream()
	srv := fake.server(t)
	newTestApp := func(writable bool) *app {
		cfg := config{
			addr:                   "127.0.0.1:8080",
			baseURL:                srv.URL,
			modelDetectEndpointURL: "http://gpt-load:3001",
			upstreamKey:            "admin-key",
			password:               "pw",
			sessionKey:             strings.Repeat("s", 32),
			autoWeightEnabled:      writable,
			modelDetectConfigFile:  filepath.Join(t.TempDir(), "model-detect.json"),
		}
		a := testApp(t, cfg, time.Now)
		a.modelDetect.key.disableRetryDelay = 0
		a.modelDetect.useProbe(func(_ context.Context, _ detection.Request) (detection.Result, string, error) {
			return scoredResult("gpt-5", "GPT-5", 0.91), "2026-12-14", nil
		})
		return a
	}

	// Unauthenticated 401.
	a := newTestApp(true)
	h := a.handler(t.Context())
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodGet, "/api/model-detect", ""},
		{http.MethodPut, "/api/model-detect/config", `{"model_id":"gpt-5"}`},
		{http.MethodPost, "/api/model-detect/run", ""},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s unauth status = %d, want 401", tc.method, tc.path, rec.Code)
		}
	}

	// Cross-origin CSRF rejected.
	csrfReq := httptest.NewRequest(http.MethodPost, "/api/model-detect/run", nil)
	csrfReq.Host = "monitor.example.com"
	csrfReq.Header.Set("Origin", "https://evil.example.com")
	cookie := loginCookie(t, h, "pw")
	csrfReq.AddCookie(cookie)
	csrfRec := httptest.NewRecorder()
	h.ServeHTTP(csrfRec, csrfReq)
	if csrfRec.Code != http.StatusForbidden {
		t.Fatalf("CSRF POST status = %d, want 403", csrfRec.Code)
	}

	// Readonly mode rejects mutations with 403.
	ro := newTestApp(false)
	roCookie := loginCookie(t, ro.handler(t.Context()), "pw")
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodPut, "/api/model-detect/config", `{"model_id":"gpt-5"}`},
		{http.MethodPost, "/api/model-detect/run", ""},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.AddCookie(roCookie)
		rec := httptest.NewRecorder()
		ro.handler(t.Context()).ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("readonly %s %s status = %d, want 403", tc.method, tc.path, rec.Code)
		}
	}

	// Writable flow: config -> run 202 -> poll finished -> dashboard includes model_detect.
	putReq := httptest.NewRequest(http.MethodPut, "/api/model-detect/config", strings.NewReader(`{"enabled":true,"model_id":"gpt-5","interval_minutes":15,"protocol":"auto"}`))
	putReq.AddCookie(cookie)
	putRec := httptest.NewRecorder()
	h.ServeHTTP(putRec, putReq)
	if putRec.Code != http.StatusOK {
		t.Fatalf("PUT config status = %d, body = %s", putRec.Code, putRec.Body.String())
	}

	runReq := httptest.NewRequest(http.MethodPost, "/api/model-detect/run", nil)
	runReq.AddCookie(cookie)
	runRec := httptest.NewRecorder()
	h.ServeHTTP(runRec, runReq)
	if runRec.Code != http.StatusAccepted {
		t.Fatalf("POST run status = %d, body = %s", runRec.Code, runRec.Body.String())
	}

	a.modelDetect.Wait()
	getReq := httptest.NewRequest(http.MethodGet, "/api/model-detect", nil)
	getReq.AddCookie(cookie)
	getRec := httptest.NewRecorder()
	h.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET status = %d", getRec.Code)
	}
	var finalStatus modelDetectStatus
	if err := json.Unmarshal(getRec.Body.Bytes(), &finalStatus); err != nil {
		t.Fatal(err)
	}
	if finalStatus.Running || finalStatus.Latest == nil || finalStatus.Latest.Prediction != "gpt-5" {
		t.Fatalf("unexpected final status: %+v", finalStatus)
	}

	dashReq := httptest.NewRequest(http.MethodGet, "/api/dashboard?range=24h", nil)
	dashReq.AddCookie(cookie)
	dashRec := httptest.NewRecorder()
	h.ServeHTTP(dashRec, dashReq)
	if dashRec.Code != http.StatusOK {
		t.Fatalf("GET dashboard status = %d", dashRec.Code)
	}
	var dashBody map[string]any
	if err := json.Unmarshal(dashRec.Body.Bytes(), &dashBody); err != nil {
		t.Fatalf("decode dashboard: %v", err)
	}
	if _, ok := dashBody["model_detect"]; !ok {
		t.Fatal("dashboard response missing model_detect field")
	}

	// HTML section ordering check.
	indexReq := httptest.NewRequest(http.MethodGet, "/", nil)
	indexReq.AddCookie(cookie)
	indexRec := httptest.NewRecorder()
	h.ServeHTTP(indexRec, indexReq)
	html := indexRec.Body.String()
	quotaIdx := strings.Index(html, `id="section-quota"`)
	akIdx := strings.Index(html, `id="section-access-keys"`)
	detectIdx := strings.Index(html, `id="section-model-detect"`)
	healthIdx := strings.Index(html, `id="section-health"`)
	if !(quotaIdx >= 0 && akIdx > quotaIdx && detectIdx > akIdx && healthIdx > detectIdx) {
		t.Fatalf("unexpected section order: quota=%d access-keys=%d detect=%d health=%d", quotaIdx, akIdx, detectIdx, healthIdx)
	}
}

func TestDetectDisablesKeyAfterAmbiguousActivation(t *testing.T) {
	active := false
	client := gptload.New("https://upstream.test", "admin", transportFunc(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case "/api/access-keys/options":
			return upstreamData(`[{"id":4,"name":"模型检测","status":"disabled"}]`)
		case "/api/access-keys/4":
			var payload struct{ Status string }
			if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
				return nil, err
			}
			active = payload.Status == "active"
			if active {
				return nil, errors.New("lost response")
			}
			return upstreamData(`{}`)
		default:
			t.Fatalf("unexpected API call: %s", req.URL.Path)
			return nil, nil
		}
	}))
	loader := testStores(t).modelDetect
	runner := newModelDetectRunner(client, config{autoWeightEnabled: true}, loader, time.Now)
	runner.useProbe(func(context.Context, detection.Request) (detection.Result, string, error) {
		t.Error("ambiguous activation must not run the probe")
		return detection.Result{}, "", errors.New("unexpected probe")
	})
	if _, err := runner.SaveConfig(modelDetectConfigInput{ModelID: ptr("test")}); err != nil {
		t.Fatal(err)
	}
	runManualDetection(t, runner, t.Context())
	if active || runner.Status().AccessKeyStatus != "disabled" || runner.Status().Error == "" {
		t.Fatal("uncertain activation must be followed by explicit cleanup and an error report")
	}
}

func TestDetectProbeErrorsCannotPersistPlaintext(t *testing.T) {
	dir := t.TempDir()
	fake := newFakeAccessKeyUpstream()
	srv := fake.server(t)
	cfg := config{baseURL: srv.URL, modelDetectEndpointURL: srv.URL, configFile: filepath.Join(dir, "config.json"), autoWeightEnabled: true}
	runner := testApp(t, cfg, time.Now).modelDetect
	if _, err := runner.SaveConfig(modelDetectConfigInput{ModelID: ptr("model")}); err != nil {
		t.Fatal(err)
	}
	runner.useProbe(func(_ context.Context, req detection.Request) (detection.Result, string, error) {
		return detection.Result{}, "", fmt.Errorf("failed for Bearer %s", req.APIKey)
	})
	runManualDetection(t, runner, t.Context())
	if runner.Status().Error == "" {
		t.Fatal("probe failure not reported")
	}
	runner.useProbe(func(_ context.Context, req detection.Request) (detection.Result, string, error) {
		return scoredResult(req.APIKey, req.APIKey, .9), req.APIKey, nil
	})
	runManualDetection(t, runner, t.Context())
	raw, err := os.ReadFile(cfg.configFile)
	if err != nil {
		t.Fatal(err)
	}
	status := runner.Status()
	if len(status.History) != 2 || status.Latest.Decision != "scored" {
		t.Fatal("both outcomes should be preserved")
	}
	public, err := json.Marshal(status)
	if err != nil {
		t.Fatal(err)
	}
	for _, data := range [][]byte{raw, public} {
		if strings.Contains(string(data), "sk-gl-secret-plaintext") {
			t.Error("probe leaked the managed AccessKey")
		}
	}
}

func TestDetectStartupCheckDoesNotInterruptProbe(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started, release := make(chan struct{}), make(chan struct{})
		var active atomic.Bool
		var disables atomic.Int32
		client := gptload.New("https://upstream.test", "admin", transportFunc(func(req *http.Request) (*http.Response, error) {
			switch req.URL.Path {
			case "/api/access-keys/options":
				status := "disabled"
				if active.Load() {
					status = "active"
				}
				return upstreamData(fmt.Sprintf(`[{"id":4,"name":"模型检测","status":"%s"}]`, status))
			case "/api/access-keys/4":
				var body struct{ Status string }
				if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
					return nil, err
				}
				active.Store(body.Status == "active")
				if body.Status == "disabled" {
					disables.Add(1)
				}
				return upstreamData(`{}`)
			case "/api/access-keys/4/reveal":
				return upstreamData(`{"id":4,"key":"fake-only"}`)
			default:
				t.Errorf("unexpected path %s", req.URL.Path)
				return upstreamResponse(404, "")
			}
		}))
		key := newDetectionKey(client, testStores(t).modelDetect)
		go func() {
			if err := key.withKey(t.Context(), "model", func(_ string) { close(started); <-release }); err != nil {
				t.Error(err)
			}
		}()
		<-started
		go key.ensureDisabled(t.Context())
		synctest.Wait()
		if !active.Load() {
			t.Error("startup check interrupted a live probe")
		}
		close(release)
		synctest.Wait()
		if active.Load() || disables.Load() != 1 {
			t.Errorf("unexpected cleanup: active=%t attempts=%d", active.Load(), disables.Load())
		}
	})
}

func TestOfflineBankFailureNeverUsesKeyOrPublishesPaths(t *testing.T) {
	dir := t.TempDir()
	fake := newFakeAccessKeyUpstream()
	upstream := fake.server(t)
	cfg := config{baseURL: upstream.URL, modelDetectEndpointURL: upstream.URL, autoWeightEnabled: true,
		configFile: filepath.Join(dir, "config.json"), modelDetectDataDir: filepath.Join(dir, "missing-private-bank")}
	a := testApp(t, cfg, time.Now)
	if _, err := a.modelDetect.SaveConfig(modelDetectConfigInput{ModelID: ptr("model")}); err != nil {
		t.Fatal(err)
	}
	runManualDetection(t, a.modelDetect, t.Context())
	status := a.modelDetect.Status()
	if status.Running || !strings.Contains(status.Error, "指纹库") || status.Latest == nil || status.Latest.Error != status.Error {
		t.Fatalf("missing bank failure not recorded: %+v", status)
	}
	raw, err := os.ReadFile(cfg.configFile)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(status.Error, cfg.modelDetectDataDir) || strings.Contains(string(raw), "missing-private-bank") {
		t.Error("bank directory disclosed to status or history")
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.actions) != 0 || status.AccessKeyID != 0 {
		t.Errorf("should not request a key before a detector is ready: %v", fake.actions)
	}
}

func TestDetectStartupRequiresExplicitDisabledStatus(t *testing.T) {
	for _, tc := range []struct{ name, extra, want string }{
		{"missing", "", "unknown"},
		{"unrecognized", `,"status":"private-state"`, "unknown"},
		{"disabled", `,"status":"disabled"`, "disabled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := gptload.New("https://upstream.test", "admin", transportFunc(func(r *http.Request) (*http.Response, error) {
				if r.Method != "GET" || r.URL.Path != "/api/access-keys/options" {
					t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
				}
				return upstreamData(`[{"id":7,"name":"模型检测"` + tc.extra + `}]`)
			}))
			key := newDetectionKey(client, testStores(t).modelDetect)
			key.ensureDisabled(t.Context())
			state, problem := key.status()
			if state != tc.want || (problem != "") != (state == "unknown") || strings.Contains(problem, "private") {
				t.Errorf("state=%q problem=%q", state, problem)
			}
		})
	}
}

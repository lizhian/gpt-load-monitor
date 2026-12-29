package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gpt-load-monitor/internal/detection"
)

func startService(t *testing.T, a *app) (string, func()) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := a.serve(ctx, listener); err != nil {
			t.Errorf("serve: %v", err)
		}
	}()
	stop := func() {
		t.Helper()
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("service did not stop")
		}
	}
	t.Cleanup(stop)
	return "http://" + listener.Addr().String(), stop
}

func savedDetectionFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "detection.json")
	cfg := detection.DefaultConfig()
	cfg.Enabled = true
	cfg.ModelID = "previous"
	if err := writeJSONAtomically(path, modelDetectPersisted{
		Config: cfg, AccessKeyID: 7,
		History: detection.History{{
			ModelID: cfg.ModelID, Trigger: "manual", Protocol: "responses", Result: scoredResult("previous", "Previous", .9),
			FinishedAt: time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC).UnixMilli(),
		}},
	}); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestServiceReadOnlyShutdown(t *testing.T) {
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
	defer up.Close()
	a := testApp(t, config{baseURL: up.URL, autoWeightInterval: time.Hour, modelDetectConfigFile: savedDetectionFile(t)}, time.Now)
	url, stop := startService(t, a)
	client := &http.Client{Timeout: 2 * time.Second}
	res, err := client.Get(url + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusNoContent {
		t.Fatalf("health: %s", res.Status)
	}
	stop()
	status := a.modelDetect.Status()
	if !status.Config.Enabled || status.Writable || status.Running || status.NextRunAt != 0 ||
		status.AccessKeyID != 7 || status.AccessKeyStatus != "unknown" || status.Latest == nil {
		t.Errorf("stored settings are not live status: %+v", status)
	}
	if calls.Load() != 0 {
		t.Fatalf("%d upstream calls in read-only mode", calls.Load())
	}
	if res, err := client.Get(url + "/healthz"); err == nil {
		res.Body.Close()
		t.Fatal("service kept accepting requests after shutdown")
	}
}

func TestServiceShutdownCleansAcceptedProbe(t *testing.T) {
	up := newFakeAccessKeyUpstream()
	cfg := config{baseURL: up.server(t).URL, autoWeightEnabled: true, autoWeightInterval: time.Hour, configFile: filepath.Join(t.TempDir(), "config.json"), password: "viewer", sessionKey: strings.Repeat("s", 32)}
	a := testApp(t, cfg, time.Now)
	if _, err := a.modelDetect.SaveConfig(modelDetectConfigInput{ModelID: strPtr("test")}); err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	a.modelDetect.useProbe(func(ctx context.Context, req detection.Request) (detection.Result, string, error) {
		close(started)
		<-ctx.Done()
		return detection.Result{}, "", ctx.Err()
	})
	// Force the first independent cleanup attempt to fail as well.
	up.disableFailCount = 1
	a.modelDetect.key.disableRetryDelay = 0
	url, stop := startService(t, a)
	req, err := http.NewRequest(http.MethodPost, url+"/api/model-detect/run", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(loginCookie(t, a.handler(t.Context()), cfg.password))
	client := &http.Client{Timeout: 2 * time.Second}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusAccepted {
		t.Fatalf("run: %s", res.Status)
	}
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("accepted probe did not start")
	}
	if !a.modelDetect.Status().Running {
		t.Fatal("probe canceled with the submitting HTTP request")
	}

	stop()
	up.mu.Lock()
	defer up.mu.Unlock()
	if len(up.keys) != 1 || up.keys[0].Status != "disabled" || up.disableFailCount != 0 {
		t.Fatalf("key not cleaned up before shutdown: %v", up.actions)
	}
	reopened, err := openStores(cfg)
	if err != nil {
		t.Fatal(err)
	}
	history := reopened.modelDetect.Snapshot().History
	if len(history) != 1 || history[0].Trigger != "manual" || history[0].Error != context.Canceled.Error() {
		t.Fatalf("incomplete final history: %+v", history)
	}
}

func TestServiceReturnsListenerFailure(t *testing.T) {
	a := testApp(t, config{}, time.Now)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	if err := a.serve(t.Context(), listener); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("serve: %v", err)
	}
}

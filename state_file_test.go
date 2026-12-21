package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	lmfpd "github.com/Ikaleio/dubias/sdk/go"
)

func TestUnifiedConfigFilePersistenceAndRestart(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	fake := newFakeAccessKeyUpstream()
	srv := fake.server(t)

	cfg := config{
		addr:              "127.0.0.1:8080",
		baseURL:           srv.URL,
		upstreamKey:       "admin-key",
		password:          "pw",
		sessionKey:        strings.Repeat("s", 32),
		autoWeightEnabled: true,
		configFile:        cfgPath,
	}

	app1, err := newAppChecked(cfg, time.Now)
	if err != nil {
		t.Fatalf("newAppChecked(app1): %v", err)
	}
	app1.modelDetect.disableRetryDelay = 0
	app1.modelDetect.probe = func(_ context.Context, _ lmfpd.DetectConfig) (*lmfpd.DetectResult, string, error) {
		return scoredResult("gpt-6.3-astra", "GPT-6.3 Astra", 0.92), "2026-12-14", nil
	}

	wantFast := fastModeConfig{Mode: fastModePolicyAlwaysOn, ThresholdUSD: 150.25, ResetCreditThreshold: 2}
	if err := app1.fastMode.Save(wantFast); err != nil {
		t.Fatalf("fastMode.Save: %v", err)
	}
	percent := 5
	guard := 90
	window := "both"
	minutes := 15
	if err := app1.resetCredits.store.Save(resetCreditPolicyInput{
		Mode:                    "quota",
		Percent:                 &percent,
		Window:                  &window,
		Minutes:                 &minutes,
		WeeklyResetGuardMinutes: &guard,
	}); err != nil {
		t.Fatalf("resetCredits.store.Save: %v", err)
	}
	if _, err := app1.modelDetect.SaveConfig(modelDetectConfigInput{
		Enabled:         boolPtr(true),
		ModelID:         strPtr("gpt-6.3-astra"),
		IntervalMinutes: intPtr(15),
		Protocol:        strPtr("responses"),
	}); err != nil {
		t.Fatalf("modelDetect.SaveConfig: %v", err)
	}
	if !app1.modelDetect.tryClaimRun() {
		t.Fatal("failed to claim model detect run")
	}
	app1.modelDetect.executeRun(context.Background(), "manual", app1.modelDetect.store.Snapshot().Config)

	// Only config.json should exist in dir.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "config.json" {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("expected only config.json, got %v", names)
	}

	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if strings.Contains(string(raw), "sk-gl-secret-plaintext") {
		t.Fatalf("config.json leaked plaintext key: %s", string(raw))
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("Unmarshal config.json: %v", err)
	}
	for _, key := range []string{"fast_mode", "reset_credit_policy", "model_detect"} {
		if _, ok := doc[key]; !ok {
			t.Fatalf("config.json missing section %q: %s", key, string(raw))
		}
	}

	// Simulate restart with a brand-new app reading the same config.json.
	app2, err := newAppChecked(cfg, time.Now)
	if err != nil {
		t.Fatalf("newAppChecked(app2): %v", err)
	}
	if got := app2.fastMode.Get(); got != wantFast {
		t.Fatalf("reloaded fastMode = %+v, want %+v", got, wantFast)
	}
	wantRC := resetCreditPolicy{Mode: "quota", Percent: 5, Window: "both", Minutes: 15, WeeklyResetGuardMinutes: 90}
	if got := app2.resetCredits.store.Get(); got != wantRC {
		t.Fatalf("reloaded resetCreditPolicy = %+v, want %+v", got, wantRC)
	}
	mdStatus := app2.modelDetect.Status(true)
	if !mdStatus.Config.Enabled || mdStatus.Config.ModelID != "gpt-6.3-astra" || mdStatus.Config.IntervalMinutes != 15 || mdStatus.Config.Protocol != "responses" {
		t.Fatalf("reloaded modelDetect config = %+v", mdStatus.Config)
	}
	if mdStatus.AccessKeyID != 10 || len(mdStatus.History) != 1 || mdStatus.History[0].Prediction != "gpt-6.3-astra" {
		t.Fatalf("reloaded modelDetect state = %+v", mdStatus)
	}

	// Default lmfpd cache path co-locates next to CONFIG_FILE.
	loader := newLMFPDProbeLoader(cfg.configFile, cfg.modelDetectDataCacheFile, cfg.modelDetectDataDir)
	wantCache := filepath.Join(dir, "lmfpd-data.bin")
	if loader.cacheFile != wantCache {
		t.Fatalf("loader.cacheFile = %q, want %q", loader.cacheFile, wantCache)
	}
}

func TestUnifiedConfigFileConcurrentSaves(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	cfg := config{
		addr:              "127.0.0.1:8080",
		baseURL:           "https://gpt-load.example.com",
		upstreamKey:       "k",
		password:          "pw",
		sessionKey:        strings.Repeat("s", 32),
		autoWeightEnabled: true,
		configFile:        cfgPath,
	}
	a, err := newAppChecked(cfg, time.Now)
	if err != nil {
		t.Fatalf("newAppChecked: %v", err)
	}

	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		for i := 0; i < 10; i++ {
			_ = a.fastMode.Save(fastModeConfig{Mode: fastModePolicyAuto, ThresholdUSD: float64(50 + i), ResetCreditThreshold: 1})
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 10; i++ {
			pct := i
			_ = a.resetCredits.store.Save(resetCreditPolicyInput{Mode: "quota", Percent: &pct})
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 10; i++ {
			_, _ = a.modelDetect.store.AppendRecord(modelDetectRecord{
				ID: fmt.Sprintf("rec-%d", i), ModelID: "gpt-5", Decision: "scored", Prediction: "gpt-5", FinishedAt: int64(i + 1),
			})
		}
	}()
	wg.Wait()

	reloaded, err := newAppChecked(cfg, time.Now)
	if err != nil {
		t.Fatalf("reload after concurrent saves: %v", err)
	}
	if got := reloaded.fastMode.Get().ThresholdUSD; got != 59 {
		t.Fatalf("fastMode threshold = %v, want 59", got)
	}
	if got := reloaded.resetCredits.store.Get().Percent; got != 9 {
		t.Fatalf("resetCredit percent = %v, want 9", got)
	}
	if got := len(reloaded.modelDetect.Status(true).History); got != 10 {
		t.Fatalf("modelDetect history len = %d, want 10", got)
	}
}

func TestUnifiedConfigFileOverrideAndValidation(t *testing.T) {
	dir := t.TempDir()
	unifiedPath := filepath.Join(dir, "config.json")
	fastPath := filepath.Join(dir, "fast-override.json")

	cfg := config{
		addr:               "127.0.0.1:8080",
		baseURL:            "https://gpt-load.example.com",
		upstreamKey:        "k",
		password:           "pw",
		sessionKey:         strings.Repeat("s", 32),
		autoWeightEnabled:  true,
		configFile:         unifiedPath,
		fastModeConfigFile: fastPath,
	}
	a, err := newAppChecked(cfg, time.Now)
	if err != nil {
		t.Fatalf("newAppChecked: %v", err)
	}
	if err := a.fastMode.Save(fastModeConfig{Mode: fastModePolicyAlwaysOff, ThresholdUSD: 0, ResetCreditThreshold: 1}); err != nil {
		t.Fatalf("fastMode.Save: %v", err)
	}
	pct := 2
	if err := a.resetCredits.store.Save(resetCreditPolicyInput{Mode: "quota", Percent: &pct}); err != nil {
		t.Fatalf("resetCredits.store.Save: %v", err)
	}
	if _, err := os.Stat(fastPath); err != nil {
		t.Fatalf("expected override file %s: %v", fastPath, err)
	}
	rawUnified, err := os.ReadFile(unifiedPath)
	if err != nil {
		t.Fatalf("read unified file: %v", err)
	}
	if strings.Contains(string(rawUnified), "fast_mode") || !strings.Contains(string(rawUnified), "reset_credit_policy") {
		t.Fatalf("unexpected unified file contents: %s", string(rawUnified))
	}

	// Corrupt config.json fails startup.
	badPath := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(badPath, []byte(`{"unknown_field": true}`), 0o600); err != nil {
		t.Fatalf("write bad.json: %v", err)
	}
	badCfg := cfg
	badCfg.configFile = badPath
	badCfg.fastModeConfigFile = ""
	if _, err := newAppChecked(badCfg, time.Now); err == nil {
		t.Fatal("expected error for unknown field in config.json")
	}
}

func TestLoadConfigFileEnv(t *testing.T) {
	t.Setenv("GPT_LOAD_BASE_URL", "https://gpt-load.example.com")
	t.Setenv("GPT_LOAD_AUTH_KEY", "k")
	t.Setenv("VIEWER_PASSWORD", "pw")
	t.Setenv("SESSION_SECRET", strings.Repeat("s", 32))
	t.Setenv("CONFIG_FILE", "  /data/config.json  ")
	cfg, err := loadConfig()
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if cfg.configFile != "/data/config.json" {
		t.Fatalf("configFile = %q, want /data/config.json", cfg.configFile)
	}
}

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gpt-load-monitor/internal/detection"
	"gpt-load-monitor/internal/fastmode"
	"gpt-load-monitor/internal/subscription"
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

	app1 := testApp(t, cfg, time.Now)
	app1.modelDetect.key.disableRetryDelay = 0
	app1.modelDetect.useProbe(func(_ context.Context, _ detection.Request) (detection.Result, string, error) {
		return scoredResult("gpt-6.3-astra", "GPT-6.3 Astra", 0.92), "2026-12-14", nil
	})

	wantFast := fastmode.Config{Mode: fastmode.AlwaysOn, ThresholdUSD: 150.25, ResetCreditThreshold: 2}
	if _, err := app1.subscriptions.fastMode.Apply(fullFastModeInput(wantFast)); err != nil {
		t.Fatalf("fastMode.Apply: %v", err)
	}
	percent := 5
	guard := 90
	window := "both"
	minutes := 15
	if _, err := app1.resetCredits.save(resetCreditPolicyInput{
		Mode:                    ptr("quota"),
		Percent:                 &percent,
		Window:                  &window,
		Minutes:                 &minutes,
		WeeklyResetGuardMinutes: &guard,
	}); err != nil {
		t.Fatalf("resetCredits.save: %v", err)
	}
	if _, err := app1.modelDetect.SaveConfig(modelDetectConfigInput{
		Enabled:         ptr(true),
		ModelID:         ptr("gpt-6.3-astra"),
		IntervalMinutes: ptr(15),
		Protocol:        ptr("responses"),
	}); err != nil {
		t.Fatalf("modelDetect.SaveConfig: %v", err)
	}
	runManualDetection(t, app1.modelDetect, context.Background())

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
	app2 := testApp(t, cfg, time.Now)
	if got := app2.subscriptions.fastMode.Snapshot().Value; got != wantFast {
		t.Fatalf("reloaded fastMode = %+v, want %+v", got, wantFast)
	}
	wantRC := subscription.CreditPolicy{Mode: "quota", Percent: 5, Window: "both", Minutes: 15, WeeklyResetGuardMinutes: 90}
	if got := app2.resetCredits.store.Snapshot().Value; got != wantRC {
		t.Fatalf("reloaded subscription.CreditPolicy = %+v, want %+v", got, wantRC)
	}
	mdStatus := app2.modelDetect.Status()
	if !mdStatus.Config.Enabled || mdStatus.Config.ModelID != "gpt-6.3-astra" || mdStatus.Config.IntervalMinutes != 15 || mdStatus.Config.Protocol != "responses" {
		t.Fatalf("reloaded modelDetect config = %+v", mdStatus.Config)
	}
	if mdStatus.AccessKeyID != 10 || len(mdStatus.History) != 1 || mdStatus.History[0].Prediction != "gpt-6.3-astra" {
		t.Fatalf("reloaded modelDetect state = %+v", mdStatus)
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
	a := testApp(t, cfg, time.Now)

	var wg sync.WaitGroup
	wg.Go(func() {
		for i := 0; i < 10; i++ {
			if _, err := a.subscriptions.fastMode.Apply(fastModeInput{Mode: ptr(fastmode.Auto), ThresholdUSD: ptr(exactUSD(50 + i))}); err != nil {
				t.Error(err)
			}
		}
	})
	wg.Go(func() {
		for i := 0; i < 10; i++ {
			pct := i
			if _, err := a.resetCredits.save(resetCreditPolicyInput{Mode: ptr("quota"), Percent: &pct}); err != nil {
				t.Error(err)
			}
		}
	})
	wg.Go(func() {
		for i := 0; i < 10; i++ {
			if _, err := a.modelDetect.store.AppendRecord(detection.Record{
				ID: fmt.Sprintf("rec-%d", i), ModelID: "gpt-5", Result: detection.Result{Decision: "scored", Prediction: "gpt-5"}, FinishedAt: int64(i + 1),
			}); err != nil {
				t.Error(err)
			}
		}
	})
	wg.Go(func() {
		for i := int64(1); i <= 10; i++ {
			if _, err := a.subscriptions.fastMode.Apply(fastModeInput{Mode: ptr(fastmode.ResetCredits), ResetCreditThreshold: &i}); err != nil {
				t.Error(err)
			}
		}
	})
	wg.Wait()

	reloaded := testApp(t, cfg, time.Now)
	if got := reloaded.subscriptions.fastMode.Snapshot().Value.ThresholdUSD; got != 59 {
		t.Fatalf("fastMode threshold = %v, want 59", got)
	}
	if got := reloaded.subscriptions.fastMode.Snapshot().Value.ResetCreditThreshold; got != 10 {
		t.Fatalf("fastMode credit threshold = %v, want 10", got)
	}
	if got := reloaded.resetCredits.store.Snapshot().Value.Percent; got != 9 {
		t.Fatalf("resetCredit percent = %v, want 9", got)
	}
	if got := len(reloaded.modelDetect.Status().History); got != 10 {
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
	a := testApp(t, cfg, time.Now)
	if _, err := a.subscriptions.fastMode.Apply(fullFastModeInput(fastmode.Config{Mode: fastmode.AlwaysOff, ThresholdUSD: 0, ResetCreditThreshold: 1})); err != nil {
		t.Fatalf("fastMode.Apply: %v", err)
	}
	pct := 2
	if _, err := a.resetCredits.save(resetCreditPolicyInput{Mode: ptr("quota"), Percent: &pct}); err != nil {
		t.Fatalf("resetCredits.save: %v", err)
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
	if _, err := newApp(badCfg, time.Now, nil); err == nil {
		t.Fatal("expected error for unknown field in config.json")
	}
}

func TestModelDetectHistoryOwnsNestedValues(t *testing.T) {
	stores := testStores(t)
	store := stores.modelDetect
	record := detection.Record{Result: detection.Result{
		Prediction: "model", Probability: ptr(.75),
		Candidates: []detection.Candidate{{Model: "other", Probability: ptr(.25)}},
	}}
	saved, err := store.AppendRecord(record)
	if err != nil {
		t.Fatal(err)
	}
	for _, copy := range []detection.Record{record, saved, store.Snapshot().History[0]} {
		*copy.Probability = 0
		*copy.Candidates[0].Probability = 0
		copy.Candidates[0].Model = "edited"
	}
	got := store.Snapshot().History[0]
	if *got.Probability != .75 || *got.Candidates[0].Probability != .25 || got.Candidates[0].Model != "other" {
		t.Fatalf("caller mutated stored history: %+v", got)
	}
}

func TestStateSectionCompatibility(t *testing.T) {
	for _, tc := range []struct {
		name, valid, incomplete string
		override                func(*config, string)
	}{
		{"fast_mode", `{"mode":"auto","threshold_usd":0}`, `{"mode":"auto"}`,
			func(c *config, path string) { c.fastModeConfigFile = path }},
		{"reset_credit_policy", `{"mode":"manual","percent":0,"window":"weekly","minutes":1}`, `{"mode":"manual","window":"weekly","minutes":1}`,
			func(c *config, path string) { c.resetCreditPolicyFile = path }},
		{"model_detect", `{"config":{"interval_minutes":1,"protocol":"auto"},"access_key_id":17}`, `{"access_key_id":1}`,
			func(c *config, path string) { c.modelDetectConfigFile = path }},
	} {
		for _, unified := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/unified=%t", tc.name, unified), func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "config.json")
				var cfg config
				if unified {
					cfg.configFile = path
				} else {
					tc.override(&cfg, path)
				}
				load := func(raw string) (*app, error) {
					if unified {
						raw = fmt.Sprintf(`{"%s":%s}`, tc.name, raw)
					}
					if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
						t.Fatal(err)
					}
					return newApp(cfg, time.Now, nil)
				}
				app, err := load(tc.valid)
				if err != nil {
					t.Fatalf("valid config: %v", err)
				}
				switch tc.name {
				case "fast_mode":
					if got := app.subscriptions.fastMode.Snapshot().Value; got.ThresholdUSD != 0 || got.ResetCreditThreshold != 1 {
						t.Fatalf("thresholds: %+v", got)
					}
				case "reset_credit_policy":
					if got := app.resetCredits.store.Snapshot().Value; got.Percent != 0 || got.WeeklyResetGuardMinutes != 180 {
						t.Fatalf("policy: %+v", got)
					}
				case "model_detect":
					if got := app.modelDetect.Status(); got.AccessKeyID != 17 || got.Config.IntervalMinutes != 1 {
						t.Fatalf("detection: %+v", got)
					}
				}
				for _, raw := range []string{tc.incomplete, tc.valid + " {}", `{"extra":true,` + tc.valid[1:]} {
					if _, err := load(raw); err == nil {
						t.Errorf("accepted invalid config %s", raw)
					}
				}
			})
		}
	}
}

func TestOverrideDoesNotReplaceShadowedState(t *testing.T) {
	dir := t.TempDir()
	cfg := config{configFile: filepath.Join(dir, "config.json"), fastModeConfigFile: filepath.Join(dir, "missing.json")}
	const existing = `{"fast_mode":{"mode":"always_on","threshold_usd":42}}`
	if err := os.WriteFile(cfg.configFile, []byte(existing), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := openStores(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if got := s.fastMode.Snapshot().Value; got != fastmode.DefaultConfig() {
		t.Fatalf("missing override inherited shared config: %+v", got)
	}
	if _, err := s.fastMode.Apply(fastModeInput{Mode: ptr("always_off")}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.resetCredits.Apply(resetCreditPolicyInput{Mode: ptr("quota")}); err != nil {
		t.Fatal(err)
	}
	s, err = openStores(config{configFile: cfg.configFile})
	if err != nil {
		t.Fatal(err)
	}
	if got := s.fastMode.Snapshot().Value; got.Mode != "always_on" || got.ThresholdUSD != 42 {
		t.Errorf("shadowed section changed: %+v", got)
	}
	if err := os.WriteFile(cfg.configFile, []byte(`{"fast_mode":{}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := openStores(cfg); err == nil {
		t.Fatal("accepted invalid shadowed section")
	}
}

func TestStateCommitFailureIsAtomic(t *testing.T) {
	dir := t.TempDir()
	cfg := config{configFile: filepath.Join(dir, "config.json")}
	s, err := openStores(cfg)
	if err != nil {
		t.Fatal(err)
	}
	// A directory at the destination forces rename to fail even as root.
	if err := os.Mkdir(cfg.configFile, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := s.fastMode.Apply(fastModeInput{Mode: ptr("always_off")}); err != errFastModeSave {
		t.Fatalf("Fast mode failure = %v", err)
	}
	if _, err := s.resetCredits.Apply(resetCreditPolicyInput{Mode: ptr("quota")}); err != errResetCreditSave {
		t.Fatalf("reset credit failure = %v", err)
	}
	if err := s.modelDetect.SetAccessKeyID(7); err == nil {
		t.Fatal("SetAccessKeyID succeeded")
	}
	if _, err := s.modelDetect.AppendRecord(detection.Record{ID: "failed"}); err == nil {
		t.Fatal("AppendRecord succeeded")
	}
	if s.fastMode.Snapshot().Value != fastmode.DefaultConfig() || s.resetCredits.Snapshot().Value != subscription.DefaultCreditPolicy() ||
		s.modelDetect.Snapshot().AccessKeyID != 0 || len(s.modelDetect.Snapshot().History) != 0 {
		t.Fatal("published a failed commit")
	}
	if err := os.Remove(cfg.configFile); err != nil {
		t.Fatal(err)
	}
	if err := s.modelDetect.SetAccessKeyID(8); err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 1 {
		t.Fatalf("unexpected temporary files: %v, %v", files, err)
	}
	var persisted monitorState
	if _, err := readConfigFile(cfg.configFile, &persisted); err != nil {
		t.Fatal(err)
	}
	if persisted.FastMode != nil || persisted.ResetCreditPolicy != nil || persisted.ModelDetect.AccessKeyID != 8 || len(persisted.ModelDetect.History) != 0 {
		t.Fatalf("failed write leaked into later commit: %+v", persisted)
	}
}

func TestConfigRejectsAmbiguousPolicyObjectsAndModes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	for _, tc := range []struct {
		cfg config
		raw string
	}{
		{config{configFile: path}, `{"fast_mode":{"mode":"always_on","threshold_usd":10},"fast_mode":{"mode":"always_off"}}`},
		{config{fastModeConfigFile: path}, `{"mode":"always_on","Mode":"always_off","threshold_usd":10}`},
		{config{configFile: path}, "null"},
		{config{fastModeConfigFile: path}, `{"mode":"always_on","mode":null,"threshold_usd":10}`},
		{config{configFile: path}, `{"fast_mode":{"mode":"always_on","mode":null,"threshold_usd":10}}`},
		{config{resetCreditPolicyFile: path}, `{"mode":"quota","mode":null,"percent":1,"window":"weekly","minutes":10}`},
		{config{configFile: path}, `{"reset_credit_policy":{"mode":"quota","mode":null,"percent":1,"window":"weekly","minutes":10}}`},
	} {
		if err := os.WriteFile(path, []byte(tc.raw), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := openStores(tc.cfg); err == nil {
			t.Errorf("accepted invalid config %s", tc.raw)
		}
	}
}

func TestConfigLimitsLoadedDetectionHistory(t *testing.T) {
	history := make([]detection.Record, detection.MaxHistory*10)
	for i := range history {
		history[i].ID = fmt.Sprint(i)
	}
	cfg := detection.DefaultConfig()
	loaded, err := (modelDetectFileInput{Config: &cfg, History: history}).fromFile()
	if err != nil {
		t.Fatal(err)
	}
	history[0].ID = "overwritten"
	if len(loaded.History) != detection.MaxHistory || loaded.History[0].ID != "0" || loaded.History[detection.MaxHistory-1].ID != "29" {
		t.Fatal("did not detach the newest 30 records from oversized history")
	}
}

func TestWritableStorageTargetsAreDistinct(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(dir, "alias")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "future", "monitor.json")
	bank := filepath.Join(dir, "future", "lmfpd-data.bin")
	for _, tc := range []struct {
		a, b string
		cfg  config
	}{
		{"CONFIG_FILE", "FAST_MODE_CONFIG_FILE", config{configFile: path, fastModeConfigFile: dir + "/./future/monitor.json"}},
		{"FAST_MODE_CONFIG_FILE", "RESET_CREDIT_POLICY_FILE", config{fastModeConfigFile: path, resetCreditPolicyFile: filepath.Join(link, "future", "monitor.json")}},
		{"MODEL_DETECT_CONFIG_FILE", "RESET_CREDIT_POLICY_FILE", config{modelDetectConfigFile: path, resetCreditPolicyFile: path}},
		{"CONFIG_FILE", "MODEL_DETECT_DATA_CACHE_FILE", config{configFile: path, modelDetectDataCacheFile: path}},
		{"CONFIG_FILE", "MODEL_DETECT_DATA_CACHE_FILE", config{configFile: bank}},
		{"FAST_MODE_CONFIG_FILE", "MODEL_DETECT_DATA_CACHE_FILE", config{configFile: filepath.Join(dir, "config.json"), modelDetectConfigFile: path, fastModeConfigFile: bank}},
	} {
		t.Run(tc.a+"-"+tc.b, func(t *testing.T) {
			// Read-only mode never writes an offline copy or launches a detector.
			if _, err := openStores(tc.cfg); err != nil {
				t.Fatalf("read only: %v", err)
			}
			tc.cfg.autoWeightEnabled = true
			_, err := openStores(tc.cfg)
			if err == nil || !strings.Contains(err.Error(), tc.a) || !strings.Contains(err.Error(), tc.b) {
				t.Errorf("want both conflicting settings, got %v", err)
			}
		})
	}
	for _, cfg := range []config{
		{autoWeightEnabled: true, configFile: bank, modelDetectDataDir: dir, modelDetectDataCacheFile: bank},
		{autoWeightEnabled: true, configFile: bank, modelDetectConfigFile: filepath.Join(dir, "detection.json")},
		{autoWeightEnabled: true, configFile: bank, modelDetectDataCacheFile: filepath.Join(dir, "bank.bin")},
	} {
		if _, err := openStores(cfg); err != nil {
			t.Errorf("distinct targets: %v", err)
		}
	}
	if _, err := os.Stat(filepath.Dir(path)); !os.IsNotExist(err) {
		t.Errorf("opening stores must not create paths: %v", err)
	}
}

func TestBankLocation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	if got := (config{configFile: path}).bankCacheFile(); got != filepath.Join(dir, "lmfpd-data.bin") {
		t.Fatalf("bank cache=%q", got)
	}
	if got := (config{configFile: path, modelDetectDataCacheFile: "custom.bin"}).bankCacheFile(); got != "custom.bin" {
		t.Fatalf("explicit cache=%q", got)
	}
	if got := (config{configFile: path, modelDetectDataDir: dir}).bankCacheFile(); got != "" {
		t.Fatal("offline bank must not select the remote cache")
	}
	if got := (config{}).bankCacheFile(); got != filepath.Join(os.TempDir(), "lmfpd-data.bin") {
		t.Fatalf("memory-only bank=%q", got)
	}
}

func TestPolicyVersionFollowsOnlySuccessfulCommits(t *testing.T) {
	var failure error = os.ErrPermission
	store := newPolicyStore(fastmode.DefaultConfig(), func(fastmode.Config) error { return failure }, errFastModeSave)
	initial := store.Snapshot()
	patch := fullFastModeInput(initial.Value)
	if _, err := store.Apply(patch); err != errFastModeSave || initial.superseded() {
		t.Fatalf("failed persistence replaced a policy: %v", err)
	}
	failure = nil
	if _, err := store.Apply(fastModeInput{}); err == nil || initial.superseded() {
		t.Fatal("invalid patch replaced a policy")
	}
	same, err := store.Apply(patch)
	if err != nil || !initial.superseded() || same.superseded() || same != store.Snapshot() || same.Value != initial.Value {
		t.Fatalf("identical successful save must have its own version: %v", err)
	}
	next, err := store.Apply(fastModeInput{Mode: ptr(fastmode.AlwaysOff)})
	if err != nil || !same.superseded() || next.superseded() || next.Value.Mode != fastmode.AlwaysOff || next != store.Snapshot() {
		t.Fatalf("next version: %+v %v", next, err)
	}
}

func TestStoragePathsFollowTheFilesystem(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real")
	child := filepath.Join(real, "nested")
	if err := os.MkdirAll(child, 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(child, link); err != nil {
		t.Fatal(err)
	}
	// Joining with filepath.Join would remove ".." before resolving link.
	parent := link + string(filepath.Separator) + ".." + string(filepath.Separator)
	target := filepath.Join(real, "state.json")
	check := func(a, b string, conflict bool) {
		t.Helper()
		_, err := openStores(config{autoWeightEnabled: true, fastModeConfigFile: a, resetCreditPolicyFile: b})
		if conflict {
			if err == nil || !strings.Contains(err.Error(), "FAST_MODE_CONFIG_FILE") || !strings.Contains(err.Error(), "RESET_CREDIT_POLICY_FILE") {
				t.Errorf("missed collision %q + %q: %v", a, b, err)
			}
		} else if err != nil {
			t.Errorf("distinct paths rejected: %v", err)
		}
	}
	check(target, parent+"state.json", true)
	check(filepath.Join(real, "new", "state.json"), parent+"new/state.json", true)
	check(filepath.Join(dir, "state.json"), parent+"state.json", false)
	if _, err := os.Stat(filepath.Join(real, "new")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("probe created a directory: %v", err)
	}

	// Infer the actual volume's case rules without relying on GOOS.
	marker := filepath.Join(real, "probe")
	if err := os.WriteFile(marker, nil, 0600); err != nil {
		t.Fatal(err)
	}
	_, err := os.Stat(filepath.Join(real, "PROBE"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	check(target, filepath.Join(real, "STATE.json"), err == nil)
	check(filepath.Join(real, "NEW", "policy.json"), filepath.Join(real, "new", "POLICY.json"), err == nil)

	cfg := config{autoWeightEnabled: true, configFile: parent + "config.json", fastModeConfigFile: filepath.Join(real, "lmfpd-data.bin")}
	if _, err := openStores(cfg); err == nil || !strings.Contains(err.Error(), "MODEL_DETECT_DATA_CACHE_FILE") {
		t.Fatalf("default cache should share the actual config directory: %v", err)
	}
	cfg = config{autoWeightEnabled: true, configFile: parent + "future/settings.json"}
	stores, err := openStores(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stores.fastMode.Apply(fastModeInput{Mode: ptr("always_on")}); err != nil {
		t.Fatalf("failed to save in actual parent: %v", err)
	}
	if _, err := os.Stat(filepath.Join(real, "future", "settings.json")); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "future")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("writer created a directory outside the actual parent")
	}
	if err := os.Link(filepath.Join(real, "future", "settings.json"), target); err != nil {
		t.Fatal(err)
	}
	check(target, filepath.Join(real, "future", "settings.json"), true)
}

func TestMissingPathCannotBecomeAnAliasOnFirstWrite(t *testing.T) {
	base := t.TempDir()
	file := filepath.Join(base, "known.json")
	if err := os.WriteFile(file, []byte(`{"mode":"auto","threshold_usd":1}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(base, "future"), filepath.Join(base, "link")); err != nil {
		t.Fatal(err)
	}
	for _, pair := range [][2]string{{file, base + "/new/../known.json"}, {base + "/future/file.json", base + "/link/file.json"}} {
		_, err := openStores(config{autoWeightEnabled: true, fastModeConfigFile: pair[0], resetCreditPolicyFile: pair[1]})
		if err == nil || !strings.Contains(err.Error(), "RESET_CREDIT_POLICY_FILE") {
			t.Errorf("accepted unresolved alias %s: %v", pair[1], err)
		}
	}
}

func TestStorageNamesRespectUnicodeEquivalence(t *testing.T) {
	marks := strings.Repeat("\u0300", 30)
	for _, pair := range [][2]string{
		{"café", "cafe\u0301"},
		{"j\u030c", "J\u030c"}, // only the lowercase form composes in NFC
		{"i\u0307", "I\u0307"}, // only the uppercase form composes in NFC
		{"Straße", "STRASSE"},
		{"İ", "i\u0307"},
		{"ﬃ", "ffi"},
		{"①", "1"},
		// Newer filesystems may know case pairs and decompositions
		// that the minimum supported Go toolchain does not.
		{"\u1c89", "\u1c8a"},
		{"\U000105c9", "\U000105d2\u0307"},
		{"x\u0897\u0334", "x\u0334\u0897"},
		{"\u13a0", "\uab70"}, // Cherokee upper and lower case
		{"\u13a0ß", "\uab70ss"},
		{"x" + marks + "\u0328", "x\u0328" + marks},
		{"x" + marks + "\u0300", "x" + marks + "\u034f\u0300"},
	} {
		a, b := pair[0], pair[1]
		t.Run(a, func(t *testing.T) {
			dir := t.TempDir()
			// Probe a separate name. The actual policy targets must not exist yet.
			if err := os.WriteFile(filepath.Join(dir, a+".probe"), nil, 0600); err != nil {
				t.Fatal(err)
			}
			_, probe := os.Stat(filepath.Join(dir, b+".probe"))
			if probe != nil && !errors.Is(probe, os.ErrNotExist) {
				t.Fatal(probe)
			}
			for _, suffix := range []string{".json", "/state.json"} {
				cfg := config{autoWeightEnabled: true, fastModeConfigFile: filepath.Join(dir, a+suffix), resetCreditPolicyFile: filepath.Join(dir, b+suffix)}
				before, err := os.ReadDir(dir)
				if err != nil {
					t.Fatal(err)
				}
				stores, err := openStores(cfg)
				after, readErr := os.ReadDir(dir)
				if readErr != nil || len(after) != len(before) {
					t.Fatalf("storage check left artifacts: %v => %v err=%v", before, after, readErr)
				}
				if probe == nil {
					if err == nil || !strings.Contains(err.Error(), "FAST_MODE_CONFIG_FILE") || !strings.Contains(err.Error(), "RESET_CREDIT_POLICY_FILE") {
						t.Errorf("missed equivalent policy paths %q and %q: %v", cfg.fastModeConfigFile, cfg.resetCreditPolicyFile, err)
					}
					continue
				}
				if err != nil {
					t.Fatal(err)
				}
				if _, err := stores.fastMode.Apply(fastModeInput{Mode: ptr("always_off")}); err != nil {
					t.Fatal(err)
				}
				if _, err := stores.resetCredits.Apply(resetCreditPolicyInput{Mode: ptr("quota")}); err != nil {
					t.Fatal(err)
				}
				reloaded, err := openStores(cfg)
				if err != nil {
					t.Fatal(err)
				}
				if reloaded.fastMode.Snapshot().Value.Mode != "always_off" || reloaded.resetCredits.Snapshot().Value.Mode != "quota" {
					t.Fatal("distinct files did not survive restart")
				}
			}

		})
	}
}

// A private name check must fit in a parent where the writer's
// .monitor-*.tmp file still fits (Darwin has a 1024-byte path limit).
func TestStorageProbeFitsWritableParent(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for len(dir) < 995 {
		dir = filepath.Join(dir, strings.Repeat("a", min(180, 995-len(dir))))
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	cfg := config{autoWeightEnabled: true, fastModeConfigFile: filepath.Join(dir, "甲.json"), resetCreditPolicyFile: filepath.Join(dir, "乙.json")}
	s, err := openStores(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.fastMode.Apply(fastModeInput{Mode: ptr("always_on")}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.resetCredits.Apply(resetCreditPolicyInput{Mode: ptr("quota")}); err != nil {
		t.Fatal(err)
	}
	s, err = openStores(cfg)
	if err != nil || s.fastMode.Snapshot().Value.Mode != "always_on" || s.resetCredits.Snapshot().Value.Mode != "quota" {
		t.Fatalf("settings not retained: %v", err)
	}
}

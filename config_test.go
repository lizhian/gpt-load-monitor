package main

import (
	"maps"
	"strings"
	"testing"
	"time"

	"gpt-load-monitor/internal/subscription"
)

func configWith(overrides map[string]string) (config, error) {
	env := map[string]string{
		"GPT_LOAD_BASE_URL": "https://gateway.example.com",
		"GPT_LOAD_AUTH_KEY": "synthetic",
		"VIEWER_PASSWORD":   "viewer",
		"SESSION_SECRET":    strings.Repeat("s", 32),
	}
	maps.Copy(env, overrides)
	return loadConfig(func(name string) string { return env[name] })
}

func TestLoadConfigDefaults(t *testing.T) {
	cfg, err := configWith(nil)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.autoWeightEnabled || cfg.autoWeightInterval != 30*time.Minute || cfg.secureCookie || cfg.addr != "127.0.0.1:8080" {
		t.Error("unexpected default scheduling, cookie or listener settings")
	}
	if cfg.modelDetectEndpointURL != "https://gateway.example.com" || cfg.configFile != "" {
		t.Errorf("unexpected default endpoint %s or config file %s", cfg.modelDetectEndpointURL, cfg.configFile)
	}
}

func TestLoadConfigOverrides(t *testing.T) {
	cfg, err := configWith(map[string]string{
		"ADDR": ":3000", "COOKIE_SECURE": "true", "AUTO_WEIGHT_ENABLED": "false", "AUTO_WEIGHT_INTERVAL": "15m",
		"GPT_LOAD_BASE_URL": "https://gateway.example.com/prefix///", "GPT_LOAD_AUTH_KEY": "  synthetic  ",
		"VIEWER_PASSWORD": "  viewer  ", "MODEL_DETECT_ENDPOINT_URL": " http://gpt-load:3001/ ",
		"CONFIG_FILE": " /data/config.json ", "FAST_MODE_CONFIG_FILE": " /data/fast-mode.json ",
		"RESET_CREDIT_POLICY_FILE": " credits.json ", "MODEL_DETECT_CONFIG_FILE": " detect.json ",
		"MODEL_DETECT_DATA_CACHE_FILE": " bank.bin ", "MODEL_DETECT_DATA_DIR": " local-bank ",
		"SUBSCRIPTION_MONTHLY_PRICES": `{"Pro":185}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.autoWeightEnabled || cfg.autoWeightInterval != 15*time.Minute || !cfg.secureCookie || cfg.addr != ":3000" {
		t.Error("scheduling, cookie or listener override lost")
	}
	if cfg.baseURL != "https://gateway.example.com/prefix" || cfg.modelDetectEndpointURL != "http://gpt-load:3001" ||
		cfg.upstreamKey != "synthetic" || cfg.password != "  viewer  " || cfg.monthlyPrices["pro200"] != 185 {
		t.Error("incorrect URL, credential or price normalization")
	}
	if cfg.configFile != "/data/config.json" || cfg.fastModeConfigFile != "/data/fast-mode.json" ||
		cfg.resetCreditPolicyFile != "credits.json" || cfg.modelDetectConfigFile != "detect.json" ||
		cfg.modelDetectDataDir != "local-bank" || cfg.modelDetectDataCacheFile != "bank.bin" {
		t.Error("incorrect storage path normalization")
	}
}

func TestLoadConfigInvalidSettings(t *testing.T) {
	for _, tc := range []struct{ name, value string }{
		{"GPT_LOAD_BASE_URL", ""}, {"GPT_LOAD_BASE_URL", "invalid"}, {"GPT_LOAD_BASE_URL", "https://example.com?unsafe"},
		{"MODEL_DETECT_ENDPOINT_URL", "http://user:private@gpt-load:3001"}, {"MODEL_DETECT_ENDPOINT_URL", "file:///data"},
		{"MODEL_DETECT_DATA_DIR", "http://user:private@localhost/"}, {"MODEL_DETECT_DATA_DIR", "  HTTPS://offline.test/data/  "},
		{"GPT_LOAD_AUTH_KEY", "  "}, {"VIEWER_PASSWORD", ""}, {"SESSION_SECRET", strings.Repeat("s", 31)},
		{"AUTO_WEIGHT_ENABLED", "maybe"}, {"COOKIE_SECURE", "wrong"},
		{"AUTO_WEIGHT_INTERVAL", "0s"}, {"AUTO_WEIGHT_INTERVAL", "-5m"}, {"AUTO_WEIGHT_INTERVAL", "bad"},
		{"SUBSCRIPTION_MONTHLY_PRICES", "garbage"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := configWith(map[string]string{tc.name: tc.value})
			if err == nil || !strings.Contains(err.Error(), tc.name) || strings.Contains(err.Error(), "private") {
				t.Errorf("invalid %s failed with %v", tc.name, err)
			}
		})
	}
}

func TestSubscriptionPrices(t *testing.T) {
	prices, err := subscriptionPrices("")
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]float64{
		"Plus": 20, "Pro 5x": 100, "pro100": 100, "PRO-5X": 100,
		"Pro": 200, "pro 20x": 200, "Pro200": 200,
	} {
		if got := prices[subscription.PlanKey(name)]; got != want {
			t.Errorf("%s costs %v, want %v", name, got, want)
		}
	}
	_, err = subscriptionPrices(`{"pro-100":90,"Team":30}`)
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{`null`, `{"Plus":-5}`, `{"Pro":100,"Pro200":200}`, `{"Team":20,"Team":30}`, `{"Team":"30"}`} {
		if _, err := subscriptionPrices(raw); err == nil {
			t.Errorf("accepted invalid prices %s", raw)
		}
	}
}

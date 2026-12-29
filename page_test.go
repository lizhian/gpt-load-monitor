package main

import (
	"fmt"
	"regexp"
	"strings"
	"testing"

	"gpt-load-monitor/internal/detection"
	"gpt-load-monitor/internal/fastmode"
	"gpt-load-monitor/internal/gptload"
	"gpt-load-monitor/internal/subscription"
)

func TestPagePolicyInputs(t *testing.T) {
	index, err := renderIndex("https://example.test")
	if err != nil {
		t.Fatal(err)
	}
	page := string(index)
	fast, credits, detect := fastmode.DefaultConfig(), subscription.DefaultCreditPolicy(), detection.DefaultConfig()
	check := func(id, attr string, want any) {
		t.Helper()
		tag := regexp.MustCompile(`<input\s[^>]*id="` + regexp.QuoteMeta(id) + `"[^>]*>`).FindString(page)
		if !strings.Contains(tag, fmt.Sprintf(`%s="%v"`, attr, want)) {
			t.Errorf("%s missing %s=%v in %s", id, attr, want, tag)
		}
	}
	check("fast-mode-threshold-input", "value", fast.ThresholdUSD)
	presets := regexp.MustCompile(`class="[^"]* fast-mode-preset" value="([^"]+)" aria-pressed="(true|false)">([^<]+)</button>`).FindAllStringSubmatch(page, -1)
	if len(presets) != 4 {
		t.Fatalf("expected 4 quick thresholds, got %d", len(presets))
	}
	for _, match := range presets {
		if match[3] != "$"+match[1] || (match[2] == "true") != (match[1] == fmt.Sprint(fast.ThresholdUSD)) {
			t.Errorf("quick threshold and default disagree: %v", match)
		}
	}
	check("fast-mode-threshold-input", "max", int64(fastmode.MaxThresholdUSD))
	check("fast-mode-credit-input", "value", fast.ResetCreditThreshold)
	check("reset-credit-percent-input", "max", subscription.MaxCreditPercent)
	check("reset-credit-percent-input", "value", credits.Percent)
	check("reset-credit-minutes-input", "value", credits.Minutes)
	check("reset-credit-guard-input", "value", credits.WeeklyResetGuardMinutes)
	for _, id := range []string{"reset-credit-guard-input", "reset-credit-minutes-input"} {
		check(id, "max", subscription.MaxCreditMinutes)
	}
	check("model-detect-model-input", "data-max-code-points", detection.MaxModelIDLen)
	check("model-detect-interval-input", "value", detect.IntervalMinutes)
	check("model-detect-interval-input", "min", detection.MinIntervalMinutes)
	check("model-detect-interval-input", "max", detection.MaxIntervalMinutes)
	checkChoices := func(attr, selected string, count int, validate func(string) error) {
		t.Helper()
		pattern := regexp.MustCompile(`data-` + attr + `="([^"]+)"[^>]*aria-pressed="(true|false)">([^<]+)</button>`)
		options := pattern.FindAllStringSubmatch(page, -1)
		seen := map[string]bool{}
		for _, option := range options {
			value := option[1]
			if seen[value] || (option[2] == "true") != (value == selected) {
				t.Errorf("%s has duplicate or inconsistent choice %q", attr, value)
			}
			seen[value] = true
			if err := validate(value); err != nil {
				t.Errorf("page offers invalid %s %q: %v", attr, value, err)
			}
		}
		if !seen[selected] || len(options) != count {
			t.Errorf("%s choices=%v", attr, options)
		}
	}
	checkChoices("fast-mode", fast.Mode, 4, func(mode string) error {
		cfg := fast
		cfg.Mode = mode
		_, err := fastmode.Validate(cfg)
		return err
	})
	checkChoices("reset-window", credits.Window, 3, func(window string) error {
		cfg := credits
		cfg.Window = window
		return cfg.Validate()
	})
	checkChoices("detect-protocol", detect.Protocol, 5, func(protocol string) error {
		cfg := detect
		cfg.Protocol = protocol
		_, err := detection.Validate(cfg)
		return err
	})
	if !strings.Contains(page, detection.WindowText()) || !strings.Contains(page, strings.Join(fastmode.ModelFamilies(), "/")) {
		t.Error("missing detection window or Fast family labels")
	}
	form := regexp.MustCompile(`(?s)<form [^>]*id="model-detect-form".*?</form>`).FindString(page)
	controls := regexp.MustCompile(`<(?:button|input)\s[^>]*>`).FindAllString(form, -1)
	if len(controls) == 0 {
		t.Fatal("missing detection controls")
	}
	for _, control := range controls {
		if !strings.Contains(control, " disabled") {
			t.Errorf("enabled before the access mode arrives: %s", control)
		}
	}
}

func TestPageRankingLimits(t *testing.T) {
	page, err := renderIndex("https://example.test")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		fmt.Sprintf(`data-cache-limit="%d"`, maxCacheModels),
		fmt.Sprintf("最多 %d 条用量完整", gptload.ModelSampleLimit),
	} {
		if !strings.Contains(string(page), want) {
			t.Errorf("rendered ranking missing %q", want)
		}
	}
}

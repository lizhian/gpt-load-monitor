package fastmode

import (
	"math"
	"testing"

	"gpt-load-monitor/internal/subscription"
)

func TestPolicyValidation(t *testing.T) {
	validCases := []struct {
		in   Config
		want Config
	}{
		{Config{ResetCreditThreshold: 1, Mode: "auto", ThresholdUSD: 0}, Config{ResetCreditThreshold: 1, Mode: "auto", ThresholdUSD: 0}},
		{Config{ResetCreditThreshold: 1, Mode: "auto", ThresholdUSD: 50}, Config{ResetCreditThreshold: 1, Mode: "auto", ThresholdUSD: 50}},
		{Config{ResetCreditThreshold: 1, Mode: "always_on", ThresholdUSD: 100}, Config{ResetCreditThreshold: 1, Mode: "always_on", ThresholdUSD: 100}},
		{Config{ResetCreditThreshold: 1, Mode: "always_off", ThresholdUSD: 125.5}, Config{ResetCreditThreshold: 1, Mode: "always_off", ThresholdUSD: 125.5}},
		{Config{ResetCreditThreshold: 1, Mode: "auto", ThresholdUSD: 125.25}, Config{ResetCreditThreshold: 1, Mode: "auto", ThresholdUSD: 125.25}},
		{Config{ResetCreditThreshold: 1, Mode: "auto", ThresholdUSD: MaxThresholdUSD}, Config{ResetCreditThreshold: 1, Mode: "auto", ThresholdUSD: MaxThresholdUSD}},
	}
	for _, tc := range validCases {
		got, err := Validate(tc.in)
		if err != nil {
			t.Fatalf("Validate(%+v) failed: %v", tc.in, err)
		}
		if got != tc.want {
			t.Errorf("Validate(%+v) = %+v, want %+v", tc.in, got, tc.want)
		}
	}

	invalidCases := []Config{
		{ResetCreditThreshold: 1, Mode: "", ThresholdUSD: 100},
		{ResetCreditThreshold: 1, Mode: "manual", ThresholdUSD: 100},
		{ResetCreditThreshold: 1, Mode: "auto", ThresholdUSD: -0.01},
		{ResetCreditThreshold: 1, Mode: "auto", ThresholdUSD: -10},
		{ResetCreditThreshold: 1, Mode: "auto", ThresholdUSD: math.NaN()},
		{ResetCreditThreshold: 1, Mode: "auto", ThresholdUSD: math.Inf(1)},
		{ResetCreditThreshold: 1, Mode: "auto", ThresholdUSD: 10.123},
		{ResetCreditThreshold: 1, Mode: "auto", ThresholdUSD: MaxThresholdUSD + 1},
	}
	for _, tc := range invalidCases {
		if _, err := Validate(tc); err == nil {
			t.Errorf("Validate(%+v) succeeded, want error", tc)
		}
	}
}

func TestThresholdHasExactCentPrecision(t *testing.T) {
	cfg := DefaultConfig()
	for _, usd := range []float64{math.Copysign(0, -1), 0.29, 550000000.05, 999999999.02, MaxThresholdUSD - 0.01} {
		cfg.ThresholdUSD = usd
		got, err := Validate(cfg)
		if err != nil || got.ThresholdUSD != usd || math.Signbit(got.ThresholdUSD) {
			t.Errorf("exact threshold %v: got %+v, err=%v", usd, got, err)
		}
	}
	for _, usd := range []float64{1e-9, 0.010000001, math.Nextafter(1, 2), 1.999999999} {
		cfg.ThresholdUSD = usd
		if _, err := Validate(cfg); err == nil {
			t.Errorf("rounded sub-cent input %v", usd)
		}
	}
}

func TestDecide(t *testing.T) {
	safe, count := 100., int64(2)
	for _, tc := range []struct {
		mode           string
		threshold      float64
		credits        int64
		totals         subscription.Totals
		enable, change bool
	}{
		{Auto, 100, 1, subscription.Totals{}, false, false},
		{Auto, 100, 1, subscription.Totals{TotalSafeUSD: &safe}, false, false},
		{Auto, 99.99, 1, subscription.Totals{TotalSafeUSD: &safe}, true, true},
		{Auto, 100.01, 1, subscription.Totals{TotalSafeUSD: &safe}, false, true},
		{ResetCredits, 100, 2, subscription.Totals{TotalResetCredits: &count}, true, true},
		{ResetCredits, 100, 3, subscription.Totals{TotalResetCredits: &count}, false, true},
		{ResetCredits, 100, 2, subscription.Totals{}, false, false},
		{AlwaysOn, 0, 1, subscription.Totals{}, true, true},
		{AlwaysOff, 0, 1, subscription.Totals{}, false, true},
	} {
		cfg := Config{Mode: tc.mode, ThresholdUSD: tc.threshold, ResetCreditThreshold: tc.credits}
		if enabled, change := cfg.Decide(tc.totals); enabled != tc.enable || change != tc.change {
			t.Errorf("decision for %+v = (%t,%t), want (%t,%t)", cfg, enabled, change, tc.enable, tc.change)
		}
	}
}

package detection

import (
	"strings"
	"testing"
	"time"

	"gpt-load-monitor/internal/period"
)

func TestBeijingWindowBoundaries(t *testing.T) {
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
		if got := InWindow(ts); got != tc.wantIn {
			t.Errorf("%02d:%02d InWindow = %v, want %v", tc.hour, tc.min, got, tc.wantIn)
		}
	}

	early := time.Date(2026, 12, 21, 7, 59, 0, 0, period.Beijing)
	wantToday8 := time.Date(2026, 12, 21, 8, 0, 0, 0, period.Beijing)
	if got := NextTime(early, time.Time{}, 30*time.Minute); !got.Equal(wantToday8) {
		t.Fatalf("early next = %v, want %v", got, wantToday8)
	}
	late := time.Date(2026, 12, 21, 21, 0, 0, 0, period.Beijing)
	wantNext8 := time.Date(2026, 12, 22, 8, 0, 0, 0, period.Beijing)
	if got := NextTime(late, time.Time{}, 30*time.Minute); !got.Equal(wantNext8) {
		t.Fatalf("late next = %v, want %v", got, wantNext8)
	}
	mid := time.Date(2026, 12, 21, 10, 0, 0, 0, period.Beijing)
	lastRecent := time.Date(2026, 12, 21, 9, 45, 0, 0, period.Beijing)
	if got := NextTime(mid, lastRecent, 30*time.Minute); !got.Equal(lastRecent.Add(30 * time.Minute)) {
		t.Fatalf("resume next = %v, want %v", got, lastRecent.Add(30*time.Minute))
	}
	lastOld := time.Date(2026, 12, 21, 9, 0, 0, 0, period.Beijing)
	if got := NextTime(mid, lastOld, 30*time.Minute); !got.Equal(mid) {
		t.Fatalf("overdue next = %v, want %v", got, mid)
	}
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
		if got := ResolveProtocol(tc.proto, tc.model); got != tc.want {
			t.Errorf("ResolveProtocol(%q, %q) = %q, want %q", tc.proto, tc.model, got, tc.want)
		}
	}

	// Config validation edge cases.
	for _, bad := range []Config{
		{Enabled: true, ModelID: " ", IntervalMinutes: 30, Protocol: "auto"},
		{Enabled: false, ModelID: "gpt-5", IntervalMinutes: 0, Protocol: "auto"},
		{Enabled: false, ModelID: "gpt-5", IntervalMinutes: 10081, Protocol: "auto"},
		{Enabled: false, ModelID: "gpt-5", IntervalMinutes: 30, Protocol: "invalid"},
	} {
		if _, err := Validate(bad); err == nil {
			t.Errorf("expected validation error for %+v", bad)
		}
	}
}

func TestDetectionDefaultsAndBoundaries(t *testing.T) {
	cfg := DefaultConfig()
	if cfg.Enabled || cfg.ModelID != "" || cfg.Protocol != "auto" || cfg.IntervalMinutes != 30 || WindowText() != "北京时间 08:00–21:00" {
		t.Fatalf("defaults=%+v, window=%s", cfg, WindowText())
	}
	cfg.Enabled = true
	full := strings.Repeat("试", MaxModelIDLen)
	cfg.ModelID = " " + full + " "
	for _, interval := range []int{MinIntervalMinutes, MaxIntervalMinutes} {
		cfg.IntervalMinutes = interval
		if valid, err := Validate(cfg); err != nil || valid.ModelID != full {
			t.Errorf("boundary rejected: %v", err)
		}
	}
	for _, invalid := range []string{full + "试", "alias\x00hidden", "alias\nsecond"} {
		cfg.ModelID = invalid
		if _, err := Validate(cfg); err == nil {
			t.Errorf("accepted %q", invalid)
		}
	}
}

package period

import (
	"testing"
	"time"
)

func TestMidnightUsesBeijingAcrossYearBoundary(t *testing.T) {
	want := time.Date(2026, 12, 31, 16, 0, 0, 0, time.UTC)
	for _, at := range []time.Time{want, want.Add(time.Hour), want.Add(24*time.Hour - time.Nanosecond)} {
		if got := Midnight(at); !got.Equal(want) || got.Day() != 1 || got.Hour() != 0 {
			t.Errorf("midnight at %v: %v", at, got)
		}
	}
}

func TestPresets(t *testing.T) {
	now := time.Date(2026, 12, 31, 16, 0, 0, 0, time.UTC)
	durations := map[string]time.Duration{"6h": 6 * time.Hour, "12h": 12 * time.Hour, "24h": 24 * time.Hour, "7d": 7 * 24 * time.Hour, "30d": 30 * 24 * time.Hour, "today": 0, "yesterday": 24 * time.Hour}
	for _, p := range Presets() {
		want, ok := durations[p.Key]
		if !ok || p.Label == "" || p.Default() != (p.Key == "24h") {
			t.Errorf("unexpected preset: %+v", p)
		}
		delete(durations, p.Key)
		parsed, ok := Parse(p.Key)
		span := p.Span(now)
		if !ok || parsed != p || span.To != now.UnixMilli() || span.To-span.From != want.Milliseconds() || p.Calendar() != (p.Key == "today" || p.Key == "yesterday") {
			t.Errorf("invalid span for %q: %+v", p.Key, span)
		}
	}
	if len(durations) != 0 {
		t.Errorf("missing ranges: %v", durations)
	}
	if p, ok := Parse(""); !ok || p.Key != "24h" {
		t.Error("default is not 24h")
	}
	if _, ok := Parse("all"); ok {
		t.Fatal("accepted unknown range")
	}
}

func TestCalendarBoundariesDoNotDependOnWireKey(t *testing.T) {
	now := time.Date(2026, 12, 31, 20, 05, 0, 0, time.UTC)
	for _, p := range Presets() {
		want := p.Span(now)
		p.Key = "a-different-key"
		if got := p.Span(now); got != want {
			t.Errorf("renaming %q changed bounds from %+v to %+v", p.Label, want, got)
		}
	}
}

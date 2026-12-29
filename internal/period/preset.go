package period

import "time"

// Span is the half-open time interval in Unix milliseconds.
type Span struct {
	From int64 `json:"from_ms"`
	To   int64 `json:"to_ms"`
}

// Preset defines a supported dashboard query and its display label. A zero
// duration selects a Beijing calendar day instead of a rolling window.
type Preset struct {
	Key      string
	Label    string
	Duration time.Duration
	DaysAgo  int
}

const defaultKey = "24h"

func Presets() []Preset {
	return []Preset{
		{Key: "6h", Label: "近 6 小时", Duration: 6 * time.Hour},
		{Key: "12h", Label: "近 12 小时", Duration: 12 * time.Hour},
		{Key: defaultKey, Label: "近 24 小时", Duration: 24 * time.Hour},
		{Key: "today", Label: "今天", DaysAgo: 0},
		{Key: "yesterday", Label: "昨天", DaysAgo: 1},
		{Key: "7d", Label: "近 7 天", Duration: 7 * 24 * time.Hour},
		{Key: "30d", Label: "近 30 天", Duration: 30 * 24 * time.Hour},
	}
}

func Parse(key string) (Preset, bool) {
	if key == "" {
		key = defaultKey
	}
	for _, preset := range Presets() {
		if preset.Key == key {
			return preset, true
		}
	}
	return Preset{}, false
}

func (p Preset) Default() bool { return p.Key == defaultKey }

func (p Preset) Calendar() bool { return p.Duration == 0 }

func (p Preset) Span(now time.Time) Span {
	from, to := now.Add(-p.Duration), now
	if p.Calendar() {
		from = Midnight(now).AddDate(0, 0, -p.DaysAgo)
		if p.DaysAgo > 0 {
			to = from.AddDate(0, 0, 1)
		}
	}
	return Span{From: from.UnixMilli(), To: to.UnixMilli()}
}

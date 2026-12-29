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
	duration time.Duration
}

const defaultKey = "24h"

func Presets() []Preset {
	return []Preset{
		{"6h", "近 6 小时", 6 * time.Hour},
		{"12h", "近 12 小时", 12 * time.Hour},
		{defaultKey, "近 24 小时", 24 * time.Hour},
		{"today", "今天", 0},
		{"yesterday", "昨天", 0},
		{"7d", "近 7 天", 7 * 24 * time.Hour},
		{"30d", "近 30 天", 30 * 24 * time.Hour},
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

func (p Preset) Calendar() bool { return p.duration == 0 }

func (p Preset) Span(now time.Time) Span {
	from, to := now.Add(-p.duration), now
	switch p.Key {
	case "today":
		from = Midnight(now)
	case "yesterday":
		to = Midnight(now)
		from = to.AddDate(0, 0, -1)
	}
	return Span{From: from.UnixMilli(), To: to.UnixMilli()}
}

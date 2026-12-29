package main

import (
	"time"

	"gpt-load-monitor/internal/period"
	"gpt-load-monitor/internal/usage"
)

func usageRange(value string) string {
	switch value {
	case "":
		return "24h"
	case "6h", "12h", "24h", "today", "yesterday", "7d", "30d":
		return value
	}
	return ""
}

func selectedUsageSpan(key string, now time.Time) usage.Span {
	to, from := now, now.Add(-24*time.Hour)
	switch key {
	case "6h":
		from = now.Add(-6 * time.Hour)
	case "12h":
		from = now.Add(-12 * time.Hour)
	case "today":
		from = period.Midnight(now)
	case "yesterday":
		to = period.Midnight(now)
		from = to.AddDate(0, 0, -1)
	case "7d":
		from = now.Add(-7 * 24 * time.Hour)
	case "30d":
		from = now.Add(-30 * 24 * time.Hour)
	}
	return usage.Span{From: from.UnixMilli(), To: to.UnixMilli()}
}

package subscription

import (
	"math"
	"time"

	"gpt-load-monitor/internal/period"
	"gpt-load-monitor/internal/usage"
)

const WeekSeconds = 7 * 24 * 60 * 60

type Observation struct {
	State      string         `json:"state"`
	ObservedAt int64          `json:"observed_at_ms"`
	Snapshot   *ObservedQuota `json:"snapshot,omitempty"`
}

type ObservedQuota struct {
	Plan                  *PlanSummary `json:"plan_summary,omitempty"`
	Windows               []Window     `json:"quota_windows"`
	ResetCreditsAvailable *int64       `json:"reset_credits_available,omitempty"`
}

// WindowReading contains only measurements supplied by GPT-Load.
type WindowReading struct {
	ID          string   `json:"id"`
	Label       string   `json:"label"`
	Scope       string   `json:"scope"`
	Unit        string   `json:"unit"`
	Used        *float64 `json:"used,omitempty"`
	Limit       *float64 `json:"limit,omitempty"`
	Remaining   *float64 `json:"remaining,omitempty"`
	Utilization *float64 `json:"utilization,omitempty"`
	ResetAt     *int64   `json:"reset_at_ms,omitempty"`
	Seconds     int64    `json:"window_seconds"`
	State       string   `json:"state"`
}

// Window adds local estimates to a reading for the dashboard and weight
// planner. A management response cannot supply these fields.
type Window struct {
	WindowReading
	SafeLevel        *float64 `json:"safe_level_percent,omitempty"`
	UsedUSD          *float64 `json:"used_amount_usd,omitempty"`
	EstimateUSD      *float64 `json:"estimated_limit_usd,omitempty"`
	SafeUSD          *float64 `json:"safe_amount_usd,omitempty"`
	AheadUSD         *float64 `json:"ahead_amount_usd,omitempty"`
	Incomplete       bool     `json:"pricing_incomplete,omitempty"`
	usageFetchFailed bool
}

func (w Window) isAccountPercent() bool {
	return w.Unit == "percent" && (w.Scope == "" || w.Scope == "account")
}

func (w Window) isWeeklyAccountPercent() bool {
	return w.isAccountPercent() && w.Seconds == WeekSeconds
}

func (w Window) remainingSafeQuota() (float64, bool) {
	if w.usageFetchFailed {
		return 0, false
	}
	if w.AheadUSD != nil {
		return 0, true
	}
	if w.SafeUSD != nil {
		if *w.SafeUSD <= 0 {
			return 0, true
		}
		return *w.SafeUSD, true
	}
	return 0, false
}

func (o *Observation) remainingSafeQuota() (float64, bool) {
	return o.minQuota(Window.remainingSafeQuota)
}

func (o *Observation) minQuota(amount func(Window) (float64, bool)) (float64, bool) {
	if o == nil || o.Snapshot == nil || len(o.Snapshot.Windows) == 0 {
		return 0, false
	}
	hasWeekly := false
	for _, w := range o.Snapshot.Windows {
		if w.isWeeklyAccountPercent() {
			hasWeekly = true
			break
		}
	}
	var minimum float64
	found := false
	for _, w := range o.Snapshot.Windows {
		if hasWeekly && !w.isWeeklyAccountPercent() {
			continue
		}
		value, ok := amount(w)
		if !ok {
			continue
		}
		if !found || value < minimum {
			minimum = value
			found = true
		}
	}
	return minimum, found
}

// Enrich calculates each safety line and requests prices only for account
// windows with a usable interval. A nil summary marks a failed credential.
func (a *Account) Enrich(now time.Time, load func(period.Span, []int64) []*usage.Summary) {
	obs := a.Credential.Observation
	if obs == nil || obs.Snapshot == nil || len(obs.Snapshot.Windows) == 0 {
		return
	}
	for i := range obs.Snapshot.Windows {
		window := &obs.Snapshot.Windows[i]
		*window = Window{WindowReading: window.WindowReading}
		if window.ResetAt == nil || *window.ResetAt <= 0 || window.Seconds <= 0 || window.Seconds > 31*24*60*60 {
			continue
		}
		reset := time.UnixMilli(*window.ResetAt)
		start := reset.Add(-time.Duration(window.Seconds) * time.Second)
		safeLevel := quotaSafeLevel(start, reset, now, window.Seconds == WeekSeconds)
		window.SafeLevel = &safeLevel
		span := period.Span{From: start.UnixMilli(), To: min(*window.ResetAt, obs.ObservedAt)}
		if window.isAccountPercent() && span.To > span.From {
			window.applyUsage(load(span, a.credentialIDs))
		}
	}
}

func (window *Window) applyUsage(results []*usage.Summary) {
	var totalUSD float64
	var hasPrice, hasUsage bool
	for _, result := range results {
		if result == nil {
			window.Incomplete = true
			window.usageFetchFailed = true
			continue
		}
		window.Incomplete = window.Incomplete || result.Incomplete()
		hasUsage = hasUsage || result.Requests > 0
		cost, valid := result.CostNano()
		if !valid {
			window.Incomplete = true
			window.usageFetchFailed = true
			continue
		}
		hasPrice = hasPrice || cost > 0 || (result.Requests > 0 && !result.Incomplete())
		totalUSD += float64(cost) / 1e9
	}
	utilization := window.Utilization
	if utilization == nil && window.Used != nil && window.Limit != nil && *window.Limit > 0 {
		value := *window.Used / *window.Limit
		utilization = &value
	}
	if hasPrice || (utilization != nil && *utilization == 0 && !hasUsage && !window.Incomplete) {
		window.UsedUSD = roundedUSD(totalUSD)
	}
	if totalUSD == 0 || utilization == nil || *utilization <= 0 || *utilization > 1 {
		return
	}
	estimated := totalUSD / *utilization
	window.EstimateUSD = roundedUSD(estimated)
	if window.EstimateUSD == nil {
		return
	}
	difference := (*window.SafeLevel/100 - *utilization) * estimated
	if difference >= 0 {
		window.SafeUSD = roundedUSD(difference)
	} else {
		window.AheadUSD = roundedUSD(-difference)
	}
}

func quotaSafeLevel(start, reset, now time.Time, weekly bool) float64 {
	if !now.After(start) {
		return 0
	}
	if !now.Before(reset) || (weekly && !now.Before(reset.Add(-12*time.Hour))) {
		return 100
	}
	if !weekly {
		return math.Round(1000*float64(now.Sub(start))/float64(reset.Sub(start))) / 10
	}
	var level float64
	for day := period.Midnight(start); !day.After(now); day = day.AddDate(0, 0, 1) {
		begin := day.Add(9 * time.Hour)
		end := day.Add(18 * time.Hour)
		if begin.Before(start) {
			begin = start
		}
		if end.After(now) {
			end = now
		}
		if spent := end.Sub(begin); spent > 0 {
			weight := 18.0
			if day.Weekday() == time.Saturday || day.Weekday() == time.Sunday {
				weight = 5
			}
			level += weight * spent.Hours() / 9
		}
	}
	return min(100, math.Round(10*level)/10)
}

func roundedUSD(value float64) *float64 {
	amount := math.Round(value*100) / 100
	if math.IsInf(amount, 0) || math.IsNaN(amount) {
		return nil
	}
	return &amount
}

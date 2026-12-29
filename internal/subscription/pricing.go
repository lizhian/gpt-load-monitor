package subscription

import (
	"math"
	"slices"
	"strings"
)

func PlanKey(name string) string {
	key := strings.ToLower(strings.ReplaceAll(strings.Join(strings.Fields(name), ""), "-", ""))
	switch key {
	case "pro5x":
		return "pro100"
	case "pro", "pro20x":
		return "pro200"
	}
	return key
}

func (s Snapshot) RelativeCostRatio(prices map[string]float64) float64 {
	var monthly, weekly float64
	for _, item := range s.Items {
		obs := item.Credential.Observation
		if obs == nil || obs.Snapshot == nil || obs.Snapshot.Plan == nil {
			continue
		}
		price := prices[PlanKey(obs.Snapshot.Plan.Name)]
		if price <= 0 {
			continue
		}
		for _, window := range obs.Snapshot.Windows {
			if window.isWeeklyAccountPercent() && window.EstimateUSD != nil && *window.EstimateUSD > 0 {
				monthly += price
				weekly += *window.EstimateUSD
				break
			}
		}
	}
	if weekly == 0 {
		return 0
	}
	ratio := monthly * 12 / (weekly * 52)
	if math.IsInf(ratio, 0) || math.IsNaN(ratio) {
		return 0
	}
	return ratio
}

type Totals struct {
	TotalSafeUSD      *float64 `json:"total_safe_usd,omitempty"`
	TotalResetCredits *int64   `json:"total_reset_credits,omitempty"`
}

// Totals counts each target account once. Safe quota requires complete data
// while reset credits include every known count, including an explicit zero.
func (s Snapshot) Totals(groupIDs map[int64]bool) Totals {
	var totals Totals
	var total float64
	var credits int64
	var haveCredits, overflow bool
	safeComplete, matched := true, false
	for _, account := range s.Items {
		if !slices.ContainsFunc(account.members, func(m membership) bool { return groupIDs[m.GroupID] }) {
			continue
		}
		matched = true
		obs := account.Credential.Observation
		safe, ok := obs.remainingSafeQuota()
		safeComplete = safeComplete && ok
		total += safe
		if obs == nil || obs.Snapshot == nil {
			continue
		}
		if count := obs.Snapshot.ResetCreditsAvailable; count != nil && *count >= 0 {
			haveCredits = true
			if *count > math.MaxInt64-credits {
				overflow = true
				continue
			}
			credits += *count
		}
	}
	if haveCredits && !overflow {
		totals.TotalResetCredits = &credits
	}
	if safeComplete && matched {
		totals.TotalSafeUSD = roundedUSD(total)
	}
	return totals
}

package subscription

import (
	"cmp"
	"math"
	"slices"
	"time"
)

const (
	minAutoWeight  = 5
	maxAutoWeight  = 100
	nearQuotaReset = 24 * time.Hour
)

type weightCandidate struct {
	membership
	quota     *Observation
	safeUSD   float64
	safeKnown bool
	resetIn   time.Duration
}

type WeightUpdate struct {
	GroupID      int64
	CredentialID int64
	Target       int
}

// WeightUpdates groups active credentials locally. Callers need not sort
// memberships or know how missing observations affect each strategy.
func (s Snapshot) WeightUpdates(now time.Time) []WeightUpdate {
	byGroup := make(map[int64][]weightCandidate)
	for _, item := range s.Items {
		obs := item.Credential.Observation
		safe, known := obs.remainingSafeQuota()
		resetIn := obs.nextQuotaResetIn(now)
		for _, m := range item.members {
			byGroup[m.GroupID] = append(byGroup[m.GroupID], weightCandidate{
				membership: m, quota: obs, safeUSD: safe, safeKnown: known, resetIn: resetIn,
			})
		}
	}
	var planned []WeightUpdate
	for _, group := range byGroup {
		planned = append(planned, planGroup(group)...)
	}
	slices.SortFunc(planned, func(a, b WeightUpdate) int {
		return cmp.Or(cmp.Compare(a.GroupID, b.GroupID), cmp.Compare(a.CredentialID, b.CredentialID))
	})
	return planned
}

func (o *Observation) nextQuotaResetIn(now time.Time) time.Duration {
	if o == nil || o.Snapshot == nil {
		return 0
	}
	var next time.Duration
	var hasWeekly bool
	for _, window := range o.Snapshot.Windows {
		if !window.isAccountPercent() {
			continue
		}
		weekly := window.isWeeklyAccountPercent()
		if weekly && !hasWeekly {
			hasWeekly, next = true, 0
		}
		if (hasWeekly && !weekly) || window.ResetAt == nil || *window.ResetAt <= 0 {
			continue
		}
		if remaining := time.UnixMilli(*window.ResetAt).Sub(now); remaining > 0 && (next == 0 || remaining < next) {
			next = remaining
		}
	}
	return next
}

func (w Window) remainingCents() (float64, bool) {
	if w.usageFetchFailed || w.EstimateUSD == nil || w.UsedUSD == nil {
		return 0, false
	}
	return max(0, math.Round(*w.EstimateUSD*100)-math.Round(*w.UsedUSD*100)), true
}

// A group uses one scale: remaining balance when all safe amounts are
// exhausted, otherwise the reset-aware scale when any reset is near.
type weightScale struct {
	allSafeZero bool
	nearReset   bool
	maxUrgency  time.Duration
	maxNearSafe float64
}

func (scale weightScale) score(c weightCandidate) (float64, bool) {
	switch {
	case scale.allSafeZero:
		return c.quota.minQuota(Window.remainingCents)
	case !scale.nearReset:
		return c.safeUSD, c.safeKnown
	case c.resetIn <= 0:
		return 0, false
	case c.resetIn >= nearQuotaReset:
		return 0, true
	case !c.safeKnown || c.safeUSD == 0:
		return 0, c.safeKnown
	default:
		urgency := float64(nearQuotaReset-c.resetIn) / float64(scale.maxUrgency)
		return (urgency + c.safeUSD/scale.maxNearSafe) / 2, true
	}
}

func planGroup(group []weightCandidate) []WeightUpdate {
	scale := weightScale{allSafeZero: true}
	for _, c := range group {
		scale.allSafeZero = scale.allSafeZero && c.safeKnown && c.safeUSD == 0
		if c.resetIn > 0 && c.resetIn < nearQuotaReset {
			scale.nearReset = true
			if c.safeUSD > 0 {
				scale.maxUrgency = max(scale.maxUrgency, nearQuotaReset-c.resetIn)
				scale.maxNearSafe = max(scale.maxNearSafe, c.safeUSD)
			}
		}
	}

	scores := make(map[int64]float64, len(group))
	var best float64
	for _, c := range group {
		if score, ok := scale.score(c); ok {
			scores[c.CredentialID] = score
			best = max(best, score)
		}
	}
	minPositive := minAutoWeight
	if scale.nearReset && !scale.allSafeZero {
		minPositive++
	}
	var updates []WeightUpdate
	for _, c := range group {
		score, known := scores[c.CredentialID]
		if !known {
			continue
		}
		weight := minAutoWeight
		if score > 0 {
			// Preserve the existing rounding at half steps. Divide first
			// only when the multiplication exceeds the float range.
			scaled := score * maxAutoWeight / best
			if math.IsInf(scaled, 1) {
				scaled = score / best * maxAutoWeight
			}
			weight = max(minPositive, int(math.Round(scaled)))
		}
		if c.CurrentWeight == nil || *c.CurrentWeight != weight {
			updates = append(updates, WeightUpdate{GroupID: c.GroupID, CredentialID: c.CredentialID, Target: weight})
		}
	}
	return updates
}

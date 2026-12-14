package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	"sync"
	"sync/atomic"
	"time"
)

const (
	minAutoWeight       = 5
	maxAutoWeight       = 100
	nearQuotaReset      = 24 * time.Hour
	weightAdjustTimeout = 45 * time.Second
)

type weightAdjustStatus struct {
	Enabled       bool   `json:"enabled"`
	LastRunAt     int64  `json:"last_run_at_ms,omitempty"`
	Error         string `json:"error,omitempty"`
	FastModeError string `json:"fast_mode_error,omitempty"`
}

type weightAdjuster struct {
	upstream upstream
	enabled  bool
	interval time.Duration
	now      func() time.Time
	fastMode *fastModeStore

	mu     sync.RWMutex
	status weightAdjustStatus
}

func newWeightAdjuster(u upstream, enabled bool, interval time.Duration, now func() time.Time) *weightAdjuster {
	if now == nil {
		now = time.Now
	}
	return &weightAdjuster{
		upstream: u,
		enabled:  enabled,
		interval: interval,
		now:      now,
		fastMode: &fastModeStore{cfg: defaultFastModeConfig()},
		status:   weightAdjustStatus{Enabled: enabled},
	}
}

func (w *weightAdjuster) Status() weightAdjustStatus {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.status
}

func (w *weightAdjuster) Start(ctx context.Context) {
	if !w.enabled || w.interval <= 0 {
		return
	}
	run := func() {
		runCtx, cancel := context.WithTimeout(ctx, weightAdjustTimeout)
		defer cancel()
		_ = w.RunOnce(runCtx)
	}
	run()

	ticker := time.NewTicker(w.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			run()
		}
	}
}

type groupWeightEntry struct {
	credentialID int64
	safeUSD      float64
	safeKnown    bool
	resetIn      time.Duration
}

type plannedWeightUpdate struct {
	groupID      int64
	credentialID int64
	target       int
}

func (w *weightAdjuster) RunOnce(ctx context.Context) error {
	if !w.enabled {
		return nil
	}
	now := w.now()
	snap, err := w.upstream.loadSubscriptionSnapshot(ctx, now)
	if err != nil {
		log.Printf("GPT-Load auto-weight snapshot: %v", err)
		w.recordStatus(now, "订阅账号与额度拉取失败，本轮未调整权重。", "")
		return err
	}

	// Snapshot memberships are sorted by group, then credential.
	var planned []plannedWeightUpdate
	for remaining := snap.Memberships; len(remaining) > 0; {
		end := 1
		for end < len(remaining) && remaining[end].GroupID == remaining[0].GroupID {
			end++
		}
		members := remaining[:end]
		remaining = remaining[end:]
		targets := computeGroupTargetWeights(members, now)
		for _, m := range members {
			target, ok := targets[m.CredentialID]
			if !ok {
				continue
			}
			if m.CurrentWeight != nil && *m.CurrentWeight == target {
				continue
			}
			planned = append(planned, plannedWeightUpdate{
				groupID:      m.GroupID,
				credentialID: m.CredentialID,
				target:       target,
			})
		}
	}

	var failed atomic.Int64
	var wg sync.WaitGroup
	for _, item := range planned {
		wg.Go(func() {
			if err := w.upstream.updateCredentialWeight(ctx, item.groupID, item.credentialID, item.target); err != nil {
				failed.Add(1)
				log.Printf("GPT-Load auto-weight update group=%d credential=%d target=%d: %v", item.groupID, item.credentialID, item.target, err)
			}
		})
	}
	wg.Wait()

	var weightErr error
	var weightErrMsg string
	if count := failed.Load(); count > 0 {
		weightErrMsg = fmt.Sprintf("本轮 %d/%d 个凭据权重更新失败，详见服务端日志。", count, len(planned))
		weightErr = errors.New(weightErrMsg)
	}
	fastCfg := defaultFastModeConfig()
	if w.fastMode != nil {
		fastCfg = w.fastMode.Get()
	}
	fastErr := w.upstream.syncFastMode(ctx, snap, fastCfg)
	var fastErrMsg string
	if fastErr != nil {
		fastErrMsg = fastErr.Error()
	}
	w.recordStatus(now, weightErrMsg, fastErrMsg)
	return errors.Join(weightErr, fastErr)
}

func (w *weightAdjuster) recordStatus(now time.Time, errMsg, fastModeErrMsg string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.status.LastRunAt = now.UnixMilli()
	w.status.Error = errMsg
	w.status.FastModeError = fastModeErrMsg
}

func (w *weightAdjuster) recordFastModeError(errMsg string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.status.FastModeError = errMsg
}

func (o *observation) nextQuotaResetIn(now time.Time) time.Duration {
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

func (w quotaWindow) remainingCents() (float64, bool) {
	if w.usageFetchFailed || w.EstimateUSD == nil || w.UsedUSD == nil {
		return 0, false
	}
	return max(0, math.Round(*w.EstimateUSD*100)-math.Round(*w.UsedUSD*100)), true
}

func computeGroupTargetWeights(members []subscriptionCredentialLink, now time.Time) map[int64]int {
	entries := make([]groupWeightEntry, 0, len(members))
	allSafeZero := true
	var hasNearReset bool
	var maxUrgency time.Duration
	var maxNearSafe float64
	for _, member := range members {
		resetIn := member.Observation.nextQuotaResetIn(now)
		safe, known := member.Observation.remainingSafeQuota()
		allSafeZero = allSafeZero && known && safe == 0
		entries = append(entries, groupWeightEntry{credentialID: member.CredentialID, safeUSD: safe, safeKnown: known, resetIn: resetIn})
		if resetIn > 0 && resetIn < nearQuotaReset {
			hasNearReset = true
			if safe > 0 {
				maxUrgency = max(maxUrgency, nearQuotaReset-resetIn)
				maxNearSafe = max(maxNearSafe, safe)
			}
		}
	}

	scores := make(map[int64]float64, len(entries))
	var bestScore float64
	for i, entry := range entries {
		score := entry.safeUSD
		if allSafeZero {
			remaining, known := members[i].Observation.minQuota(quotaWindow.remainingCents)
			if !known {
				continue
			}
			score = remaining
		} else if hasNearReset {
			switch {
			case entry.resetIn <= 0:
				continue
			case entry.resetIn >= nearQuotaReset:
				score = 0
			case !entry.safeKnown:
				continue
			case entry.safeUSD > 0:
				urgency := nearQuotaReset - entry.resetIn
				score = (float64(urgency)/float64(maxUrgency) + entry.safeUSD/maxNearSafe) / 2
			}
		} else if !entry.safeKnown {
			continue
		}
		scores[entry.credentialID] = score
		bestScore = max(bestScore, score)
	}

	minPositive := minAutoWeight
	if hasNearReset && !allSafeZero {
		minPositive++
	}
	targets := make(map[int64]int, len(scores))
	for credentialID, score := range scores {
		weight := minAutoWeight
		if score > 0 {
			weight = max(minPositive, int(math.Round(score*maxAutoWeight/bestScore)))
		}
		targets[credentialID] = weight
	}
	return targets
}

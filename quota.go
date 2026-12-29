package main

import (
	"context"
	"time"

	"gpt-load-monitor/internal/fastmode"
	"gpt-load-monitor/internal/gptload"
	"gpt-load-monitor/internal/period"
	"gpt-load-monitor/internal/subscription"
	"gpt-load-monitor/internal/usage"
)

type quotaData struct {
	RelativeCostRatio float64 `json:"relative_cost_ratio,omitempty"`
	subscription.Snapshot
	FastMode *fastModeStatus `json:"fast_mode,omitempty"`
}

func (m *subscriptionManager) Quota(ctx context.Context, now time.Time, prices map[string]float64) (quotaData, error) {
	snap, err := loadSubscriptionSnapshot(ctx, m.upstream, now)
	if err != nil {
		return quotaData{}, err
	}
	return quotaData{
		Snapshot:          snap.Snapshot,
		FastMode:          m.fastStatus(ctx, snap, m.fastMode.Snapshot().Value),
		RelativeCostRatio: snap.RelativeCostRatio(prices),
	}, nil
}

type subscriptionSnapshot struct {
	subscription.Snapshot
	FastTargets []fastmode.Target
	FastTotals  subscription.Totals
}

func loadSubscriptionSnapshot(ctx context.Context, u *gptload.Client, now time.Time) (subscriptionSnapshot, error) {
	groupsResp, err := u.Groups(ctx)
	if err != nil {
		return subscriptionSnapshot{}, err
	}

	var groups []subscription.GroupCredentials
	for _, group := range groupsResp.Items {
		if group.IsSubscription() {
			groups = append(groups, subscription.GroupCredentials{Group: group})
		}
	}
	errs := make([]error, len(groups))
	runRequestBatch(len(groups), func(i int) {
		g := &groups[i]
		g.Items, g.ObservedAt, errs[i] = u.GroupCredentials(ctx, g.Group.ID)
	})
	for _, err := range errs {
		if err != nil {
			return subscriptionSnapshot{}, err
		}
	}
	snap := subscriptionSnapshot{
		Snapshot:    subscription.Aggregate(groupsResp.ObservedAt, groups),
		FastTargets: fastmode.Targets(groupsResp.Items),
	}
	load := func(span period.Span, ids []int64) []*usage.Summary {
		results := make([]*usage.Summary, len(ids))
		runRequestBatch(len(ids), func(i int) {
			summary, err := u.CredentialUsage(ctx, span, ids[i])
			if err == nil {
				results[i] = &summary
			}
		})
		return results
	}
	runRequestBatch(len(snap.Items), func(i int) {
		snap.Items[i].Enrich(now, load)
	})
	groupIDs := make(map[int64]bool, len(snap.FastTargets))
	for _, target := range snap.FastTargets {
		groupIDs[target.GroupID] = true
	}
	snap.FastTotals = snap.Totals(groupIDs)
	return snap, nil
}

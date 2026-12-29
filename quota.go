package main

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"sync"
	"time"

	"gpt-load-monitor/internal/subscription"
	"gpt-load-monitor/internal/usage"
)

const (
	credentialPageSize = 100
	maxCredentialPages = 1000
)

type subscriptionSnapshot struct {
	subscription.Snapshot
	FastTargets []fastModeTargetGroup
	FastTotals  subscription.Totals
}

type fastModeTargetGroup struct {
	GroupID int64
	Models  []string
}

type upstreamModernGroups struct {
	ObservedAt int64                `json:"observed_at_ms"`
	Items      []subscription.Group `json:"items"`
}

type upstreamGroupCredentials struct {
	ObservedAt int64                     `json:"observed_at_ms"`
	Items      []subscription.Credential `json:"items"`
	Pagination struct {
		Page       int `json:"page"`
		PageSize   int `json:"page_size"`
		TotalItems int `json:"total_items"`
		TotalPages int `json:"total_pages"`
	} `json:"pagination"`
}

func (u upstream) loadSubscriptionSnapshot(ctx context.Context, now time.Time) (subscriptionSnapshot, error) {
	groupsResp, err := fetchUpstream[upstreamModernGroups](ctx, u, "/api/modern/groups")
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
	var wg sync.WaitGroup
	for i := range groups {
		wg.Go(func() {
			g := &groups[i]
			g.Items, g.ObservedAt, errs[i] = u.fetchGroupCredentialsAllPages(ctx, g.Group.ID)
		})
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return subscriptionSnapshot{}, err
		}
	}
	snap := subscriptionSnapshot{
		Snapshot:    subscription.Aggregate(groupsResp.ObservedAt, groups),
		FastTargets: groupsResp.fastModeTargets(),
	}
	load := func(span usage.Span, ids []int64) []*usage.Summary {
		results := make([]*usage.Summary, len(ids))
		var group sync.WaitGroup
		for i, id := range ids {
			group.Go(func() {
				summary, err := u.readUsageSummary(ctx, span, url.Values{"credential_id": {strconv.FormatInt(id, 10)}})
				if err == nil {
					results[i] = &summary
				}
			})
		}
		group.Wait()
		return results
	}
	for i := range snap.Items {
		wg.Go(func() { snap.Items[i].Enrich(now, load) })
	}
	wg.Wait()
	groupIDs := make(map[int64]bool, len(snap.FastTargets))
	for _, target := range snap.FastTargets {
		groupIDs[target.GroupID] = true
	}
	snap.FastTotals = snap.Totals(groupIDs)
	return snap, nil
}

func (u upstream) fetchGroupCredentialsAllPages(ctx context.Context, groupID int64) ([]subscription.Credential, int64, error) {
	var all []subscription.Credential
	var observedAtMS int64
	for page := 1; page <= maxCredentialPages; page++ {
		path := fmt.Sprintf("/api/modern/groups/%d/credentials?page=%d&page_size=%d", groupID, page, credentialPageSize)
		resp, err := fetchUpstream[upstreamGroupCredentials](ctx, u, path)
		if err != nil {
			return nil, 0, err
		}
		observedAtMS = max(observedAtMS, resp.ObservedAt)
		all = append(all, resp.Items...)
		if len(resp.Items) == 0 || page >= resp.Pagination.TotalPages {
			break
		}
	}
	return all, observedAtMS, nil
}

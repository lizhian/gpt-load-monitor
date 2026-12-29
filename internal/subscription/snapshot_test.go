package subscription_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"gpt-load-monitor/internal/period"
	"gpt-load-monitor/internal/subscription"
	"gpt-load-monitor/internal/usage"
)

func TestMembershipAndBillingUseDifferentEligibility(t *testing.T) {
	enabled := subscription.Group{ID: 2, Enabled: true, ConnectionType: " Subscription ", ChannelID: " Codex "}
	paused := enabled
	paused.ID, paused.Enabled = 1, false
	if !enabled.CanUseResetCredits() || paused.CanUseResetCredits() {
		t.Fatal("reset credit eligibility ignored group status")
	}
	byName := enabled
	byName.ChannelID, byName.ChannelName = "", "codex"
	if !byName.IsSubscription() || byName.CanUseResetCredits() {
		t.Fatal("a channel display name cannot authorize a reset")
	}
	var creds []subscription.Credential
	if err := json.Unmarshal([]byte(`[
		{"credential_id":1,"account":{"email":"one@example.com"},"auth_state":"ready","observation":{"observed_at_ms":10000000}},
		{"credential_id":2,"account":{"email":"ONE@example.com"},"name":"Alice","weight_manual":5,"weight":100,"auth_state":"pending",
		 "observation":{"observed_at_ms":9000000,"snapshot":{"quota_windows":[{"unit":"percent","scope":"account","window_seconds":18000,"reset_at_ms":18000000,"utilization":0.25,"label_key":"private"}]}}},
		{"credential_id":3,"account":{"email":"one@example.com"},"configured_status":"disabled","auth_state":"ready"},
		{"credential_id":4,"account":{"email":"two@example.com"},"configured_status":"disabled"}
	]`), &creds); err != nil {
		t.Fatal(err)
	}
	if creds[1].Ready() || creds[2].Ready() || !creds[0].Ready() {
		t.Fatal("incorrect credit readiness")
	}
	snap := subscription.Aggregate(1, []subscription.GroupCredentials{
		{Group: paused, ObservedAt: 5, Items: creds[:1]},
		{Group: enabled, ObservedAt: 2, Items: creds[1:]},
	})
	if snap.ObservedAt != 5 || len(snap.Items) != 1 || snap.Items[0].Credential.ID != 2 || *snap.Items[0].Credential.Weight != 5 {
		t.Fatalf("snapshot: %+v", snap)
	}
	now := time.UnixMilli(9000000)
	var calls int
	snap.Items[0].Enrich(now, func(span period.Span, ids []int64) []*usage.Summary {
		calls++
		if span != (period.Span{From: 0, To: 9000000}) || !slices.Equal(ids, []int64{1, 2, 3}) {
			t.Fatalf("billing span=%+v ids=%v", span, ids)
		}
		return []*usage.Summary{{Totals: usage.Totals{Cost: "1000000000"}}, {Totals: usage.Totals{Cost: "2000000000"}}, {Totals: usage.Totals{Cost: "0"}}}
	})
	if calls != 1 {
		t.Fatalf("billing calls=%d", calls)
	}
	if totals := snap.Totals(map[int64]bool{2: true}); totals.TotalSafeUSD == nil || *totals.TotalSafeUSD != 3 {
		t.Fatalf("totals: %+v", totals)
	}
	if snap.Totals(map[int64]bool{1: true}).TotalSafeUSD != nil {
		t.Error("disabled group counted")
	}
	want := []subscription.WeightUpdate{{GroupID: 2, CredentialID: 2, Target: 100}}
	if got := snap.WeightUpdates(now); !slices.Equal(got, want) {
		t.Errorf("updates=%+v", got)
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"@example.com", "Alice", "private", "credentialIDs", "members", "auth_state", "label_key"} {
		if strings.Contains(string(raw), private) {
			t.Errorf("snapshot leaked %q", private)
		}
	}
}

func TestWeightPlansDoNotDependOnGroupOrder(t *testing.T) {
	groups := []subscription.GroupCredentials{
		{Group: subscription.Group{ID: 7, Enabled: true}, Items: []subscription.Credential{{ID: 25}, {ID: 12}}},
		{Group: subscription.Group{ID: 2, Enabled: true}, Items: []subscription.Credential{{ID: 17}, {ID: 11}}},
	}
	unchanged := 50
	groups[0].Items[0].Weight = &unchanged
	usd := func(v float64) *float64 { return &v }
	priced := map[int64]subscription.Window{
		25: {SafeUSD: usd(12)}, 12: {SafeUSD: usd(24)},
		17: {SafeUSD: usd(0), EstimateUSD: usd(100), UsedUSD: usd(70)},
		11: {AheadUSD: usd(3), EstimateUSD: usd(100), UsedUSD: usd(85)},
	}
	want := []subscription.WeightUpdate{{GroupID: 2, CredentialID: 11, Target: 50}, {GroupID: 2, CredentialID: 17, Target: 100}, {GroupID: 7, CredentialID: 12, Target: 100}}
	for range 2 {
		snap := subscription.Aggregate(0, groups)
		for i := range snap.Items {
			cred := &snap.Items[i].Credential
			cred.Observation = &subscription.Observation{Snapshot: &subscription.ObservedQuota{Windows: []subscription.Window{priced[cred.ID]}}}
		}
		if got := snap.WeightUpdates(time.UnixMilli(1000)); !slices.Equal(got, want) {
			t.Fatalf("updates=%+v", got)
		}
		slices.Reverse(groups)
	}
}

func TestUpstreamCannotSupplyCalculatedQuota(t *testing.T) {
	var cred subscription.Credential
	if err := json.Unmarshal([]byte(`{"credential_id":8,"weight":60,"observation":{"snapshot":{
		"plan_summary":{"name":"Plus"},"quota_windows":[
			{"unit":"percent","window_seconds":604800,"remaining":75,"safe_level_percent":90,
			 "estimated_limit_usd":1000,"used_amount_usd":40,"safe_amount_usd":500,"pricing_incomplete":true}]}}}`), &cred); err != nil {
		t.Fatal(err)
	}
	snap := subscription.Aggregate(0, []subscription.GroupCredentials{{
		Group: subscription.Group{ID: 1, Enabled: true}, Items: []subscription.Credential{cred},
	}})
	now := time.UnixMilli(9000000)
	snap.Items[0].Enrich(now, func(period.Span, []int64) []*usage.Summary {
		t.Fatal("a window without a reset has no billing interval")
		return nil
	})
	window := snap.Items[0].Credential.Observation.Snapshot.Windows[0]
	if window.Remaining == nil || *window.Remaining != 75 || window.SafeLevel != nil || window.UsedUSD != nil ||
		window.SafeUSD != nil || window.EstimateUSD != nil || window.Incomplete {
		t.Errorf("unexpected projected window: %+v", window)
	}
	if got := snap.WeightUpdates(now); len(got) != 0 {
		t.Errorf("unpriced credentials changed weight: %+v", got)
	}
	if got := snap.Totals(map[int64]bool{1: true}); got.TotalSafeUSD != nil {
		t.Errorf("unpriced quota changed Fast mode: %v", *got.TotalSafeUSD)
	}
	if got := snap.RelativeCostRatio(map[string]float64{"plus": 20}); got != 0 {
		t.Errorf("unpriced quota established a conversion ratio: %v", got)
	}
}

func TestSnapshotOwnsObservationAndReplacesEstimates(t *testing.T) {
	var cred subscription.Credential
	if err := json.Unmarshal([]byte(`{"credential_id":9,"observation":{"observed_at_ms":9000000,"snapshot":{
		"plan_summary":{"name":"Plus"},"reset_credits_available":3,"quota_windows":[
			{"unit":"percent","window_seconds":18000,"reset_at_ms":18000000,"utilization":0.25,"remaining":75,"used":1,"limit":4}]}}}`), &cred); err != nil {
		t.Fatal(err)
	}
	snap := subscription.Aggregate(0, []subscription.GroupCredentials{{
		Group: subscription.Group{ID: 1, Enabled: true}, Items: []subscription.Credential{cred},
	}})
	source := cred.Observation.Snapshot
	source.Plan.Name = "changed"
	*source.ResetCreditsAvailable = 0
	*source.Windows[0].Utilization = .8
	*source.Windows[0].ResetAt = 1
	*source.Windows[0].Remaining = 0
	*source.Windows[0].Used = 0
	*source.Windows[0].Limit = 0
	a := &snap.Items[0]
	view := a.Credential.Observation.Snapshot
	w := &view.Windows[0]
	if view.Plan.Name != "Plus" || *view.ResetCreditsAvailable != 3 || *w.Utilization != .25 || *w.ResetAt != 18000000 || *w.Remaining != 75 || *w.Used != 1 || *w.Limit != 4 {
		t.Error("observation still aliases the source credential")
	}
	load := func(period.Span, []int64) []*usage.Summary {
		return []*usage.Summary{{Totals: usage.Totals{Cost: "1000000000"}}}
	}
	a.Enrich(time.UnixMilli(9000000), load)
	if w.SafeUSD == nil || *w.SafeUSD != 1 || w.AheadUSD != nil {
		t.Errorf("first estimate: %+v", w)
	}
	a.Enrich(time.UnixMilli(900000), load)
	if w.SafeUSD != nil || w.AheadUSD == nil || *w.AheadUSD != .8 {
		t.Errorf("crossed safety line: %+v", w)
	}
	a.Enrich(time.UnixMilli(9000000), func(period.Span, []int64) []*usage.Summary { return []*usage.Summary{nil} })
	if w.EstimateUSD != nil || w.SafeUSD != nil || w.AheadUSD != nil || w.UsedUSD != nil || !w.Incomplete {
		t.Errorf("failed refresh kept an estimate: %+v", w)
	}
	a.Enrich(time.UnixMilli(9000000), load)
	if w.Incomplete || snap.Totals(map[int64]bool{1: true}).TotalSafeUSD == nil {
		t.Error("a successful refresh kept the earlier failure")
	}
}

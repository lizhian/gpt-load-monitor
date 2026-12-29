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
	var groups []subscription.GroupCredentials
	if err := json.Unmarshal([]byte(`[
		{"Group":{"id":7,"connection_type":"subscription","enabled":true},"Items":[
			{"credential_id":25,"weight":50,"observation":{"snapshot":{"quota_windows":[{"safe_amount_usd":12}]}}},
			{"credential_id":12,"weight":1,"observation":{"snapshot":{"quota_windows":[{"safe_amount_usd":24}]}}}]},
		{"Group":{"id":2,"connection_type":"subscription","enabled":true},"Items":[
			{"credential_id":17,"weight":5,"observation":{"snapshot":{"quota_windows":[{"safe_amount_usd":0,"estimated_limit_usd":100,"used_amount_usd":70}]}}},
			{"credential_id":11,"observation":{"snapshot":{"quota_windows":[{"ahead_amount_usd":3,"estimated_limit_usd":100,"used_amount_usd":85}]}}}]}
	]`), &groups); err != nil {
		t.Fatal(err)
	}
	want := []subscription.WeightUpdate{{GroupID: 2, CredentialID: 11, Target: 50}, {GroupID: 2, CredentialID: 17, Target: 100}, {GroupID: 7, CredentialID: 12, Target: 100}}
	for range 2 {
		snap := subscription.Aggregate(0, groups)
		if got := snap.WeightUpdates(time.UnixMilli(1000)); !slices.Equal(got, want) {
			t.Fatalf("updates=%+v", got)
		}
		slices.Reverse(groups)
	}
}

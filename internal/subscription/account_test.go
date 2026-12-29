package subscription

import (
	"encoding/json"
	"math"
	"testing"
	"time"
)

func TestAccountSelectionContracts(t *testing.T) {
	var creds []Credential
	if err := json.Unmarshal([]byte(`[
		{"credential_id":1,"account":{"email":" A@Example.net "},"configured_status":"","effective_status":"disabled"},
		{"credential_id":2,"observation":{"snapshot":{"account_summary":{"email":"a@example.NET"}}},"configured_status":"active","effective_status":"disabled"},
		{"credential_id":3,"configured_status":"disabled","effective_status":"available"},
		{"credential_id":4}
	]`), &creds); err != nil {
		t.Fatal(err)
	}
	if (Group{ChannelID: "codex"}).AccountKey(creds[0]) != (Group{ChannelID: "codex"}).AccountKey(creds[1]) ||
		(Group{ChannelID: "claude"}).AccountKey(creds[0]) == (Group{ChannelID: "codex"}).AccountKey(creds[1]) ||
		(Group{ChannelID: "codex"}).AccountKey(creds[2]) == (Group{ChannelID: "codex"}).AccountKey(creds[3]) {
		t.Fatal("account identity must use normalized email or credential ID within the channel")
	}
	for i, want := range []bool{false, true, false, true} {
		if got := creds[i].active(); got != want {
			t.Errorf("active[%d]=%t", i, got)
		}
	}
}

func TestSafetyLineBusinessHours(t *testing.T) {
	// Monday 09:00 in Beijing.
	start := time.Date(2026, 11, 23, 1, 0, 0, 0, time.UTC)
	reset := start.Add(7 * 24 * time.Hour)
	for _, tc := range []struct {
		after time.Duration
		want  float64
	}{
		{-1, 0}, {0, 0}, {90 * time.Minute, 3}, {9 * time.Hour, 18}, {17 * time.Hour, 18}, {5*24*time.Hour + 9*time.Hour, 95}, {7*24*time.Hour - 12*time.Hour, 100},
	} {
		if got := quotaSafeLevel(start, reset, start.Add(tc.after), true); got != tc.want {
			t.Errorf("%v: got %v, want %v", tc.after, got, tc.want)
		}
	}
	if got := quotaSafeLevel(start, start.Add(5*time.Hour), start.Add(time.Hour), false); got != 20 {
		t.Errorf("short window: %v", got)
	}
}

func TestRelativeCostRatio(t *testing.T) {
	prices := map[string]float64{"plus": 20, "pro100": 90, "pro200": 200, "team": 30}
	account := func(name string, windows ...Window) Account {
		var obs Observation
		if err := json.Unmarshal([]byte(`{"snapshot":{"plan_summary":{}}}`), &obs); err != nil {
			t.Fatal(err)
		}
		obs.Snapshot.Plan.Name = name
		obs.Snapshot.Windows = windows
		return Account{Credential: DisplayCredential{Observation: &obs}}
	}
	weekly := Window{WindowReading: WindowReading{Unit: "percent", Seconds: WeekSeconds}, EstimateUSD: roundedUSD(100)}
	partial := weekly
	partial.Incomplete = true
	short := weekly
	short.Seconds = 18000
	items := []Account{{}, account("Unknown", weekly), account("Plus", short), account("Pro")}
	if got := (Snapshot{Items: items}).RelativeCostRatio(prices); got != 0 {
		t.Errorf("no usable accounts: got %v", got)
	}
	items = append(items, account("Pro 5x", partial), account("Team", weekly, weekly), account("Pro", weekly))
	if got, want := (Snapshot{Items: items}).RelativeCostRatio(prices), (90.+30+200)*12/(300*52); got != want {
		t.Errorf("ratio = %v, want %v", got, want)
	}
}

func TestFastModeResetCredits(t *testing.T) {
	count := int64(2)
	other := int64(8)
	snap := Snapshot{Items: []Account{
		{members: []membership{{GroupID: 1}, {GroupID: 2}}},
		{members: []membership{{GroupID: 2}}},
		{members: []membership{{GroupID: 3}}},
	}}
	targets := map[int64]bool{1: true, 2: true}
	snap.Items[0].Credential.Observation = &Observation{Snapshot: &ObservedQuota{ResetCreditsAvailable: &count}}
	snap.Items[2].Credential.Observation = &Observation{Snapshot: &ObservedQuota{ResetCreditsAvailable: &other}}
	totals := snap.Totals(targets)
	if totals.TotalSafeUSD != nil || totals.TotalResetCredits == nil || *totals.TotalResetCredits != 2 {
		t.Fatalf("unexpected totals: %+v", totals)
	}
	snap.Items[0].Credential.Observation = nil
	if snap.Totals(targets).TotalResetCredits != nil {
		t.Fatal("missing counts must remain unknown")
	}
}

func TestAggregateOverflowsStayUnknownWithoutHidingOtherTotals(t *testing.T) {
	account := func(count int64, safe float64) Account {
		return Account{members: []membership{{GroupID: 1}}, Credential: DisplayCredential{
			Observation: &Observation{Snapshot: &ObservedQuota{
				ResetCreditsAvailable: &count, Windows: []Window{{WindowReading: WindowReading{Unit: "percent", Seconds: WeekSeconds}, SafeUSD: &safe}},
			}},
		}}
	}
	totals := func(items ...Account) Totals { return (Snapshot{Items: items}).Totals(map[int64]bool{1: true}) }
	if v := totals(account(math.MaxInt64-1, 1), account(1, 1)); v.TotalResetCredits == nil || *v.TotalResetCredits != math.MaxInt64 {
		t.Errorf("maximum representable count lost: %+v", v)
	}
	if v := totals(account(math.MaxInt64, 1), account(1, 1), account(2, 1)); v.TotalResetCredits != nil || v.TotalSafeUSD == nil || *v.TotalSafeUSD != 3 {
		t.Errorf("wrapped or partial count published: %+v", v)
	}
	v := totals(account(1, 1e306), account(1, 1e306))
	if _, err := json.Marshal(v); err != nil || v.TotalSafeUSD != nil || v.TotalResetCredits == nil || *v.TotalResetCredits != 2 {
		t.Errorf("unsafe total breaks dashboard JSON: %+v %v", v, err)
	}
}

func TestBalanceWeightScaling(t *testing.T) {
	for _, tc := range []struct {
		name           string
		highest, other float64
		want           int
	}{
		{"large balances", 1e306, 5e305, 50},
		// Dividing 29 by 200 before multiplying by 100 rounds down to
		// 14.499999999999998 instead of the exact half step.
		{"half step", 2, .29, 15},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var items []Account
			for i, estimate := range []float64{tc.highest, tc.other} {
				window := Window{
					WindowReading: WindowReading{Unit: "percent", Seconds: WeekSeconds},
					SafeUSD:       new(float64), UsedUSD: new(float64), EstimateUSD: &estimate,
				}
				obs := &Observation{Snapshot: &ObservedQuota{Windows: []Window{window}}}
				items = append(items, Account{
					members:    []membership{{GroupID: 1, CredentialID: int64(i + 1)}},
					Credential: DisplayCredential{Observation: obs},
				})
			}
			got := (Snapshot{Items: items}).WeightUpdates(time.Unix(0, 0))
			if len(got) != 2 || got[0].Target != 100 || got[1].Target != tc.want {
				t.Errorf("weights=%+v, want 100 and %d", got, tc.want)
			}
		})
	}
}

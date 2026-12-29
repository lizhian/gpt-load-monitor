package subscription

import (
	"testing"
	"time"
)

func freshCreditObservation() CredentialObservation {
	remaining, credits := 1.0, int64(2)
	justExpired, nearest, later := int64(1000000), int64(1600000), int64(1600001)
	return CredentialObservation{State: "fresh", Snapshot: &CredentialSnapshot{
		ResetCreditsAvailable: &credits,
		Windows:               []CredentialWindow{{WindowReading: WindowReading{Scope: "account", Unit: "percent", Remaining: &remaining, Seconds: WeekSeconds}}},
		ResetCredits:          []ResetCredit{{}, {ExpiresAtMS: &later}, {ExpiresAtMS: &justExpired}, {ExpiresAtMS: &nearest}},
	}}
}

func TestResetCreditTrigger(t *testing.T) {
	now := time.UnixMilli(1000000)
	for _, tc := range []struct {
		name, mode, window string
		mutate             func(*CredentialWindow)
		want               string
	}{
		{"manual", "manual", "weekly", nil, ""},
		{"weekly inclusive", "quota", "weekly", nil, "quota:weekly:0"},
		{"both weekly", "quota", "both", nil, "quota:weekly:0"},
		{"five hours", "quota", "five_hour", func(w *CredentialWindow) { w.Seconds = 18000 }, "quota:five_hour:0"},
		{"both session", "quota", "both", func(w *CredentialWindow) { w.Seconds, w.LabelKey = 0, "session" }, "quota:five_hour:0"},
		{"weekly label", "quota", "weekly", func(w *CredentialWindow) { w.Seconds, w.LabelKey = 0, "weekly" }, "quota:weekly:0"},
		{"unknown seconds", "quota", "both", func(w *CredentialWindow) { w.Seconds, w.LabelKey = 42, "weekly" }, ""},
		{"unknown label", "quota", "both", func(w *CredentialWindow) { w.Seconds, w.LabelKey = 0, "daily" }, ""},
		{"wrong window", "quota", "five_hour", nil, ""},
		{"wrong scope", "quota", "weekly", func(w *CredentialWindow) { w.Scope = "" }, ""},
		{"wrong unit", "quota", "weekly", func(w *CredentialWindow) { w.Unit = "usd" }, ""},
		{"above", "quota", "weekly", func(w *CredentialWindow) { *w.Remaining = 1.01 }, ""},
		{"missing remaining", "quota", "weekly", func(w *CredentialWindow) { w.Remaining = nil }, ""},
		{"expired window", "quota", "weekly", func(w *CredentialWindow) { reset := now.UnixMilli(); w.ResetAt = &reset }, ""},
		{"future reset", "quota", "weekly", func(w *CredentialWindow) { reset := now.UnixMilli() + 1; w.ResetAt = &reset }, "quota:weekly:1000001"},
		{"nearest inclusive", "expiry", "weekly", nil, "expiry:1600000"},
		{"either prioritizes expiry", "either", "weekly", nil, "expiry:1600000"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			obs := freshCreditObservation()
			if tc.mutate != nil {
				tc.mutate(&obs.Snapshot.Windows[0])
			}
			p := CreditPolicy{Mode: tc.mode, Percent: 1, Window: tc.window, Minutes: 10}
			if got := p.Trigger(&obs, now); got != tc.want {
				t.Errorf("trigger=%q, want %q", got, tc.want)
			}
		})
	}
}

func TestNoEligibleCreditExpiry(t *testing.T) {
	now := time.UnixMilli(1000000)
	obs := freshCreditObservation()
	// Only expired, unknown and out-of-range cards remain.
	obs.Snapshot.ResetCredits = obs.Snapshot.ResetCredits[:3]
	p := CreditPolicy{Mode: "expiry", Percent: 1, Window: "weekly", Minutes: 10}
	if got := p.Trigger(&obs, now); got != "" {
		t.Errorf("expired cards triggered %q", got)
	}
	p.Mode = "either"
	if got := p.Trigger(&obs, now); got != "quota:weekly:0" {
		t.Errorf("lost quota fallback: %q", got)
	}
}

func TestResetCreditRequiresFreshPositiveBalance(t *testing.T) {
	now := time.UnixMilli(1000000)
	p := CreditPolicy{Mode: "either", Percent: 1, Window: "both", Minutes: 10}
	if p.Trigger(nil, now) != "" {
		t.Fatal("nil observation triggered")
	}
	for name, change := range map[string]func(*CredentialObservation){
		"stale":            func(o *CredentialObservation) { o.State = "stale" },
		"last error":       func(o *CredentialObservation) { o.LastErrorCode = "failed" },
		"zero":             func(o *CredentialObservation) { *o.Snapshot.ResetCreditsAvailable = 0 },
		"missing count":    func(o *CredentialObservation) { o.Snapshot.ResetCreditsAvailable = nil },
		"missing snapshot": func(o *CredentialObservation) { o.Snapshot = nil },
	} {
		t.Run(name, func(t *testing.T) {
			obs := freshCreditObservation()
			change(&obs)
			if got := p.Trigger(&obs, now); got != "" {
				t.Errorf("unexpected trigger %q", got)
			}
		})
	}
}

func TestWeeklyResetGuard(t *testing.T) {
	now := time.UnixMilli(1000000)
	for _, tc := range []struct {
		name, mode, window string
		guard, left        int
		want               string
	}{
		{"outside", "quota", "weekly", 180, 181, "quota:weekly:11860000"},
		{"inclusive", "quota", "weekly", 180, 180, ""},
		{"five hour first", "quota", "both", 180, 5, ""},
		{"five hour only", "quota", "five_hour", 60, 60, ""},
		{"ignore session reset", "quota", "five_hour", 180, 4320, "quota:five_hour:1300000"},
		{"disabled", "quota", "weekly", 0, 5, "quota:weekly:1300000"},
		{"expiry wins", "either", "both", 180, 5, "expiry:1600000"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			obs := freshCreditObservation()
			weekly := obs.Snapshot.Windows[0]
			session := weekly
			session.Seconds = 5 * 3600
			sessionReset := now.Add(5 * time.Minute).UnixMilli()
			weeklyReset := now.Add(time.Duration(tc.left) * time.Minute).UnixMilli()
			session.ResetAt, weekly.ResetAt = &sessionReset, &weeklyReset
			if tc.window == "five_hour" {
				weekly.Seconds, weekly.LabelKey, weekly.Remaining = 0, "weekly", nil
			}
			obs.Snapshot.Windows = []CredentialWindow{session, weekly}
			p := CreditPolicy{Mode: tc.mode, Percent: 1, Window: tc.window, Minutes: 10, WeeklyResetGuardMinutes: tc.guard}
			if got := p.Trigger(&obs, now); got != tc.want {
				t.Errorf("trigger = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestCreditPolicyLimits(t *testing.T) {
	defaults := DefaultCreditPolicy()
	if err := defaults.Validate(); err != nil || defaults.Mode != "manual" {
		t.Fatalf("unsafe default: %+v, %v", defaults, err)
	}
	upper := CreditPolicy{Mode: "either", Percent: MaxCreditPercent, Window: "both", Minutes: MaxCreditMinutes, WeeklyResetGuardMinutes: MaxCreditMinutes}
	if err := upper.Validate(); err != nil {
		t.Fatalf("upper boundary: %v", err)
	}
	for name, change := range map[string]func(*CreditPolicy){
		"mode":                  func(p *CreditPolicy) { p.Mode = "other" },
		"percent":               func(p *CreditPolicy) { p.Percent++ },
		"window":                func(p *CreditPolicy) { p.Window = "day" },
		"expiry overflow":       func(p *CreditPolicy) { p.Minutes++ },
		"weekly guard overflow": func(p *CreditPolicy) { p.WeeklyResetGuardMinutes++ },
	} {
		policy := upper
		change(&policy)
		if policy.Validate() == nil {
			t.Errorf("accepted invalid %s", name)
		}
	}
}

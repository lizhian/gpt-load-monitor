package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"gpt-load-monitor/internal/gptload"
	"gpt-load-monitor/internal/subscription"
)

func TestResetCreditPolicyStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data", "policy.json")
	cfg := config{resetCreditPolicyFile: path}
	store, err := openStores(cfg)
	if err != nil || store.resetCredits.Snapshot().Value != (subscription.CreditPolicy{Mode: "manual", Percent: 1, Window: "weekly", Minutes: 10, WeeklyResetGuardMinutes: 180}) {
		t.Fatalf("defaults = %+v, err = %v", store, err)
	}
	percent, window, minutes, guard := 0, "both", 153722867, 0
	if _, err := store.resetCredits.Apply(resetCreditPolicyInput{ptr("either"), &percent, &window, &minutes, &guard}); err != nil {
		t.Fatal(err)
	}
	reloaded, err := openStores(config{resetCreditPolicyFile: path})
	if err != nil || reloaded.resetCredits.Snapshot().Value != (subscription.CreditPolicy{Mode: "either", Percent: 0, Window: "both", Minutes: 153722867, WeeklyResetGuardMinutes: 0}) {
		t.Fatalf("reloaded = %+v, err = %v", reloaded, err)
	}
	const valid = `{"mode":"quota","percent":99,"window":"five_hour","minutes":1}`
	if err := os.WriteFile(path, []byte(valid), 0600); err != nil {
		t.Fatal(err)
	}
	legacy, err := openStores(config{resetCreditPolicyFile: path})
	if err != nil || legacy.resetCredits.Snapshot().Value.WeeklyResetGuardMinutes != 180 {
		t.Fatalf("legacy policy = %+v, err = %v", legacy, err)
	}
	for _, invalid := range []string{
		"", "null", "{}", valid + " {}", valid + " x", strings.Replace(valid, "99", "null", 1),
		strings.Replace(valid, `"percent":99,`, "", 1), strings.Replace(valid, "quota", "auto", 1),
		strings.Replace(valid, "99", "100", 1), strings.Replace(valid, "five_hour", "daily", 1),
		strings.Replace(valid, ":1}", ":0}", 1), strings.Replace(valid, "}", `,"extra":true}`, 1),
	} {
		if err := os.WriteFile(path, []byte(invalid), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := newApp(cfg, time.Now, nil); err == nil {
			t.Errorf("startup accepted %q", invalid)
		}
	}
}

const creditObservation = `{"state":"fresh","last_attempt_at_ms":1000000,"snapshot":{"reset_credits_available":2,
	"quota_windows":[{"scope":"account","unit":"percent","remaining":1,"window_seconds":604800}],
	"reset_credits":[{},{"expires_at_ms":1600001},{"expires_at_ms":1000000},{"expires_at_ms":1600000}]}}`

func TestResetCreditTrigger(t *testing.T) {
	now := time.UnixMilli(1000000)
	for _, tc := range []struct {
		name, mode, window, old, replacement, want string
	}{
		{"manual", "manual", "weekly", "", "", ""},
		{"weekly inclusive", "quota", "weekly", "", "", "quota:weekly:0"},
		{"both weekly", "quota", "both", "", "", "quota:weekly:0"},
		{"five hours", "quota", "five_hour", "604800", "18000", "quota:five_hour:0"},
		{"both session", "quota", "both", "604800", `0,"label_key":"session"`, "quota:five_hour:0"},
		{"weekly label", "quota", "weekly", "604800", `0,"label_key":"weekly"`, "quota:weekly:0"},
		{"unknown seconds", "quota", "both", "604800", `42,"label_key":"weekly"`, ""},
		{"unknown label", "quota", "both", "604800", `0,"label_key":"daily"`, ""},
		{"wrong window", "quota", "five_hour", "", "", ""},
		{"wrong scope", "quota", "weekly", "account", "", ""},
		{"wrong unit", "quota", "weekly", "percent", "usd", ""},
		{"above", "quota", "weekly", `"remaining":1`, `"remaining":1.01`, ""},
		{"missing remaining", "quota", "weekly", `"remaining":1`, `"remaining":null`, ""},
		{"expired window", "quota", "weekly", "604800", `604800,"reset_at_ms":1000000`, ""},
		{"future reset", "quota", "weekly", "604800", `604800,"reset_at_ms":1000001`, "quota:weekly:1000001"},
		{"nearest inclusive", "expiry", "weekly", "", "", "expiry:1600000"},
		{"expired cards", "expiry", "weekly", "1600000", "999999", ""},
		{"either prioritizes expiry", "either", "weekly", "", "", "expiry:1600000"},
		{"either falls back", "either", "weekly", "1600000", "1600001", "quota:weekly:0"},
		{"stale", "either", "both", "fresh", "stale", ""},
		{"last error", "either", "both", `"fresh"`, `"fresh","last_error_code":"failed"`, ""},
		{"zero", "either", "both", "available\":2", "available\":0", ""},
		{"missing count", "either", "both", "available\":2", "available\":null", ""},
		{"missing snapshot", "either", "both", "snapshot", "absent", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var obs subscription.CredentialObservation
			if err := json.Unmarshal([]byte(strings.Replace(creditObservation, tc.old, tc.replacement, 1)), &obs); err != nil {
				t.Fatal(err)
			}
			p := subscription.CreditPolicy{Mode: tc.mode, Percent: 1, Window: tc.window, Minutes: 10, WeeklyResetGuardMinutes: 0}
			if got := p.Trigger(&obs, now); got != tc.want {
				t.Errorf("trigger = %q, want %q", got, tc.want)
			}
		})
	}
	if (subscription.CreditPolicy{Mode: "quota"}).Trigger(nil, now) != "" {
		t.Fatal("nil observation triggered")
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
			var obs subscription.CredentialObservation
			if err := json.Unmarshal([]byte(creditObservation), &obs); err != nil {
				t.Fatal(err)
			}
			weekly := obs.Snapshot.Windows[0]
			session := weekly
			session.Seconds = 5 * 3600
			sessionReset := now.Add(5 * time.Minute).UnixMilli()
			weeklyReset := now.Add(time.Duration(tc.left) * time.Minute).UnixMilli()
			session.ResetAt, weekly.ResetAt = &sessionReset, &weeklyReset
			if tc.window == "five_hour" {
				weekly.Seconds, weekly.LabelKey, weekly.Remaining = 0, "weekly", nil
			}
			obs.Snapshot.Windows = []subscription.CredentialWindow{session, weekly}
			p := subscription.CreditPolicy{Mode: tc.mode, Percent: 1, Window: tc.window, Minutes: 10, WeeklyResetGuardMinutes: tc.guard}
			if got := p.Trigger(&obs, now); got != tc.want {
				t.Errorf("trigger = %q, want %q", got, tc.want)
			}
		})
	}
}

func testCreditRunner(t *testing.T, now func() time.Time, mode string, transport transportFunc) *resetCreditRunner {
	t.Helper()
	store := testStores(t)
	if _, err := store.resetCredits.Apply(resetCreditPolicyInput{Mode: ptr(mode)}); err != nil {
		t.Fatal(err)
	}
	u := gptload.New("https://upstream.test", "test-key", transport)
	return newResetCreditRunner(u, store.resetCredits, true, now)
}

const oneCreditGroup = `{"items":[{"id":1,"connection_type":"subscription","enabled":true,"channel_id":"codex"}]}`

func TestResetCreditAccountsAndSiblings(t *testing.T) {
	var posts, keys []string
	runner := testCreditRunner(t, func() time.Time { return time.UnixMilli(1000000) }, "either", func(req *http.Request) (*http.Response, error) {
		if req.Header.Get("Authorization") != "Bearer test-key" {
			t.Errorf("invalid authorization for %s", req.URL)
		}
		if req.Method == http.MethodPost {
			body, err := io.ReadAll(req.Body)
			if string(body) != "{}" || err != nil || req.Header.Get("Content-Type") != "application/json" {
				t.Errorf("unexpected POST %s: %s, %v", req.URL, body, err)
			}
			posts = append(posts, req.URL.Path)
		}
		switch req.URL.Path {
		case "/api/modern/groups":
			return upstreamData(`{"items":[
				{"id":2,"enabled":true,"connection_type":" Subscription ","channel_id":" CODEX "},
				{"id":1,"enabled":true,"connection_type":"subscription","channel_id":"codex"},
				{"id":3,"enabled":true,"connection_type":"subscription","channel_id":"Claude"},
				{"id":4,"enabled":false,"connection_type":"subscription","channel_id":"codex"},
				{"id":5,"enabled":true,"connection_type":"api_key","channel_id":"claude"},
				{"id":6,"enabled":true,"connection_type":"subscription","channel_id":"other"}]}`)
		case "/api/modern/groups/2/credentials":
			return upstreamData(`{"items":[{"credential_id":4,"auth_state":"ready","account":{"email":"USER@example.com"}}]}`)
		case "/api/modern/groups/1/credentials":
			if req.URL.Query().Get("page") == "1" {
				return upstreamData(`{"pagination":{"total_pages":2},"items":[
					{"credential_id":12,"auth_state":"ready","account":{"email":"user@example.com"}},
					{"credential_id":8,"auth_state":"reauthorization_required"},
					{"credential_id":9,"auth_state":"ready","configured_status":"disabled"},
					{"credential_id":10,"auth_state":"ready","effective_status":"disabled"}]}`)
			}
			return upstreamData(`{"items":[{"credential_id":11,"auth_state":" Ready ","account":{"email":" user@example.com "},"observation":` + creditObservation + `}]}`)
		case "/api/modern/groups/3/credentials":
			return upstreamData(`{"items":[{"credential_id":3,"auth_state":"ready","account":{"email":"user@example.com"}}]}`)
		case "/api/groups/1/credentials/11/observation-refresh":
			return upstreamData(creditObservation)
		case "/api/groups/1/credentials/11/reset-credits/consume":
			keys = append(keys, req.Header.Get("Idempotency-Key"))
			return upstreamData(`{"status":"succeeded"}`)
		case "/api/groups/1/credentials/12/observation-refresh":
			return upstreamResponse(503, "unavailable")
		case "/api/groups/2/credentials/4/observation-refresh", "/api/groups/3/credentials/3/observation-refresh":
			return upstreamData(`{"state":"stale"}`)
		default:
			t.Errorf("unexpected request %s", req.URL)
			return upstreamResponse(404, "")
		}
	})
	for range 2 {
		posts = nil
		if err := runner.RunOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
		claude := "/api/groups/3/credentials/3/observation-refresh"
		if !slices.Contains(posts, claude) {
			t.Fatal("Claude account missing")
		}
		posts = slices.DeleteFunc(posts, func(path string) bool { return path == claude })
		if !slices.Equal(posts, []string{
			"/api/groups/1/credentials/11/observation-refresh",
			"/api/groups/1/credentials/11/reset-credits/consume",
			"/api/groups/1/credentials/12/observation-refresh",
			"/api/groups/2/credentials/4/observation-refresh",
		}) {
			t.Fatalf("unexpected POST order: %v", posts)
		}
	}
	const wantKey = "d79a3aec-5dd2-4c2e-b3d6-15da6b14cecf"
	if !slices.Equal(keys, []string{wantKey, wantKey}) {
		t.Fatalf("keys = %v", keys)
	}
}

type creditScenario struct {
	now          time.Time
	local, fresh string
	refreshes    int
	keys         []string
	consume      func() (*http.Response, error)
}

func (s *creditScenario) runner(t *testing.T) *resetCreditRunner {
	t.Helper()
	return testCreditRunner(t, func() time.Time { return s.now }, "quota", s.transport(t))
}

func (s *creditScenario) transport(t *testing.T) transportFunc {
	return func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case "/api/modern/groups":
			return upstreamData(oneCreditGroup)
		case "/api/modern/groups/1/credentials":
			return upstreamData(`{"items":[{"credential_id":11,"auth_state":"ready","observation":` + s.local + `}]}`)
		case "/api/groups/1/credentials/11/observation-refresh":
			s.refreshes++
			return upstreamData(s.fresh)
		case "/api/groups/1/credentials/11/reset-credits/consume":
			s.keys = append(s.keys, req.Header.Get("Idempotency-Key"))
			if s.consume != nil {
				return s.consume()
			}
			return upstreamResponse(200, `{"code":0}`)
		default:
			t.Errorf("unexpected request %s", req.URL)
			return upstreamResponse(404, "")
		}
	}
}

func TestResetCreditRefreshThrottle(t *testing.T) {
	s := creditScenario{now: time.UnixMilli(1000000), local: `{"last_attempt_at_ms":400001}`, fresh: creditObservation}
	runner := s.runner(t)
	run := func(wantRefreshes, wantKeys int) {
		t.Helper()
		if err := runner.RunOnce(t.Context()); err != nil || s.refreshes != wantRefreshes || len(s.keys) != wantKeys {
			t.Fatalf("refreshes=%d keys=%v err=%v", s.refreshes, s.keys, err)
		}
	}
	run(0, 0)
	s.now = s.now.Add(time.Millisecond)
	run(1, 1)
	s.local = creditObservation
	s.fresh = `{"state":"stale"}`
	run(2, 1)
	s.local = "null"
	run(3, 1)
	s.fresh = "null"
	if err := runner.RunOnce(t.Context()); err == nil || len(s.keys) != 1 {
		t.Fatalf("missing refresh data: %v, keys=%v", err, s.keys)
	}
}

func TestResetCreditRetries(t *testing.T) {
	const initial = "6143f392-7b29-4f79-b2be-87cd74bc859d"
	const second = "bb056f36-bf36-4f0f-8640-b590ac6ea45e"
	for _, tc := range []struct {
		name     string
		status   int
		body     string
		rejected bool
	}{
		{"rate limit", 429, "too many requests", true},
		{"conflict", 409, `{}`, true},
		{"rejected", 502, `{"code":"RESET_CREDIT_REJECTED"}`, true},
		{"unavailable", 400, `{"error_code":"reset_credit_unavailable"}`, true},
		{"message", 200, `{"code":1,"message":"reset_credit_rejected"}`, true},
		{"truncated business error", 409, `{"error_code":"reset_credit_outcome_unknown"`, false},
		{"contradictory reply", 409, `{"code":"reset_credit_rejected"}{"error_code":"reset_credit_outcome_unknown"}`, false},
		{"partial failure message", 502, `{"code":"reset_credit_rejected","message":1}`, false},
		{"unknown", 409, `{"error_code":"reset_credit_outcome_unknown"}`, false},
		{"preparation", 503, `{"code":"RESET_CREDIT_PREPARATION_FAILED"}`, false},
		{"reauthorization", 409, `{"code":"CREDENTIAL_REAUTHORIZATION_REQUIRED"}`, true},
		{"unauthorized", 401, "", false},
		{"forbidden", 403, "", false},
		{"unavailable server", 502, "", false},
		{"timeout", 0, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := creditScenario{now: time.UnixMilli(1000000), local: creditObservation, fresh: creditObservation}
			s.consume = func() (*http.Response, error) {
				if tc.status == 0 {
					return nil, context.DeadlineExceeded
				}
				return upstreamResponse(tc.status, tc.body)
			}
			runner := s.runner(t)
			if err := runner.RunOnce(t.Context()); err == nil || runner.Status().Error == "" {
				t.Fatal("missing error")
			}
			want := initial
			s.consume = nil
			wantRefreshes := 1
			if tc.rejected || tc.status == 401 || tc.status == 403 {
				wantRefreshes++
				s.now = s.now.Add(time.Minute - time.Millisecond)
				if err := runner.RunOnce(t.Context()); err != nil || s.refreshes != 1 || len(s.keys) != 1 {
					t.Fatalf("cooldown: err=%v refreshes=%d keys=%v", err, s.refreshes, s.keys)
				}
				s.local = `{"last_attempt_at_ms":1000000}`
				s.now = s.now.Add(time.Millisecond)
				if tc.rejected {
					want = second
				}
			} else {
				s.now = s.now.Add(time.Minute)
			}
			if err := runner.RunOnce(t.Context()); err != nil || s.refreshes != wantRefreshes || !slices.Equal(s.keys, []string{initial, want}) {
				t.Fatalf("retry: err=%v refreshes=%d keys=%v", err, s.refreshes, s.keys)
			}
			status := runner.Status()
			if len(runner.retries) != 0 || status.Error != "" || status.LastRunAt != s.now.UnixMilli() {
				t.Fatalf("retry state=%v status=%+v", runner.retries, status)
			}
		})
	}
}

func TestResetCreditPendingObservationChanges(t *testing.T) {
	for _, tc := range []struct {
		name, mode, old, replacement string
	}{
		{"identity learned", "quota", `"reset_credits_available":2`, `"account_summary":{"email":"member@example.test"},"reset_credits_available":1`},
		{"cards changed", "quota", `"reset_credits_available":2`, `"reset_credits_available":1`},
		{"window changed", "quota", "604800", `604800,"reset_at_ms":2000000`},
		{"expiry changed", "expiry", "1600000", "1500000"},
		{"trigger disappeared", "quota", `"remaining":1`, `"remaining":90`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := creditScenario{now: time.UnixMilli(1000000), local: creditObservation, fresh: creditObservation,
				consume: func() (*http.Response, error) {
					return upstreamResponse(409, `{"error_code":"reset_credit_outcome_unknown"}`)
				}}
			runner := s.runner(t)
			if _, err := runner.save(resetCreditPolicyInput{Mode: ptr(tc.mode)}); err != nil {
				t.Fatal(err)
			}
			if err := runner.RunOnce(t.Context()); err == nil || len(s.keys) != 1 {
				t.Fatalf("initial: err=%v keys=%v", err, s.keys)
			}
			key := s.keys[0]
			s.now = s.now.Add(time.Minute)
			s.local = strings.Replace(creditObservation, tc.old, tc.replacement, 1)
			s.fresh = s.local
			if err := runner.RunOnce(t.Context()); err == nil || !slices.Equal(s.keys, []string{key, key}) {
				t.Fatalf("still unknown: err=%v keys=%v", err, s.keys)
			}
			s.now = s.now.Add(time.Minute)
			s.consume = nil
			if err := runner.RunOnce(t.Context()); err != nil || s.refreshes != 1 || len(runner.retries) != 0 ||
				!slices.Equal(s.keys, []string{key, key, key}) {
				t.Fatalf("confirmation: err=%v keys=%v refreshes=%d retries=%v", err, s.keys, s.refreshes, runner.retries)
			}
		})
	}
}

func TestResetCreditPendingReauthorization(t *testing.T) {
	s := creditScenario{now: time.UnixMilli(1000000), local: creditObservation, fresh: creditObservation}
	runner := s.runner(t)
	for _, failure := range []struct {
		status int
		body   string
	}{
		{409, `{"code":"RESET_CREDIT_OUTCOME_UNKNOWN"}`},
		{401, ""},
		{401, `{"error_code":"credential_reauthorization_required"}`},
	} {
		s.consume = func() (*http.Response, error) { return upstreamResponse(failure.status, failure.body) }
		if err := runner.RunOnce(t.Context()); err == nil {
			t.Fatalf("expected failure for %+v", failure)
		}
		s.now = s.now.Add(time.Minute)
	}
	s.consume = nil
	first := gptload.CreditKey(1, 11, "quota:weekly:0", 2, 0)
	second := gptload.CreditKey(1, 11, "quota:weekly:0", 2, 1)
	if err := runner.RunOnce(t.Context()); err != nil || s.refreshes != 2 || len(runner.retries) != 0 ||
		!slices.Equal(s.keys, []string{first, first, first, second}) {
		t.Fatalf("reauthorized: err=%v keys=%v refreshes=%d retries=%v", err, s.keys, s.refreshes, runner.retries)
	}
}

func TestResetCreditPendingTarget(t *testing.T) {
	var posts []string
	const original = "/api/groups/2/credentials/11/"
	const sibling = "/api/groups/1/credentials/7/"
	runner := testCreditRunner(t, time.Now, "quota", func(req *http.Request) (*http.Response, error) {
		posts = append(posts, req.URL.Path)
		if strings.HasSuffix(req.URL.Path, "/observation-refresh") {
			return upstreamData(creditObservation)
		}
		if len(posts) == 2 {
			return upstreamResponse(409, `{"code":"RESET_CREDIT_OUTCOME_UNKNOWN"}`)
		}
		return upstreamData(`{}`)
	})
	key := subscription.AccountKey{}
	members := []creditMember{
		{groupID: 1, cred: subscription.Credential{ID: 7}},
		{groupID: 2, cred: subscription.Credential{ID: 11}},
	}
	p := runner.store.Snapshot()
	if err := runner.processAccount(t.Context(), p, key, members[1:]); err == nil {
		t.Fatal("expected unknown outcome")
	}
	if err := runner.processAccount(t.Context(), p, key, members); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(posts, []string{original + "observation-refresh", original + "reset-credits/consume",
		original + "reset-credits/consume", sibling + "observation-refresh"}) {
		t.Fatalf("unexpected requests: %v", posts)
	}
}

func TestResetCreditRecheckAfterRejection(t *testing.T) {
	for _, tc := range []struct {
		name, fresh, trigger string
		available            int64
	}{
		{"cards changed", strings.Replace(creditObservation, `"reset_credits_available":2`, `"reset_credits_available":1`, 1), "quota:weekly:0", 1},
		{"window changed", strings.Replace(creditObservation, "604800", `604800,"reset_at_ms":20000000`, 1), "quota:weekly:20000000", 2},
		{"weekly reset near", strings.Replace(creditObservation, "604800", `604800,"reset_at_ms":2000000`, 1), "", 0},
		{"no longer triggered", `{"state":"stale"}`, "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := creditScenario{now: time.UnixMilli(1000000), local: creditObservation, fresh: creditObservation,
				consume: func() (*http.Response, error) { return upstreamResponse(429, "") }}
			runner := s.runner(t)
			if err := runner.RunOnce(t.Context()); err == nil {
				t.Fatal("expected rejection")
			}
			s.now = s.now.Add(time.Minute)
			s.fresh, s.consume = tc.fresh, nil
			if err := runner.RunOnce(t.Context()); err != nil || len(runner.retries) != 0 {
				t.Fatalf("recheck: err=%v state=%v", err, runner.retries)
			}
			if tc.trigger == "" {
				if len(s.keys) != 1 {
					t.Fatalf("unexpected retry %v", s.keys)
				}
			} else if len(s.keys) != 2 || s.keys[1] != gptload.CreditKey(1, 11, tc.trigger, tc.available, 0) {
				t.Fatalf("attempt did not reset: %v", s.keys)
			}
		})
	}
}

func TestResetCreditManualStopsScan(t *testing.T) {
	var runner *resetCreditRunner
	var calls, refreshes int
	runner = testCreditRunner(t, time.Now, "manual", func(req *http.Request) (*http.Response, error) {
		calls++
		switch req.URL.Path {
		case "/api/modern/groups":
			return upstreamData(oneCreditGroup)
		case "/api/modern/groups/1/credentials":
			return upstreamData(`{"items":[{"credential_id":1,"auth_state":"ready"},{"credential_id":2,"auth_state":"ready"}]}`)
		default:
			if !strings.HasSuffix(req.URL.Path, "/observation-refresh") {
				t.Errorf("unexpected call %s", req.URL)
			}
			refreshes++
			if _, err := runner.save(resetCreditPolicyInput{Mode: ptr("manual")}); err != nil {
				t.Error(err)
			}
			return upstreamData(creditObservation)
		}
	})
	if err := runner.RunOnce(t.Context()); err != nil || calls != 0 {
		t.Fatalf("manual: calls=%d err=%v", calls, err)
	}
	if _, err := runner.save(resetCreditPolicyInput{Mode: ptr("quota")}); err != nil {
		t.Fatal(err)
	}
	if err := runner.RunOnce(t.Context()); err != nil || refreshes != 1 || calls != 3 {
		t.Fatalf("interrupted run: calls=%d refreshes=%d err=%v", calls, refreshes, err)
	}
}

func TestResetCreditManualCancelsQueuedConsume(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		refreshing, release := make(chan struct{}), make(chan struct{})
		s := creditScenario{now: time.Now(), local: creditObservation, fresh: creditObservation}
		transport := s.transport(t)
		block := make(chan struct{})
		runner := testCreditRunner(t, time.Now, "quota", func(req *http.Request) (*http.Response, error) {
			if req.URL.Path == "/api/health" {
				<-block
				return upstreamData(`{}`)
			}
			if strings.HasSuffix(req.URL.Path, "/observation-refresh") {
				close(refreshing)
				<-release
			}
			return transport.RoundTrip(req)
		})
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = runner.RunOnce(t.Context())
		}()
		<-refreshing
		// Fill every management slot. One waiter will get the refresh slot
		// before the scan tries to consume the credit.
		for range 8 {
			go func() { _, _ = runner.upstream.Health(t.Context()) }()
		}
		synctest.Wait()
		close(release)
		synctest.Wait()

		a := testApp(t, config{autoWeightEnabled: true, password: "viewer"}, time.Now)
		a.resetCredits = runner
		req := httptest.NewRequest(http.MethodPut, "/api/reset-credit-policy", strings.NewReader(`{"mode":"manual"}`))
		req.AddCookie(loginCookie(t, a.handler(t.Context()), "viewer"))
		rec := httptest.NewRecorder()
		a.handler(t.Context()).ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Errorf("manual update: %d %s", rec.Code, rec.Body.String())
		}
		synctest.Wait()
		select {
		case <-done:
		default:
			t.Error("scan still waiting for a slot after manual update")
		}
		close(block)
		<-done
		if len(s.keys) != 0 || len(runner.retries) != 0 {
			t.Fatalf("keys=%v retries=%v", s.keys, runner.retries)
		}
	})
}

func TestResetCreditRunnerSchedule(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		runner := testCreditRunner(t, time.Now, "quota", func(req *http.Request) (*http.Response, error) {
			calls.Add(1)
			return upstreamData(`{"items":[]}`)
		})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go runner.Start(ctx)
		synctest.Wait()
		if calls.Load() != 1 {
			t.Fatalf("startup calls = %d", calls.Load())
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		if calls.Load() != 2 {
			t.Fatalf("minute calls = %d", calls.Load())
		}
		cancel()
		synctest.Wait()
		time.Sleep(time.Minute)
		if calls.Load() != 2 {
			t.Fatalf("calls after cancellation = %d", calls.Load())
		}
	})
}

func TestResetCreditPolicyAPI(t *testing.T) {
	now := time.UnixMilli(1000000)
	path := filepath.Join(t.TempDir(), "policy.json")
	cfg := config{baseURL: "https://upstream.test", resetCreditPolicyFile: path, password: "viewer", sessionKey: strings.Repeat("k", 32)}
	readOnly := testApp(t, cfg, time.Now)
	cookie := loginCookie(t, readOnly.handler(t.Context()), cfg.password)
	put := func(a *app, body string, auth bool, want int) resetCreditPolicyStatus {
		t.Helper()
		req := httptest.NewRequest(http.MethodPut, "/api/reset-credit-policy", strings.NewReader(body))
		if auth {
			req.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		a.handler(t.Context()).ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("PUT %q: %d, want %d: %s", body, rec.Code, want, rec.Body.String())
		}
		var result struct {
			Policy    resetCreditPolicyStatus `json:"reset_credit_policy"`
			Error     string                  `json:"error"`
			SyncError string                  `json:"sync_error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if want == 200 && (!result.Policy.Writable || result.SyncError != result.Policy.Error || strings.Contains(rec.Body.String(), "private")) {
			t.Fatalf("bad policy response %s", rec.Body.String())
		}
		if want != 200 && result.Error == "" {
			t.Fatalf("missing error %s", rec.Body.String())
		}
		return result.Policy
	}
	const body = `{"mode":"quota","percent":99,"window":"five_hour","minutes":1,"weekly_reset_guard_minutes":60}`
	put(readOnly, body, false, 401)
	put(readOnly, body, true, 403)
	cfg.autoWeightEnabled = true
	var calls int
	a, err := newApp(cfg, func() time.Time { return now }, transportFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			return upstreamResponse(500, `{"code":"private"}`)
		}
		return upstreamData(`{"items":[]}`)
	}))
	if err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{
		"{}", "null", body + " {}", body + strings.Repeat(" ", 4096), `{"mode":"invalid"}`, `{"mode":"manual","group_id":1}`,
		`{"mode":"quota","weekly_reset_guard_minutes":-1}`, `{"mode":"quota","weekly_reset_guard_minutes":153722868}`,
		`{"mode":"quota","weekly_reset_guard_minutes":1.5}`,
		`{"mode":"quota","percent":-1}`, `{"mode":"quota","percent":100}`, `{"mode":"quota","percent":0.5}`,
		`{"mode":"manual","window":"daily"}`, `{"mode":"expiry","minutes":153722868}`, `{"mode":"expiry","minutes":0}`,
	} {
		put(a, invalid, true, 400)
	}
	if calls != 0 || a.resetCredits.store.Snapshot().Value != subscription.DefaultCreditPolicy() {
		t.Fatal("invalid update had side effects")
	}
	got := put(a, body, true, 200)
	if calls != 1 || got.Error == "" || got.LastRunAt != now.UnixMilli() || got.CreditPolicy != (subscription.CreditPolicy{Mode: "quota", Percent: 99, Window: "five_hour", Minutes: 1, WeeklyResetGuardMinutes: 60}) {
		t.Fatalf("sync failure: calls=%d status=%+v", calls, got)
	}
	reloaded, err := openStores(config{resetCreditPolicyFile: path})
	if err != nil || reloaded.resetCredits.Snapshot().Value != got.CreditPolicy {
		t.Fatalf("save rolled back: %v %v", reloaded, err)
	}
	got = put(a, `{"mode":"manual"}`, true, 200)
	if got.Error != "" || got.CreditPolicy != (subscription.CreditPolicy{Mode: "manual", Percent: 99, Window: "five_hour", Minutes: 1, WeeklyResetGuardMinutes: 60}) || calls != 1 {
		t.Fatalf("manual update: calls=%d status=%+v", calls, got)
	}
	got = put(a, `{"mode":"either","percent":0}`, true, 200)
	if got.Error != "" || got.Percent != 0 || calls != 2 {
		t.Fatalf("successful sync: calls=%d status=%+v", calls, got)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	put(a, body, true, 500)
	if calls != 2 || a.resetCredits.store.Snapshot().Value != got.CreditPolicy {
		t.Fatal("failed save changed settings or initiated a scan")
	}
}

func TestResetCreditConcurrentRunDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		calls := 0
		runner := testCreditRunner(t, time.Now, "quota", func(req *http.Request) (*http.Response, error) {
			calls++
			<-release
			return upstreamData(oneCreditGroup)
		})
		go runner.RunOnce(t.Context())
		synctest.Wait()
		ctx, cancel := context.WithTimeout(t.Context(), 13*time.Second)
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- runner.RunOnce(ctx) }()
		time.Sleep(13 * time.Second)
		synctest.Wait()
		if calls != 1 {
			t.Errorf("concurrent scans: calls = %d", calls)
		}
		select {
		case err := <-done:
			if err != context.DeadlineExceeded {
				t.Errorf("deadline error = %v", err)
			}
		default:
			t.Error("waiting scan exceeded its timeout")
		}
		close(release)
		synctest.Wait()
	})
}

func TestResetCreditAccordionMarkup(t *testing.T) {
	cfg := config{
		addr: "127.0.0.1:8080", baseURL: "https://gpt-load.example.com",
		upstreamKey: "k", password: "pw", sessionKey: strings.Repeat("s", 32), autoWeightEnabled: true,
	}
	a := testApp(t, cfg, time.Now)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(loginCookie(t, a.handler(t.Context()), cfg.password))
	rec := httptest.NewRecorder()
	a.handler(t.Context()).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	html := rec.Body.String()
	accordionStart := strings.Index(html, `<details class="strategy-accordion" id="quota-strategy-accordion"`)
	if accordionStart < 0 {
		t.Fatal("missing quota-strategy-accordion")
	}
	accordionTagEnd := strings.Index(html[accordionStart:], ">")
	if accordionTagEnd < 0 || strings.Contains(html[accordionStart:accordionStart+accordionTagEnd], " open") {
		t.Fatal("quota-strategy-accordion should be collapsed by default")
	}
	accordionClose := strings.Index(html[accordionStart:], "</details>")
	if accordionClose < 0 {
		t.Fatal("unclosed quota-strategy-accordion")
	}
	accordionBody := html[accordionStart : accordionStart+accordionClose]
	for _, id := range []string{
		`id="quota-fast-mode-controls"`,
		`id="quota-reset-credit-controls"`,
		`id="reset-credit-quota-toggle"`,
		`id="reset-credit-expiry-toggle"`,
	} {
		if !strings.Contains(accordionBody, id) {
			t.Errorf("accordion missing %s", id)
		}
	}
	if strings.Contains(accordionBody, `id="quota-reset-credit-error"`) {
		t.Error("quota-reset-credit-error should remain outside accordion")
	}
	if !strings.Contains(html[accordionStart+accordionClose:], `id="quota-reset-credit-error"`) {
		t.Error("missing quota-reset-credit-error below accordion")
	}
}

func TestReplacedCreditScanCannotPublishOldFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started, release := make(chan struct{}), make(chan struct{})
		runner := testCreditRunner(t, time.Now, "quota", func(req *http.Request) (*http.Response, error) {
			close(started)
			<-release
			return upstreamResponse(503, "private")
		})
		done := make(chan error, 1)
		go func() { done <- runner.RunOnce(t.Context()) }()
		<-started
		// The same values can be committed again before the old request exits.
		for _, mode := range []string{"manual", "quota"} {
			if _, err := runner.save(resetCreditPolicyInput{Mode: ptr(mode)}); err != nil {
				t.Fatal(err)
			}
		}
		close(release)
		<-done
		if status := runner.Status(); status.Error != "" || status.LastRunAt != 0 {
			t.Fatalf("replaced scan published a stale result: %+v", status)
		}
	})
}

func TestOnlyCurrentCreditSaveMayStartQueuedScan(t *testing.T) {
	for _, firstMode := range []string{"quota", "expiry"} {
		t.Run(firstMode+"-then-expiry", func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Two cards will expire soon. Only expiry triggers, and each
				// successive scan would see a genuinely different card.
				obs := strings.NewReplacer(`"remaining":1`, `"remaining":90`, "1600001", "1500000").Replace(creditObservation)
				s := creditScenario{now: time.UnixMilli(1000000), local: obs, fresh: obs}
				s.consume = func() (*http.Response, error) {
					s.fresh = strings.NewReplacer(`"reset_credits_available":2`, `"reset_credits_available":1`, `{"expires_at_ms":1500000},`, "").Replace(obs)
					return upstreamData(`{}`)
				}
				transport := s.transport(t)
				busy, release := make(chan struct{}), make(chan struct{})
				calls := 0
				runner := testCreditRunner(t, func() time.Time { return s.now }, "quota", func(req *http.Request) (*http.Response, error) {
					calls++
					if calls == 1 {
						close(busy)
						<-release // Canceled request is still unwinding.
						return nil, req.Context().Err()
					}
					return transport(req)
				})
				go runner.RunOnce(t.Context())
				<-busy
				done := make(chan string, 2)
				save := func(id, mode string) {
					status, err := runner.Update(t.Context(), resetCreditPolicyInput{Mode: ptr(mode)})
					if err != nil || status.SyncError != "" {
						t.Errorf("%s: save=%v sync=%s", id, err, status.SyncError)
					}
					done <- id
				}
				go save("first", firstMode)
				synctest.Wait()
				go save("last", "expiry")
				synctest.Wait()
				if len(done) != 1 || <-done != "first" {
					t.Error("superseded request should stop waiting before the old scan exits")
				}
				close(release)
				synctest.Wait()
				if len(s.keys) != 1 || s.refreshes != 1 || len(done) != 1 || <-done != "last" {
					t.Fatalf("only the latest save should scan, refreshes=%d keys=%v", s.refreshes, s.keys)
				}
			})
		})
	}
}

func TestFailedCreditSaveKeepsCurrentAndWaitingScan(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		calls := 0
		runner := testCreditRunner(t, time.Now, "quota", func(req *http.Request) (*http.Response, error) {
			calls++
			<-release
			if err := req.Context().Err(); err != nil {
				t.Errorf("active scan canceled after failed save: %v", err)
			}
			return upstreamData(`{"items":[]}`)
		})
		runner.store.persist = func(subscription.CreditPolicy) error { return os.ErrPermission }
		go runner.RunOnce(t.Context())
		synctest.Wait()
		go runner.RunOnce(t.Context())
		synctest.Wait()
		if _, err := runner.Update(t.Context(), resetCreditPolicyInput{Mode: ptr("manual")}); err != errResetCreditSave {
			t.Errorf("save failure: %v", err)
		}
		close(release)
		synctest.Wait()
		if status := runner.Status(); calls != 2 || status.Mode != "quota" || status.Error != "" {
			t.Fatalf("attempted save invalidated work: calls=%d status=%+v", calls, status)
		}
	})
}

func TestCreditRetryFollowsCredentialWhenEmailChanges(t *testing.T) {
	identified := strings.Replace(creditObservation, `"reset_credits_available":2`, `"account_summary":{"email":"member@example.test"},"reset_credits_available":2`, 1)
	for _, tc := range []struct{ name, before, after string }{
		{"learned", creditObservation, identified},
		{"removed", identified, creditObservation},
		{"corrected", identified, strings.Replace(identified, "member@", "other@", 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := creditScenario{now: time.UnixMilli(1000000), local: tc.before, fresh: tc.before,
				consume: func() (*http.Response, error) { return upstreamResponse(429, "") }}
			r := s.runner(t)
			if err := r.RunOnce(t.Context()); err == nil {
				t.Fatal("missing rejection")
			}
			s.now = s.now.Add(30 * time.Second)
			s.local, s.fresh, s.consume = tc.after, tc.after, nil
			if err := r.RunOnce(t.Context()); err != nil || len(s.keys) != 1 {
				t.Fatalf("skipped cooldown: %v, %v", s.keys, err)
			}
			s.now = s.now.Add(30 * time.Second)
			if err := r.RunOnce(t.Context()); err != nil || len(s.keys) != 2 || s.keys[0] == s.keys[1] || len(r.retries) != 0 {
				t.Fatalf("retry not resolved: %v, %v", s.keys, err)
			}
		})
	}
}

func TestCreditRetryRequiresItsReadyTarget(t *testing.T) {
	const group = "/api/modern/groups/1/credentials"
	const member = `{"credential_id":11,"auth_state":"ready","account":{"email":"member@example.test"}}`
	const sibling = `{"credential_id":7,"auth_state":"ready","account":{"email":"member@example.test"}}`
	rows := member
	s := creditScenario{now: time.UnixMilli(1000000), fresh: creditObservation,
		consume: func() (*http.Response, error) { return nil, context.DeadlineExceeded }}
	r := testCreditRunner(t, func() time.Time { return s.now }, "quota", func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == group {
			return upstreamData(`{"items":[` + rows + `]}`)
		}
		if req.URL.Path == "/api/groups/1/credentials/7/observation-refresh" && len(s.keys) == 2 {
			return upstreamData(creditObservation)
		}
		return s.transport(t)(req)
	})
	if err := r.RunOnce(t.Context()); err == nil {
		t.Fatal("expected pending operation")
	}
	s.consume = nil
	s.now = s.now.Add(time.Minute)
	rows = sibling
	if err := r.RunOnce(t.Context()); err != nil || len(s.keys) != 1 || len(r.retries) != 1 {
		t.Fatalf("retried missing target or consumed via sibling: err=%v keys=%v", err, s.keys)
	}
	rows = sibling + "," + member
	if err := r.RunOnce(t.Context()); err != nil || len(s.keys) != 2 || s.keys[0] != s.keys[1] || len(r.retries) != 0 {
		t.Fatalf("failed to resolve original operation when ready: err=%v keys=%v", err, s.keys)
	}
}

func TestMergedAccountsConfirmOnlyOnePendingCreditPerScan(t *testing.T) {
	// Initially the two upstream identities are unknown and both attempts
	// time out. On the next scan both credentials identify one account.
	merged := false
	keys := map[string][]string{}
	runner := testCreditRunner(t, time.Now, "quota", func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/api/modern/groups":
			return upstreamData(oneCreditGroup)
		case "/api/modern/groups/1/credentials":
			extra := ""
			if merged {
				extra = `,"account":{"email":"member@example.test"}`
			}
			return upstreamData(`{"items":[{"credential_id":11,"auth_state":"ready"` + extra + `},{"credential_id":12,"auth_state":"ready"` + extra + `}]}`)
		}
		if strings.HasSuffix(r.URL.Path, "/observation-refresh") {
			return upstreamData(creditObservation)
		}
		keys[r.URL.Path] = append(keys[r.URL.Path], r.Header.Get("Idempotency-Key"))
		if !merged {
			return nil, context.DeadlineExceeded
		}
		return upstreamData(`{}`)
	})
	if err := runner.RunOnce(t.Context()); err == nil || len(runner.retries) != 2 {
		t.Fatalf("expected two pending attempts: %v", err)
	}
	merged = true
	for _, remaining := range []int{1, 0} {
		if err := runner.RunOnce(t.Context()); err != nil || len(runner.retries) != remaining {
			t.Fatalf("want %d pending operations, got %d: %v", remaining, len(runner.retries), err)
		}
	}
	if len(keys) != 2 {
		t.Fatalf("unexpected targets %v", keys)
	}
	for path, attempts := range keys {
		if len(attempts) != 2 || attempts[0] != attempts[1] {
			t.Errorf("target %s used keys %v", path, attempts)
		}
	}
}

func TestCreditReportBelongsToTheCommittedPolicy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		started, release := make(chan struct{}), make(chan struct{})
		r := testCreditRunner(t, time.Now, "quota", func(*http.Request) (*http.Response, error) {
			calls++
			if calls == 1 {
				return upstreamResponse(503, "private")
			}
			close(started)
			<-release
			return upstreamData(`{"items":[]}`)
		})
		if err := r.RunOnce(t.Context()); err == nil {
			t.Fatal("expected a failed first scan")
		}
		failed := r.Status()
		if failed.LastRunAt == 0 || failed.Error == "" {
			t.Fatal("initial failure missing")
		}
		if _, err := r.save(resetCreditPolicyInput{Mode: ptr("bad")}); err == nil || r.Status() != failed {
			t.Fatal("invalid save disturbed the last report")
		}
		done := make(chan error, 1)
		go func() { _, err := r.Update(t.Context(), resetCreditPolicyInput{Mode: ptr("expiry")}); done <- err }()
		<-started
		loading := r.Status()
		close(release)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if loading.Mode != "expiry" || loading.LastRunAt != 0 || loading.Error != "" {
			t.Errorf("new policy inherited an earlier scan: %+v", loading)
		}
		if got := r.Status(); got.Mode != "expiry" || got.LastRunAt == 0 || got.Error != "" {
			t.Errorf("missing new scan report: %+v", got)
		}
		if _, err := r.save(resetCreditPolicyInput{Mode: ptr("manual")}); err != nil || r.Status().LastRunAt != 0 {
			t.Errorf("manual policy retained automatic status: %+v, %v", r.Status(), err)
		}
	})
}

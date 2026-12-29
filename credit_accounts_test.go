package main

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"gpt-load-monitor/internal/subscription"
)

func TestOutstandingCreditsFollowIdentityChanges(t *testing.T) {
	member := func(id int, email string, ready bool) string {
		auth := "reauthorization_required"
		if ready {
			auth = "ready"
		}
		return fmt.Sprintf(`{"credential_id":%d,"auth_state":%q,"account":{"email":%q}}`, id, auth, email)
	}
	first := member(11, "a@example.test", true)
	second := member(12, "a@example.test", true)
	offline := member(11, "a@example.test", false)
	corrected := strings.TrimSuffix(offline, "}") + `,"observation":{"state":"fresh","snapshot":{"account_summary":{"email":"b@example.test"}}}}`
	unidentified := member(11, "", true)
	different := member(12, "b@example.test", true)
	for _, tc := range []struct {
		name                                         string
		rosters                                      [][]string
		rejectFirst, confirmFirst, identityOnRefresh bool
		want                                         []int
	}{
		{"unready target has corrected observation", [][]string{{first}, {corrected, different}}, false, false, false, []int{1, 0}},
		{"cooldown follows corrected observation", [][]string{{first}, {corrected, different}}, true, false, false, []int{1, 0}},
		{"unready target learns email", [][]string{{unidentified}, {offline, second}}, false, false, false, []int{1, 0}},
		{"refreshed email retained", [][]string{{unidentified}, {second}}, false, false, true, []int{1, 0}},
		{"cooldown follows unready target", [][]string{{unidentified}, {offline, second}}, true, false, false, []int{1, 0}},
		{"cooldown before merged pending", [][]string{{first, different}, {offline, second}}, true, false, false, []int{2, 0}},
		{"original loses email", [][]string{{first, second}, {unidentified, second}, {second}}, false, false, false, []int{1, 1, 0}},
		{"sibling loses email", [][]string{{first, second}, {first, member(12, "", true)}}, false, false, false, []int{1, 1}},
		{"email corrected then offline", [][]string{{first}, {member(11, "new@example.test", true), second}, {offline, second}}, false, false, false, []int{1, 1, 0}},
		{"merged pending sibling goes offline", [][]string{{first, different}, {first, second}, {first, member(12, "a@example.test", false)}}, false, true, false, []int{2, 1, 0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.UnixMilli(1000000)
			keys := make(map[string]string)
			scan, attempts := 0, 0
			r := testCreditRunner(t, func() time.Time { return now }, "quota", func(req *http.Request) (*http.Response, error) {
				path := req.URL.Path
				switch path {
				case "/api/modern/groups":
					return upstreamData(oneCreditGroup)
				case "/api/modern/groups/1/credentials":
					return upstreamData(`{"items":[` + strings.Join(tc.rosters[scan], ",") + `]}`)
				}
				if strings.HasSuffix(path, "/observation-refresh") {
					obs := creditObservation
					if tc.identityOnRefresh {
						obs = strings.Replace(obs, `"snapshot":{`, `"snapshot":{"account_summary":{"email":"a@example.test"},`, 1)
					}
					if scan > 0 {
						obs = strings.Replace(obs, `"reset_credits_available":2`, `"reset_credits_available":1`, 1)
					}
					return upstreamData(obs)
				}
				if !strings.HasSuffix(path, "/consume") {
					t.Fatalf("unexpected request: %s", path)
				}
				attempts++
				key := req.Header.Get("Idempotency-Key")
				if key == "" || scan > 0 && key != keys[path] {
					t.Errorf("scan %d started a different operation for %s", scan, path)
				}
				keys[path] = key
				if strings.Contains(path, "/11/") {
					if tc.rejectFirst {
						return upstreamResponse(429, "")
					}
					if scan == 1 && tc.confirmFirst {
						return upstreamData(`{}`)
					}
				}
				return nil, context.DeadlineExceeded
			})
			for i, want := range tc.want {
				scan, attempts = i, 0
				_ = r.RunOnce(t.Context())
				if attempts != want {
					t.Errorf("scan %d submitted %d operations, want %d", i, attempts, want)
				}
				now = now.Add(30 * time.Second)
			}
		})
	}
}

func TestFreshAccountIdentityBeforeCreditSubmission(t *testing.T) {
	const groups = `{"items":[{"id":1,"enabled":true,"channel_id":"codex","connection_type":"subscription"},{"id":2,"enabled":true,"channel_id":"codex","connection_type":"subscription"}]}`
	for _, tc := range []struct {
		name, one, two, observed string
		want                     []string
	}{
		{"same account revealed by refresh", `{"credential_id":11,"auth_state":"ready"}`, `{"credential_id":12,"auth_state":"ready"}`, "same@example.test", []string{"1/11"}},
		{"known distinct accounts with same local ID", `{"credential_id":11,"auth_state":"ready","account":{"email":"a@example.test"}}`, `{"credential_id":11,"auth_state":"ready","account":{"email":"b@example.test"}}`, "", []string{"1/11", "2/11"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var submitted []string
			r := testCreditRunner(t, func() time.Time { return time.UnixMilli(1000000) }, "quota", func(req *http.Request) (*http.Response, error) {
				p := req.URL.Path
				switch p {
				case "/api/modern/groups":
					return upstreamData(groups)
				case "/api/modern/groups/1/credentials":
					return upstreamData(`{"items":[` + tc.one + `]}`)
				case "/api/modern/groups/2/credentials":
					return upstreamData(`{"items":[` + tc.two + `]}`)
				}
				if strings.HasSuffix(p, "/observation-refresh") {
					obs := strings.Replace(creditObservation, `"snapshot":{`, `"snapshot":{"account_summary":{"email":"`+tc.observed+`"},`, 1)
					return upstreamData(obs)
				}
				if !strings.HasSuffix(p, "/consume") {
					t.Fatalf("unexpected request: %s", p)
				}
				parts := strings.Split(p, "/")
				submitted = append(submitted, parts[3]+"/"+parts[5])
				return upstreamData(`{}`)
			})
			if err := r.RunOnce(t.Context()); err != nil || !slices.Equal(submitted, tc.want) {
				t.Errorf("targets %v, want %v, err=%v", submitted, tc.want, err)
			}
		})
	}
}

func TestExpiredCooldownReleasesIdentities(t *testing.T) {
	now := time.UnixMilli(1000000)
	roster := `{"items":[{"credential_id":11,"auth_state":"ready","account":{"email":"old@example.test"}}]}`
	r := testCreditRunner(t, func() time.Time { return now }, "quota", func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case "/api/modern/groups":
			return upstreamData(oneCreditGroup)
		case "/api/modern/groups/1/credentials":
			return upstreamData(roster)
		case "/api/groups/1/credentials/11/observation-refresh":
			return upstreamData(creditObservation)
		default:
			return upstreamResponse(429, "")
		}
	})
	target := creditTarget{1, 11}
	if err := r.RunOnce(t.Context()); err == nil || len(r.retries[target].identities) == 0 {
		t.Fatal("expected cooldown with identities")
	}
	now = now.Add(time.Minute)
	roster = `{"items":[]}`
	if err := r.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if retry := r.retries[target]; retry.attempt != 1 || retry.identities != nil || !retry.cooldownUntil.IsZero() {
		t.Errorf("after cooldown: %+v", retry)
	}
}

// Seven refreshes can each take less than the transport timeout and
// still exceed the scan deadline together. The last interrupted target
// must get a full opportunity, even when its predecessor stays slow.
func TestCreditScanMakesProgressAfterTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var keys []string
		var rows []string
		row := func(id int) string { return fmt.Sprintf(`{"credential_id":%d,"auth_state":"ready"}`, id) }
		rows = append(rows, row(99))
		completed := map[string]bool{}
		r := testCreditRunner(t, time.Now, "quota", func(req *http.Request) (*http.Response, error) {
			path := req.URL.Path
			switch path {
			case "/api/modern/groups":
				return upstreamData(oneCreditGroup)
			case "/api/modern/groups/1/credentials":
				return upstreamData(`{"items":[` + strings.Join(rows, ",") + `]}`)
			case "/api/groups/1/credentials/99/observation-refresh":
				return upstreamData(creditObservation)
			case "/api/groups/1/credentials/99/reset-credits/consume":
				keys = append(keys, req.Header.Get("Idempotency-Key"))
				if len(keys) == 1 {
					return nil, context.DeadlineExceeded
				}
				return upstreamData(`{}`)
			}
			if !strings.HasSuffix(path, "/observation-refresh") {
				t.Fatalf("unexpected request %s", path)
			}
			select {
			case <-req.Context().Done():
				return nil, req.Context().Err()
			case <-time.After(7 * time.Second):
				completed[path] = true
				return upstreamData(`{"state":"stale"}`)
			}
		})
		if err := r.RunOnce(t.Context()); err == nil {
			t.Fatal("expected pending operation")
		}
		for i := 1; i <= 7; i++ {
			rows = append(rows, row(i))
		}
		scan := func() {
			ctx, stop := context.WithTimeout(t.Context(), backgroundTimeout)
			defer stop()
			_ = r.RunOnce(ctx)
		}
		scan()
		if len(keys) != 2 || keys[0] != keys[1] {
			t.Fatalf("pending confirmation did not run first: %v", keys)
		}
		rows = rows[1:]
		if _, err := r.save(resetCreditPolicyInput{Mode: ptr("quota")}); err != nil {
			t.Fatal(err)
		}
		scan()
		if len(completed) != 7 {
			t.Fatalf("unserved accounts after two scans: completed=%v", completed)
		}
		if len(r.unfinished) == 0 {
			t.Fatal("expected the last refresh to be interrupted")
		}
		if _, err := r.save(resetCreditPolicyInput{Mode: ptr("manual")}); err != nil || len(r.unfinished) != 0 {
			t.Fatalf("obsolete scan order survived manual policy: %v", err)
		}
	})
}

// A regular account may become pending exactly as the deadline expires.
// Changing queues must not reset progress through the other targets.
func TestCreditScanResumesAcrossPendingTransitions(t *testing.T) {
	for _, tc := range []struct {
		name             string
		accounts         int
		refresh, consume time.Duration
		uncertain        bool
	}{
		{"regular tail", 8, 2 * time.Second, 5 * time.Second, false},
		{"earlier pending", 5, 7 * time.Second, 7 * time.Second, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				round := 0
				var firstKeys []string
				refreshed := map[string]bool{}
				r := testCreditRunner(t, time.Now, "quota", func(req *http.Request) (*http.Response, error) {
					path := req.URL.Path
					switch path {
					case "/api/modern/groups":
						return upstreamData(oneCreditGroup)
					case "/api/modern/groups/1/credentials":
						var rows []string
						for id := 1; id <= tc.accounts; id++ {
							rows = append(rows, fmt.Sprintf(`{"credential_id":%d,"auth_state":"ready"}`, id))
							if tc.uncertain && round == 0 {
								break
							}
						}
						return upstreamData(`{"items":[` + strings.Join(rows, ",") + `]}`)
					}
					isRefresh := strings.HasSuffix(path, "/observation-refresh")
					delay := tc.consume
					if isRefresh {
						delay = tc.refresh
					}
					select {
					case <-req.Context().Done():
						return nil, req.Context().Err()
					case <-time.After(delay):
					}
					if isRefresh {
						refreshed[path] = true
						return upstreamData(strings.Replace(creditObservation, `"reset_credits_available":2`, fmt.Sprintf(`"reset_credits_available":%d`, 100-round), 1))
					}
					if tc.uncertain && strings.Contains(path, "/credentials/1/") {
						firstKeys = append(firstKeys, req.Header.Get("Idempotency-Key"))
						if len(firstKeys) < 3 {
							return nil, context.DeadlineExceeded
						}
					}
					return upstreamData(`{}`)
				})
				for round = 0; round < 8; round++ {
					start := time.Now()
					ctx, stop := context.WithTimeout(t.Context(), backgroundTimeout)
					_ = r.RunOnce(ctx)
					stop()
					time.Sleep(time.Minute - time.Since(start))
				}
				if len(refreshed) != tc.accounts {
					t.Errorf("refreshed only %d of %d accounts", len(refreshed), tc.accounts)
				}
				if tc.uncertain && (len(firstKeys) < 3 || firstKeys[0] != firstKeys[2]) {
					t.Errorf("initial operation never confirmed: %v", firstKeys)
				}
			})
		})
	}
}

func TestCreditResumeFollowsAccountWithoutRewindingOtherTargets(t *testing.T) {
	for _, tc := range []struct {
		name       string
		unfinished []int64
		firstReady bool
		want       []int64
	}{
		{"lower representative returns", []int64{8, 9, 10}, true, []int64{1, 9, 10, 2, 3}},
		{"original member offline", []int64{1, 8}, false, []int64{8, 2, 3, 9, 10}},
		{"target missing", []int64{7, 8, 9, 10}, false, []int64{8, 9, 10, 2, 3}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			all := make(creditAccounts)
			for _, id := range []int64{1, 2, 3, 8, 9, 10} {
				cred := subscription.Credential{ID: id, AuthState: "ready"}
				if id == 1 || id == 8 {
					cred.Account.Email = "shared@example.test"
				}
				if id == 1 && !tc.firstReady {
					cred.AuthState = "reauthorization_required"
				}
				all.add(creditMember{group: subscription.Group{ID: 1, ChannelID: "codex"}, cred: cred})
			}
			var tail creditBacklog
			for _, id := range tc.unfinished {
				tail = append(tail, []creditIdentity{{target: creditTarget{1, id}}})
			}
			var got []int64
			for _, m := range all.plan(nil, time.Now(), tail) {
				got = append(got, m.cred.ID)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("visited %v, want %v", got, tc.want)
			}
		})
	}
}

func TestCreditScanRemembersTheWholeUnservedTail(t *testing.T) {
	roster := func(readyLow bool) creditAccounts {
		all := make(creditAccounts)
		for _, id := range []int64{1, 2, 3, 4, 9, 14, 15, 21} {
			cred := subscription.Credential{ID: id, AuthState: "ready"}
			switch id {
			case 1, 15:
				cred.Account.Email = "one@example.test"
			case 4, 9:
				cred.Account.Email = "two@example.test"
			}
			if !readyLow && (id == 1 || id == 4) {
				cred.AuthState = "reauthorization_required"
			}
			all.add(creditMember{group: subscription.Group{ID: 1, ChannelID: "codex"}, cred: cred})
		}
		return all
	}
	first := roster(false)
	plan := first.plan(nil, time.Now(), nil)
	// 2 and 3 completed. Both 9 and 15 will be represented by lower
	// IDs next time, with independent accounts interleaved in the tail.
	remaining := first.unfinished(plan[2:])
	next := roster(true).plan(nil, time.Now(), remaining)
	var got []int64
	for _, m := range next {
		got = append(got, m.cred.ID)
	}
	if !slices.Equal(got, []int64{4, 14, 1, 21, 2, 3}) {
		t.Fatalf("changed or lost unserved accounts: %v", got)
	}
}

// Multiple old aliases are evidence for the same turn. They can recover
// one turn after a change in group, but cannot produce six turns when
// the account splits and block an independent account waiting behind it.
func TestCreditBacklogKeepsOneTurnPerAccount(t *testing.T) {
	member := func(group, id int64, email string, ready bool) creditMember {
		c := subscription.Credential{ID: id, AuthState: "ready"}
		if !ready {
			c.AuthState = "reauthorization_required"
		}
		c.Account.Email = email
		return creditMember{group: subscription.Group{ID: group, ChannelID: "codex"}, cred: c}
	}
	old := make(creditAccounts)
	old.add(member(1, 1, "a@example.test", true))
	old.add(member(1, 2, "a@example.test", true))
	old.add(member(1, 3, "b@example.test", true))
	old.add(member(1, 4, "b@example.test", false))
	old.add(member(1, 5, "c@example.test", true))
	old.add(member(1, 6, "d@example.test", true))
	backlog := old.unfinished(old.plan(nil, time.Now(), nil))
	if len(backlog) != 4 {
		t.Fatalf("turns=%d, want 4", len(backlog))
	}
	all := make(creditAccounts)
	for _, m := range []creditMember{
		member(1, 1, "another@example.test", true), member(1, 2, "a@example.test", true),
		member(1, 4, "", true), member(2, 8, "c@example.test", true), member(1, 6, "d@example.test", true),
	} {
		all.add(m)
	}
	var got []int64
	for _, m := range all.plan(nil, time.Now(), backlog) {
		got = append(got, m.cred.ID)
	}
	if !slices.Equal(got, []int64{2, 4, 8, 6, 1}) {
		t.Fatalf("served out of turn: %v", got)
	}
}

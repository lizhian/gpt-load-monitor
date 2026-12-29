package main

import (
	"net/http"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"gpt-load-monitor/internal/gptload"
)

func TestRequestBatchWorkersAndCoverage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, n := range []int{0, 1, 3, 8, 9, 8192} {
			started := atomic.Int32{}
			release := make(chan struct{})
			done := make(chan struct{})
			seen := make([]atomic.Int32, n)
			go func() {
				runRequestBatch(n, func(i int) {
					started.Add(1)
					<-release
					seen[i].Add(1)
				})
				close(done)
			}()
			synctest.Wait()
			if got, want := int(started.Load()), min(n, gptload.MaxConcurrentRequests); got != want {
				t.Errorf("batch size %d: started %d workers, want %d", n, got, want)
			}
			close(release)
			<-done
			for i := range seen {
				if hits := seen[i].Load(); hits != 1 {
					t.Fatalf("batch size %d: index %d visited %d times", n, i, hits)
				}
			}
		}
	})
}

func TestIncompleteCredentialsCannotAuthorizeBackgroundWrites(t *testing.T) {
	for name, inventory := range map[string]string{
		"ambiguous ID":      `{"items":[{"credential_id":11,"credential_id":null,"auth_state":"ready"}]}`,
		"case alias":        `{"items":[{"credential_id":11,"CREDENTIAL_ID":12,"auth_state":"ready"}]}`,
		"escaped alias":     `{"items":[{"credential_id":11,"auth_state":"unavailable","auth_\u0073tate":"ready"}]}`,
		"reused list":       `{"items":[{"credential_id":11,"auth_state":"ready"}],"items":[{"credential_id":12}]}`,
		"reused after null": `{"items":[{"credential_id":11,"auth_state":"ready"}],"items":[null]}`,
		"short":             `{"pagination":{"page":1,"total_pages":1,"total_items":2},"items":[{"credential_id":1,"auth_state":"ready"}]}`,
		"invalid row":       `{"pagination":{"total_items":2},"items":[{"credential_id":1,"auth_state":"ready","observation":` + creditObservation + `},null]}`,
	} {
		t.Run(name, func(t *testing.T) {
			var unexpected atomic.Int32
			runner := testCreditRunner(t, time.Now, "quota", func(r *http.Request) (*http.Response, error) {
				switch r.URL.Path {
				case "/api/modern/groups":
					return upstreamData(`{"items":[{"id":1,"channel_id":"codex","connection_type":"subscription","enabled":true,"model_names":["astra"]}]}`)
				case "/api/modern/groups/1/credentials":
					return upstreamData(inventory)
				default:
					unexpected.Add(1)
					return upstreamData(`{}`)
				}
			})
			manager := newSubscriptionManager(runner.upstream, testStores(t).fastMode, true, time.Hour, time.Now)
			if _, err := manager.fastMode.Apply(fastModeInput{Mode: ptr("always_on")}); err != nil {
				t.Fatal(err)
			}
			if err := manager.RunOnce(t.Context()); err == nil || manager.Status().Error == "" {
				t.Error("weight task accepted an incomplete credential list")
			}
			if err := runner.RunOnce(t.Context()); err == nil || runner.Status().Error == "" {
				t.Error("credit task accepted an incomplete credential list")
			}
			if unexpected.Load() != 0 {
				t.Fatalf("started %d operations with incomplete inventory", unexpected.Load())
			}
		})
	}
}

func TestConflictingInventoryIDsStopActionsAtTheList(t *testing.T) {
	const group = `{"id":1,"channel_id":"codex","connection_type":"subscription","enabled":true,"model_names":["astra"]}`
	const key = `{"id":9,"name":"模型检测","status":"disabled"}`
	for _, tc := range []struct{ name, groups, keys string }{
		{"duplicate", group + "," + group, key + `,{"id":9,"name":"other","status":"active"}`},
		{"repeated field", `{"id":2,"ID":1,"channel_id":"codex","connection_type":"subscription","enabled":true,"model_names":["astra"]}`, `{"id":5,"id":9,"name":"模型检测","status":"disabled"}`},
		{"invalid", group + ",null", key + `,{"name":"模型检测","status":"active"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var settingsWrites, keyWrites, details atomic.Int32
			u := gptload.New("https://upstream.test", "test", transportFunc(func(r *http.Request) (*http.Response, error) {
				switch r.URL.Path {
				case "/api/modern/groups":
					return upstreamData(`{"items":[` + tc.groups + `]}`)
				case "/api/access-keys/options":
					return upstreamData(`[` + tc.keys + `]`)
				case "/api/groups/1/settings":
					if r.Method == http.MethodPut {
						settingsWrites.Add(1)
					}
					return upstreamData(`{"overrides":{}}`)
				case "/api/modern/groups/1/credentials":
					details.Add(1)
					return upstreamData(`{"items":[]}`)
				default:
					keyWrites.Add(1)
					return upstreamData(`{}`)
				}
			}))
			stores := testStores(t)
			manager := newSubscriptionManager(u, stores.fastMode, true, time.Hour, time.Now)
			save, err := manager.UpdateFastMode(t.Context(), fastModeInput{Mode: ptr("always_on")})
			if err != nil || save.SyncError == "" || save.FastMode == nil || save.FastMode.State != "unknown" {
				t.Errorf("save did not report a failed sync: %+v, %v", save, err)
			}
			if err := manager.RunOnce(t.Context()); err == nil {
				t.Error("scheduled task accepted conflicting groups")
			}
			key := newDetectionKey(u, stores.modelDetect)
			if err := key.withKey(t.Context(), "test", func(string) { t.Error("unexpected probe") }); err == nil {
				t.Error("ambiguous key list accepted")
			}
			if settingsWrites.Load() != 0 || keyWrites.Load() != 0 || details.Load() != 0 {
				t.Errorf("got %d settings writes, %d key operations and %d detail requests after conflicting IDs", settingsWrites.Load(), keyWrites.Load(), details.Load())
			}
		})
	}
}

func TestGroupInventoryDistinguishesMissingFromEmpty(t *testing.T) {
	for _, body := range []string{`{}`, `{"items":null}`, `{"items":[]}`} {
		t.Run(body, func(t *testing.T) {
			r := testCreditRunner(t, time.Now, "quota", func(req *http.Request) (*http.Response, error) {
				if req.URL.Path != "/api/modern/groups" {
					t.Errorf("unexpected follow-up from incomplete or empty inventory: %s", req.URL)
				}
				return upstreamData(body)
			})
			m := newSubscriptionManager(r.upstream, testStores(t).fastMode, true, time.Minute, time.Now)
			result, err := m.UpdateFastMode(t.Context(), fastModeInput{Mode: ptr("always_on")})
			if err != nil || m.fastMode.Snapshot().Value.Mode != "always_on" {
				t.Fatalf("local save failed: %v", err)
			}
			scanErr := r.RunOnce(t.Context())
			if body == `{"items":[]}` {
				if scanErr != nil || result.SyncError != "" || result.FastMode != nil || r.Status().Error != "" {
					t.Errorf("empty inventory: save=%+v scan=%v", result, scanErr)
				}
			} else if scanErr == nil || r.Status().Error == "" || result.SyncError == "" || result.FastMode == nil || result.FastMode.State != "unknown" {
				t.Errorf("missing inventory: save=%+v scan=%v", result, scanErr)
			}
		})
	}
}

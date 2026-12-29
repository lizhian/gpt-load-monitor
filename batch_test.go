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
		"short":       `{"pagination":{"page":1,"total_pages":1,"total_items":2},"items":[{"credential_id":1,"auth_state":"ready"}]}`,
		"invalid row": `{"pagination":{"total_items":2},"items":[{"credential_id":1,"auth_state":"ready","observation":` + creditObservation + `},null]}`,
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

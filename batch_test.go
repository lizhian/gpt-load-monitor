package main

import (
	"sync/atomic"
	"testing"
	"testing/synctest"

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

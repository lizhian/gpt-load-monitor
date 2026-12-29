package main

import (
	"sync"

	"gpt-load-monitor/internal/gptload"
)

// runRequestBatch limits the workers created by each fan-out. Independent
// batches still share the client's transport limit. Visit every index even
// on cancellation so each caller can record its own missing/error result.
func runRequestBatch(count int, work func(int)) {
	if count == 1 {
		work(0)
		return
	}
	jobs := make(chan int)
	var workers sync.WaitGroup
	for range min(count, gptload.MaxConcurrentRequests) {
		workers.Go(func() {
			for i := range jobs {
				work(i)
			}
		})
	}
	for i := range count {
		jobs <- i
	}
	close(jobs)
	workers.Wait()
}

package main

import (
	"context"
	"slices"
	"sync"
	"time"

	"gpt-load-monitor/internal/period"
	"gpt-load-monitor/internal/usage"
)

const (
	modelCacheTTL     = 2 * time.Minute
	modelCacheTimeout = 3 * time.Second
)

type modelUsageReader func(context.Context, period.Span, string) (usage.Summary, error)

type modelCacheStore struct {
	now  func() time.Time
	read modelUsageReader
	mu   sync.Mutex
	// One active or cached batch per preset bounds memory and upstream work.
	byRange map[string]*modelCacheBatch
	slots   chan struct{}
}

type modelCacheBatch struct {
	models  []string
	expires time.Time
	done    chan struct{}
	data    modelCacheData
}

type modelCacheData struct {
	period.Span
	Items []modelCacheRate `json:"items"`
}

type modelCacheRate struct {
	Model string   `json:"model"`
	Rate  *float64 `json:"cache_hit_rate"`
}

func newModelCache(now func() time.Time, read modelUsageReader) *modelCacheStore {
	return &modelCacheStore{now: now, read: read, byRange: make(map[string]*modelCacheBatch), slots: make(chan struct{}, 2)}
}

// Rates returns a read-only batch. One viewer owns the load; waiters can
// leave independently. A changed model set waits for the current batch to
// finish before replacing it, keeping one batch per preset.
func (store *modelCacheStore) Rates(parent context.Context, preset period.Preset, models []string) (modelCacheData, error) {
	models = slices.Clone(models)
	slices.Sort(models)
	models = slices.Compact(models)
	deadline := time.Now().Add(modelCacheTimeout)
	ctx, cancel := context.WithDeadline(parent, deadline)
	defer cancel()
	for ctx.Err() == nil {
		now := store.now()
		span := preset.Span(now)
		store.mu.Lock()
		batch := store.byRange[preset.Key]
		if batch != nil {
			select {
			case <-batch.done:
				if now.Before(batch.expires) && slices.Equal(batch.models, models) && (!preset.Calendar() || batch.data.From == span.From) {
					store.mu.Unlock()
					return batch.data, nil
				}
			default:
				store.mu.Unlock()
				select {
				case <-batch.done:
				case <-ctx.Done():
				}
				continue
			}
		}
		batch = &modelCacheBatch{
			models: models, expires: now.Add(modelCacheTTL), done: make(chan struct{}),
			data: modelCacheData{Span: span, Items: make([]modelCacheRate, len(models))},
		}
		store.byRange[preset.Key] = batch
		store.mu.Unlock()

		loadCtx, stop := context.WithDeadline(context.WithoutCancel(ctx), deadline)
		store.load(loadCtx, batch)
		stop()
		close(batch.done)
		return batch.data, nil
	}
	return modelCacheData{}, ctx.Err()
}

func (store *modelCacheStore) load(ctx context.Context, batch *modelCacheBatch) {
	var group sync.WaitGroup
	for i, model := range batch.models {
		batch.data.Items[i].Model = model
		group.Go(func() {
			select {
			case store.slots <- struct{}{}:
				defer func() { <-store.slots }()
			case <-ctx.Done():
				return
			}
			if ctx.Err() != nil {
				return
			}
			summary, err := store.read(ctx, batch.data.Span, model)
			if err == nil {
				batch.data.Items[i].Rate = summary.CacheHitRate()
			}
		})
	}
	group.Wait()
}

package main

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	modelCacheTTL     = 2 * time.Minute
	modelCacheTimeout = 3 * time.Second
)

type modelCacheStore struct {
	mu sync.Mutex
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
	From  int64            `json:"from_ms"`
	To    int64            `json:"to_ms"`
	Items []modelCacheRate `json:"items"`
}

type modelCacheRate struct {
	Model string   `json:"model"`
	Rate  *float64 `json:"cache_hit_rate"`
}

func (a *app) modelCacheRates(w http.ResponseWriter, r *http.Request) {
	if !a.authenticated(r) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "请重新登录。"})
		return
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	period := usageRange(query.Get("range"))
	models := query["model"]
	if err != nil || period == "" || len(query["range"]) != 1 || len(models) == 0 || len(models) > 10 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请选择有效的统计时间范围和模型。"})
		return
	}
	for _, model := range models {
		if model == "" || len(model) > 255 || !utf8.ValidString(model) || strings.TrimSpace(model) != model ||
			strings.ContainsFunc(model, unicode.IsControl) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请选择有效的模型。"})
			return
		}
	}
	slices.Sort(models)
	models = slices.Compact(models)

	deadline := time.Now().Add(modelCacheTimeout)
	ctx, cancel := context.WithDeadline(r.Context(), deadline)
	defer cancel()

	store := &a.modelCache
	for ctx.Err() == nil {
		now := a.now()
		span := selectedUsageSpan(period, now)
		store.mu.Lock()
		batch := store.byRange[period]
		if batch != nil {
			sameQuery := slices.Equal(batch.models, models) && now.Before(batch.expires) &&
				((period != "today" && period != "yesterday") || batch.data.From == span.from)
			select {
			case <-batch.done:
				if sameQuery {
					store.mu.Unlock()
					writeJSON(w, http.StatusOK, batch.data)
					return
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
			data: modelCacheData{From: span.from, To: span.to, Items: make([]modelCacheRate, len(models))},
		}
		store.byRange[period] = batch
		store.mu.Unlock()

		// A shared batch can finish for other viewers if its first viewer switches ranges.
		loadCtx, stop := context.WithDeadline(context.WithoutCancel(ctx), deadline)
		a.loadModelCacheRates(loadCtx, span, batch)
		stop()
		close(batch.done)
		writeJSON(w, http.StatusOK, batch.data)
		return
	}
	writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "缓存命中率暂时无法更新。"})
}

func (a *app) loadModelCacheRates(ctx context.Context, span usageSpan, batch *modelCacheBatch) {
	var group sync.WaitGroup
	for i, model := range batch.models {
		batch.data.Items[i].Model = model
		group.Go(func() {
			select {
			case a.modelCache.slots <- struct{}{}:
				defer func() { <-a.modelCache.slots }()
			case <-ctx.Done():
				return
			}
			if ctx.Err() != nil {
				return
			}
			summary, err := a.upstream.readUsageSummary(ctx, span, url.Values{"upstream_model": {model}})
			if err == nil {
				batch.data.Items[i].Rate = summary.cacheHitRate()
			}
		})
	}
	group.Wait()
}

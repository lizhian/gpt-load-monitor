package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"gpt-load-monitor/internal/gptload"
)

const weightAdjustTimeout = 45 * time.Second

type weightAdjustStatus struct {
	Enabled       bool   `json:"enabled"`
	LastRunAt     int64  `json:"last_run_at_ms,omitempty"`
	Error         string `json:"error,omitempty"`
	FastModeError string `json:"fast_mode_error,omitempty"`
}

type weightAdjuster struct {
	upstream *gptload.Client
	enabled  bool
	interval time.Duration
	now      func() time.Time
	fastMode *fastModeStore

	mu     sync.RWMutex
	status weightAdjustStatus
}

func newWeightAdjuster(u *gptload.Client, store *fastModeStore, enabled bool, interval time.Duration, now func() time.Time) *weightAdjuster {
	return &weightAdjuster{
		upstream: u,
		enabled:  enabled,
		interval: interval,
		now:      now,
		fastMode: store,
		status:   weightAdjustStatus{Enabled: enabled},
	}
}

func (w *weightAdjuster) Status() weightAdjustStatus {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.status
}

func (w *weightAdjuster) Start(ctx context.Context) {
	if !w.enabled || w.interval <= 0 {
		return
	}
	run := func() {
		runCtx, cancel := context.WithTimeout(ctx, weightAdjustTimeout)
		defer cancel()
		_ = w.RunOnce(runCtx)
	}
	run()

	ticker := time.NewTicker(w.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			run()
		}
	}
}

func (w *weightAdjuster) RunOnce(ctx context.Context) error {
	if !w.enabled {
		return nil
	}
	now := w.now()
	snap, err := loadSubscriptionSnapshot(ctx, w.upstream, now)
	if err != nil {
		log.Printf("GPT-Load auto-weight snapshot: %v", err)
		w.recordStatus(now, "订阅账号与额度拉取失败，本轮未调整权重。", "")
		return err
	}

	planned := snap.WeightUpdates(now)
	var failed atomic.Int64
	var wg sync.WaitGroup
	for _, item := range planned {
		wg.Go(func() {
			if err := w.upstream.UpdateWeight(ctx, item.GroupID, item.CredentialID, item.Target); err != nil {
				failed.Add(1)
				log.Printf("GPT-Load auto-weight update group=%d credential=%d target=%d: %v", item.GroupID, item.CredentialID, item.Target, err)
			}
		})
	}
	wg.Wait()

	var weightErr error
	var weightErrMsg string
	if count := failed.Load(); count > 0 {
		weightErrMsg = fmt.Sprintf("本轮 %d/%d 个凭据权重更新失败，详见服务端日志。", count, len(planned))
		weightErr = errors.New(weightErrMsg)
	}
	fastErr := syncFastMode(ctx, w.upstream, snap, w.fastMode.Get())
	var fastErrMsg string
	if fastErr != nil {
		fastErrMsg = fastErr.Error()
	}
	w.recordStatus(now, weightErrMsg, fastErrMsg)
	return errors.Join(weightErr, fastErr)
}

func (w *weightAdjuster) recordStatus(now time.Time, errMsg, fastModeErrMsg string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.status.LastRunAt = now.UnixMilli()
	w.status.Error = errMsg
	w.status.FastModeError = fastModeErrMsg
}

func (w *weightAdjuster) recordFastModeError(errMsg string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.status.FastModeError = errMsg
}

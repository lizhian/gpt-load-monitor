package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"gpt-load-monitor/internal/fastmode"
	"gpt-load-monitor/internal/gptload"
)

const backgroundTimeout = 45 * time.Second

type weightAdjustStatus struct {
	Enabled       bool   `json:"enabled"`
	LastRunAt     int64  `json:"last_run_at_ms,omitempty"`
	Error         string `json:"error,omitempty"`
	FastModeError string `json:"fast_mode_error,omitempty"`
}

type subscriptionManager struct {
	upstream      *gptload.Client
	enabled       bool
	interval      time.Duration
	now           func() time.Time
	fastMode      *policyStore[fastmode.Config]
	fastSync      chan struct{}
	manualUpdates atomic.Uint64

	mu     sync.RWMutex
	status weightAdjustStatus
}

func newSubscriptionManager(u *gptload.Client, store *policyStore[fastmode.Config], enabled bool, interval time.Duration, now func() time.Time) *subscriptionManager {
	return &subscriptionManager{
		upstream: u,
		enabled:  enabled,
		interval: interval,
		now:      now,
		fastMode: store,
		fastSync: make(chan struct{}, 1),
		status:   weightAdjustStatus{Enabled: enabled},
	}
}

func (m *subscriptionManager) Status() weightAdjustStatus {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.status
}

func (m *subscriptionManager) Start(ctx context.Context) {
	if !m.enabled || m.interval <= 0 {
		return
	}
	run := func() {
		runCtx, cancel := context.WithTimeout(ctx, backgroundTimeout)
		defer cancel()
		_ = m.RunOnce(runCtx)
	}
	run()

	ticker := time.NewTicker(m.interval)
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

func (m *subscriptionManager) RunOnce(ctx context.Context) error {
	if !m.enabled {
		return nil
	}
	version := m.manualUpdates.Load()
	now := m.now()
	snap, err := loadSubscriptionSnapshot(ctx, m.upstream, now)
	if err != nil {
		log.Printf("GPT-Load auto-weight snapshot: %v", err)
		m.recordWeights(now, "订阅账号与额度拉取失败，本轮未调整权重。")
		return err
	}

	planned := snap.WeightUpdates(now)
	var failed atomic.Int64
	var wg sync.WaitGroup
	for _, item := range planned {
		wg.Go(func() {
			if err := m.upstream.UpdateWeight(ctx, item.GroupID, item.CredentialID, item.Target); err != nil {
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
	fastErr := m.withFastSync(ctx, &version, func(cfg fastmode.Config) error {
		return syncFastMode(ctx, m.upstream, snap, cfg)
	})
	m.recordWeights(now, weightErrMsg)
	return errors.Join(weightErr, fastErr)
}

func (m *subscriptionManager) recordWeights(now time.Time, errMsg string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.status.LastRunAt = now.UnixMilli()
	m.status.Error = errMsg
}

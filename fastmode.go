package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"sync/atomic"

	"gpt-load-monitor/internal/fastmode"
	"gpt-load-monitor/internal/gptload"
	"gpt-load-monitor/internal/subscription"
)

type fastModeInput struct {
	Mode                 *string  `json:"mode"`
	ThresholdUSD         *float64 `json:"threshold_usd"`
	ResetCreditThreshold *int64   `json:"reset_credit_threshold"`
}

func (input fastModeInput) apply(cfg fastmode.Config) (fastmode.Config, error) {
	cfg.Mode = ""
	if input.Mode != nil {
		cfg.Mode = *input.Mode
	}
	if input.ThresholdUSD != nil {
		cfg.ThresholdUSD = *input.ThresholdUSD
	}
	if input.ResetCreditThreshold != nil {
		cfg.ResetCreditThreshold = *input.ResetCreditThreshold
	}
	return fastmode.Validate(cfg)
}

func (input fastModeInput) fromFile() (fastmode.Config, error) {
	if input.Mode == nil || input.ThresholdUSD == nil {
		return fastmode.Config{}, errors.New("missing mode or threshold_usd")
	}
	return input.apply(fastmode.DefaultConfig())
}

type fastModeStore struct {
	mu      sync.RWMutex
	cfg     fastmode.Config
	persist func(fastmode.Config) error
}

func (s *fastModeStore) Get() fastmode.Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg
}

var errFastModeSave = errors.New("Fast 模式配置保存失败，请检查存储目录权限。")

func (s *fastModeStore) Apply(input fastModeInput) (fastmode.Config, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	next, err := input.apply(s.cfg)
	if err != nil {
		return fastmode.Config{}, err
	}
	if err := s.persist(next); err != nil {
		log.Printf("GPT-Load save fast mode config: %v", err)
		return fastmode.Config{}, errFastModeSave
	}
	s.cfg = next
	return next, nil
}

type fastModeStatus struct {
	fastmode.Config
	subscription.Totals
	State    string `json:"state"`
	Writable bool   `json:"writable"`
	Error    string `json:"error,omitempty"`
}

func (m *subscriptionManager) fastStatus(ctx context.Context, snap subscriptionSnapshot, cfg fastmode.Config) *fastModeStatus {
	targets := snap.FastTargets
	if len(targets) == 0 {
		return nil
	}
	status := &fastModeStatus{
		Config:   cfg,
		State:    fastmode.Unknown,
		Totals:   snap.FastTotals,
		Writable: m.enabled,
	}

	states := make([]string, len(targets))
	errs := make([]error, len(targets))
	var wg sync.WaitGroup
	for i, target := range targets {
		wg.Go(func() {
			overrides, err := m.upstream.GroupOverrides(ctx, target.GroupID)
			if err != nil {
				errs[i] = err
				return
			}
			states[i], errs[i] = fastmode.Inspect(overrides, target.Models)
		})
	}
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			if ctx.Err() == nil {
				log.Printf("GPT-Load fast mode status group=%d: %v", targets[i].GroupID, err)
			}
			status.State = fastmode.Unknown
			status.Error = "Fast 模式状态暂时无法更新。"
			return status
		}
	}

	status.State = states[0]
	for _, state := range states[1:] {
		if state != status.State {
			status.State = fastmode.Partial
			break
		}
	}
	return status
}

func syncFastMode(ctx context.Context, u *gptload.Client, snap subscriptionSnapshot, cfg fastmode.Config) error {
	if len(snap.FastTargets) == 0 {
		return nil
	}
	enable, change := cfg.Decide(snap.FastTotals)
	if !change {
		return nil
	}
	targets := snap.FastTargets
	var failed atomic.Int64
	var wg sync.WaitGroup
	for _, target := range targets {
		wg.Go(func() {
			overrides, err := u.GroupOverrides(ctx, target.GroupID)
			if err != nil {
				failed.Add(1)
				log.Printf("GPT-Load fast mode fetch group=%d: %v", target.GroupID, err)
				return
			}
			next, changed, err := fastmode.Apply(overrides, target.Models, enable)
			if err != nil {
				failed.Add(1)
				log.Printf("GPT-Load fast mode apply group=%d: %v", target.GroupID, err)
				return
			}
			if !changed {
				return
			}
			if err := u.UpdateOverrides(ctx, target.GroupID, next); err != nil {
				failed.Add(1)
				log.Printf("GPT-Load fast mode update group=%d enable=%t: %v", target.GroupID, enable, err)
			}
		})
	}
	wg.Wait()

	if count := failed.Load(); count > 0 {
		return fmt.Errorf("本轮 %d/%d 个分组 Fast 模式更新失败，详见服务端日志。", count, len(targets))
	}
	return nil
}

// Save the policy independently of upstream availability. Periodic and
// manual writers share this gate for the entire read/modify/write cycle,
// and read the current policy only after they have the turn to apply it.
func (m *subscriptionManager) withFastSync(ctx context.Context, snapshotVersion *uint64, run func(fastmode.Config) error) error {
	version := m.manualUpdates.Load()
	select {
	case m.fastSync <- struct{}{}:
		defer func() { <-m.fastSync }()
	case <-ctx.Done():
		if snapshotVersion == nil {
			m.recordFastSync(version, errFastModeBusy)
		}
		return errFastModeBusy
	}
	// A manual save does its own fresh sync. A scheduled snapshot that
	// predates it must not overwrite that result or clear its error.
	version = m.manualUpdates.Load()
	if snapshotVersion != nil && *snapshotVersion != version {
		return nil
	}
	err := run(m.fastMode.Get())
	m.recordFastSync(version, err)
	return err
}

func (m *subscriptionManager) recordFastSync(version uint64, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if version != m.manualUpdates.Load() {
		return
	}
	m.status.FastModeError = ""
	if err != nil {
		m.status.FastModeError = err.Error()
	}
}

var errFastModeBusy = errors.New("等待 Fast 模式同步超时，将于下轮定时任务重试。")

type fastModeResponse struct {
	FastMode  *fastModeStatus `json:"fast_mode,omitempty"`
	SyncError string          `json:"sync_error,omitempty"`
}

func (m *subscriptionManager) UpdateFastMode(ctx context.Context, input fastModeInput) (fastModeResponse, error) {
	saved, err := m.fastMode.Apply(input)
	if err != nil {
		return fastModeResponse{}, err
	}
	m.manualUpdates.Add(1)
	ctx, cancel := context.WithTimeout(ctx, dashboardTimeout)
	defer cancel()
	var result fastModeResponse
	err = m.withFastSync(ctx, nil, func(cfg fastmode.Config) error {
		status, err := m.syncAndInspect(ctx, cfg)
		result.FastMode = status
		return err
	})
	if err != nil {
		result.SyncError = err.Error()
		if errors.Is(err, errFastModeBusy) {
			result.FastMode = m.unknownFastMode(saved)
		}
	}
	return result, nil
}

func (m *subscriptionManager) unknownFastMode(cfg fastmode.Config) *fastModeStatus {
	return &fastModeStatus{Config: cfg, State: fastmode.Unknown, Writable: m.enabled, Error: "Fast 模式状态暂时无法更新。"}
}

func (m *subscriptionManager) syncAndInspect(ctx context.Context, validated fastmode.Config) (*fastModeStatus, error) {
	var err error
	var snap subscriptionSnapshot
	source := "订阅额度"
	if validated.Mode == fastmode.AlwaysOn || validated.Mode == fastmode.AlwaysOff {
		source = "目标分组列表"
		var groups gptload.Groups
		groups, err = m.upstream.Groups(ctx)
		snap.FastTargets = fastmode.Targets(groups.Items)
	} else {
		snap, err = loadSubscriptionSnapshot(ctx, m.upstream, m.now())
	}

	if err != nil {
		if ctx.Err() == nil {
			log.Printf("GPT-Load fast mode %s: %v", source, err)
		}
		return m.unknownFastMode(validated), errors.New(source + "拉取失败，配置已保存，将于下轮定时任务重试。")
	}
	err = syncFastMode(ctx, m.upstream, snap, validated)
	return m.fastStatus(ctx, snap, validated), err
}

package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math/big"
	"strconv"
	"sync/atomic"

	"gpt-load-monitor/internal/fastmode"
	"gpt-load-monitor/internal/gptload"
	"gpt-load-monitor/internal/subscription"
)

// Preserve the submitted decimal value before applying the domain's
// range and cent checks. A float64 alone could turn 1e-400 into zero.
type exactUSD float64

func (usd *exactUSD) UnmarshalJSON(raw []byte) error {
	text := string(raw)
	value, err := strconv.ParseFloat(text, 64)
	if err != nil {
		return errors.New("expected a numeric dollar amount")
	}
	// Accept equivalent spellings (1.00, 1e0) if and only if the shortest
	// round-trip decimal represents the same amount.
	if canonical := strconv.FormatFloat(value, 'f', -1, 64); text != canonical {
		input, ok := new(big.Rat).SetString(text)
		output, _ := new(big.Rat).SetString(canonical)
		if !ok || input.Cmp(output) != 0 {
			return errors.New("dollar amount loses precision")
		}
	}
	*usd = exactUSD(value)
	return nil
}

type fastModeInput struct {
	Mode                 *string   `json:"mode"`
	ThresholdUSD         *exactUSD `json:"threshold_usd,omitempty"`
	ResetCreditThreshold *int64    `json:"reset_credit_threshold,omitempty"`
}

func (input fastModeInput) apply(cfg fastmode.Config) (fastmode.Config, error) {
	cfg.Mode = ""
	if input.Mode != nil {
		cfg.Mode = *input.Mode
	}
	if input.ThresholdUSD != nil {
		cfg.ThresholdUSD = float64(*input.ThresholdUSD)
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
	runRequestBatch(len(targets), func(i int) {
		target := targets[i]
		overrides, err := m.upstream.GroupOverrides(ctx, target.GroupID)
		if err != nil {
			errs[i] = err
			return
		}
		states[i], errs[i] = fastmode.Inspect(overrides, target.Models)
	})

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

func syncFastMode(ctx context.Context, u *gptload.Client, snap subscriptionSnapshot, cfg policyVersion[fastmode.Config]) error {
	if len(snap.FastTargets) == 0 {
		return nil
	}
	enable, change := cfg.Value.Decide(snap.FastTotals)
	if !change {
		return nil
	}
	targets := snap.FastTargets
	var failed atomic.Int64
	runRequestBatch(len(targets), func(i int) {
		if cfg.superseded() {
			return
		}
		target := targets[i]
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
		if err := u.UpdateOverrides(ctx, target.GroupID, next, cfg.changed); err != nil {
			failed.Add(1)
			log.Printf("GPT-Load fast mode update group=%d enable=%t: %v", target.GroupID, enable, err)
		}
	})

	if count := failed.Load(); count > 0 {
		return fmt.Errorf("本轮 %d/%d 个分组 Fast 模式更新失败，详见服务端日志。", count, len(targets))
	}
	return nil
}

// Periodic and manual writers serialize the entire read/modify/write
// cycle. Only the initiating policy may claim the gate.
func (m *subscriptionManager) withFastSync(ctx context.Context, policy policyVersion[fastmode.Config], run func() error) error {
	select {
	case m.fastSync <- struct{}{}:
		defer func() { <-m.fastSync }()
	case <-policy.changed:
		return nil
	case <-ctx.Done():
		return errFastModeBusy
	}
	if policy.superseded() {
		return nil
	}
	err := run()
	m.recordFastSync(policy, err)
	return err
}

func (m *subscriptionManager) recordFastSync(policy policyVersion[fastmode.Config], err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if policy.superseded() {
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
	m.mu.Lock()
	saved, err := m.fastMode.Apply(input)
	if err == nil {
		m.status.FastModeError = ""
	}
	m.mu.Unlock()
	if err != nil {
		return fastModeResponse{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, dashboardTimeout)
	defer cancel()
	var result fastModeResponse
	err = m.withFastSync(ctx, saved, func() error {
		status, err := m.syncAndInspect(ctx, saved)
		result.FastMode = status
		return err
	})
	if saved.superseded() {
		// An omitted status means the last target disappeared. An obsolete
		// request cannot establish that or confirm the new upstream state.
		return fastModeResponse{FastMode: m.unknownFastMode(m.fastMode.Snapshot().Value)}, nil
	}
	if err != nil {
		result.SyncError = err.Error()
		if errors.Is(err, errFastModeBusy) {
			m.recordFastSync(saved, err)
			result.FastMode = m.unknownFastMode(saved.Value)
		}
	}
	return result, nil
}

func (m *subscriptionManager) unknownFastMode(cfg fastmode.Config) *fastModeStatus {
	return &fastModeStatus{Config: cfg, State: fastmode.Unknown, Writable: m.enabled, Error: "Fast 模式状态暂时无法更新。"}
}

func (m *subscriptionManager) syncAndInspect(ctx context.Context, policy policyVersion[fastmode.Config]) (*fastModeStatus, error) {
	validated := policy.Value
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
	err = syncFastMode(ctx, m.upstream, snap, policy)
	if policy.superseded() {
		return nil, nil
	}
	return m.fastStatus(ctx, snap, validated), err
}

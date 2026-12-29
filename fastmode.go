package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"gpt-load-monitor/internal/gptload"
	"gpt-load-monitor/internal/subscription"
)

const (
	defaultFastModeThresholdUSD = 100.0
	maxFastModeThresholdUSD     = 1e9
	fastModePolicyAuto          = "auto"
	fastModePolicyResetCredits  = "reset_credits"
	fastModePolicyAlwaysOn      = "always_on"
	fastModePolicyAlwaysOff     = "always_off"
	fastModeParamKey            = "service_tier"
	fastModeParamValue          = "priority"
	fastModeRemovePointer       = "/service_tier"
	fastModeStateOn             = "on"
	fastModeStateOff            = "off"
	fastModeStatePartial        = "partial"
	fastModeStateUnknown        = "unknown"
)

type fastModeConfig struct {
	Mode                 string  `json:"mode"`
	ThresholdUSD         float64 `json:"threshold_usd"`
	ResetCreditThreshold int64   `json:"reset_credit_threshold"`
}

func defaultFastModeConfig() fastModeConfig {
	return fastModeConfig{
		Mode:                 fastModePolicyAuto,
		ThresholdUSD:         defaultFastModeThresholdUSD,
		ResetCreditThreshold: 1,
	}
}

func validateFastModeConfig(cfg fastModeConfig) (fastModeConfig, error) {
	mode := strings.TrimSpace(cfg.Mode)
	switch mode {
	case fastModePolicyAuto, fastModePolicyResetCredits, fastModePolicyAlwaysOn, fastModePolicyAlwaysOff:
	default:
		return fastModeConfig{}, errors.New("Fast 模式策略仅支持安全额度自动、重置卡自动、始终开启或始终关闭。")
	}
	if cfg.ResetCreditThreshold < 1 {
		return fastModeConfig{}, errors.New("重置卡数量临界值必须为正整数。")
	}
	if math.IsNaN(cfg.ThresholdUSD) || math.IsInf(cfg.ThresholdUSD, 0) || cfg.ThresholdUSD < 0 || cfg.ThresholdUSD > maxFastModeThresholdUSD {
		return fastModeConfig{}, errors.New("安全额度临界值必须为不小于 0 且最多两位小数的美元数值。")
	}
	scaled := cfg.ThresholdUSD * 100
	rounded := math.Round(scaled)
	if math.Abs(scaled-rounded) > 1e-6 {
		return fastModeConfig{}, errors.New("安全额度临界值必须为不小于 0 且最多两位小数的美元数值。")
	}
	normalized := rounded / 100
	if normalized == 0 {
		normalized = 0
	}
	cfg.Mode = mode
	cfg.ThresholdUSD = normalized
	return cfg, nil
}

type fastModeInput struct {
	Mode                 *string  `json:"mode"`
	ThresholdUSD         *float64 `json:"threshold_usd"`
	ResetCreditThreshold *int64   `json:"reset_credit_threshold"`
}

func (cfg fastModeConfig) applyInput(input fastModeInput) (fastModeConfig, error) {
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
	return validateFastModeConfig(cfg)
}

func (input fastModeInput) fromFile() (fastModeConfig, error) {
	if input.Mode == nil || input.ThresholdUSD == nil {
		return fastModeConfig{}, errors.New("missing mode or threshold_usd")
	}
	return defaultFastModeConfig().applyInput(input)
}

type fastModeStore struct {
	mu      sync.RWMutex
	cfg     fastModeConfig
	persist func(fastModeConfig) error
}

func (s *fastModeStore) Get() fastModeConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg
}

var errFastModeSave = errors.New("Fast 模式配置保存失败，请检查存储目录权限。")

func (s *fastModeStore) Apply(input fastModeInput) (fastModeConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	next, err := s.cfg.applyInput(input)
	if err != nil {
		return fastModeConfig{}, err
	}
	if err := s.persist(next); err != nil {
		log.Printf("GPT-Load save fast mode config: %v", err)
		return fastModeConfig{}, errFastModeSave
	}
	s.cfg = next
	return next, nil
}

type fastModeStatus struct {
	fastModeConfig
	subscription.Totals
	State    string `json:"state"`
	Writable bool   `json:"writable"`
	Error    string `json:"error,omitempty"`
}

func isFastModeModel(name string) bool {
	parts := strings.FieldsFunc(strings.ToLower(strings.TrimSpace(name)), func(r rune) bool {
		return !(r >= 'a' && r <= 'z') && !(r >= '0' && r <= '9')
	})
	for _, part := range parts {
		switch part {
		case "luna", "terra", "sol", "astra":
			return true
		}
	}
	return false
}

func extractFastModeModels(names []string) []string {
	if len(names) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(names))
	var matched []string
	for _, raw := range names {
		name := strings.TrimSpace(raw)
		if name == "" || !isFastModeModel(name) || seen[name] {
			continue
		}
		seen[name] = true
		matched = append(matched, name)
	}
	slices.Sort(matched)
	return matched
}

type parameterRuleMatch struct {
	Protocol string `json:"protocol"`
	Model    string `json:"model"`
}

type parameterRuleMeta struct {
	fields map[string]json.RawMessage
	match  parameterRuleMatch
}

func isJSONNull(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null"))
}

func decodeJSONWithNumbers(raw []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	return dec.Decode(dst)
}

func decodeParameterRuleSlice(overrides map[string]json.RawMessage) ([]json.RawMessage, error) {
	raw, exists := overrides["parameter_overrides"]
	if !exists || isJSONNull(raw) {
		return nil, nil
	}
	var rules []json.RawMessage
	if err := json.Unmarshal(raw, &rules); err != nil {
		return nil, err
	}
	return rules, nil
}

func parseParameterRuleMeta(raw json.RawMessage) (parameterRuleMeta, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return parameterRuleMeta{}, errors.New("parameter override rule must be a JSON object")
	}
	var match parameterRuleMatch
	if rawMatch, ok := fields["match"]; ok && !isJSONNull(rawMatch) {
		if err := json.Unmarshal(rawMatch, &match); err != nil {
			return parameterRuleMeta{}, err
		}
	}
	return parameterRuleMeta{fields: fields, match: match}, nil
}

func decodeRuleSetAndRemove(fields map[string]json.RawMessage) (map[string]any, []string, error) {
	var set map[string]any
	if rawSet, ok := fields["set"]; ok {
		if isJSONNull(rawSet) {
			return nil, nil, errors.New("set must be a JSON object")
		}
		if err := decodeJSONWithNumbers(rawSet, &set); err != nil || set == nil {
			return nil, nil, errors.New("set must be a JSON object")
		}
	}
	var remove []string
	if rawRemove, ok := fields["remove"]; ok {
		if isJSONNull(rawRemove) || bytes.TrimSpace(rawRemove)[0] != '[' {
			return nil, nil, errors.New("remove must be a JSON array")
		}
		if err := json.Unmarshal(rawRemove, &remove); err != nil || remove == nil {
			return nil, nil, errors.New("remove must be a JSON array")
		}
	}
	return set, remove, nil
}

func ruleMatchesModel(ruleModel, targetModel string) bool {
	if ruleModel == "" {
		return true
	}
	if prefix, ok := strings.CutSuffix(ruleModel, "*"); ok && len(prefix) > 0 && !strings.Contains(prefix, "*") {
		return strings.HasPrefix(targetModel, prefix)
	}
	return ruleModel == targetModel
}

func inspectGroupFastMode(overrides map[string]json.RawMessage, models []string) (string, error) {
	if len(models) == 0 {
		return fastModeStateOff, nil
	}
	rawRules, err := decodeParameterRuleSlice(overrides)
	if err != nil {
		return "", err
	}
	enabled := make([]bool, len(models))
	for _, rawRule := range rawRules {
		meta, err := parseParameterRuleMeta(rawRule)
		if err != nil {
			return "", err
		}
		set, remove, err := decodeRuleSetAndRemove(meta.fields)
		if err != nil {
			return "", err
		}
		// GPT-Load applies remove before set, so an explicit tier wins.
		tier, hasTier := set[fastModeParamKey]
		if meta.match.Protocol != "" || (!hasTier && !slices.Contains(remove, fastModeRemovePointer)) {
			continue
		}
		for i, model := range models {
			if ruleMatchesModel(meta.match.Model, model) {
				enabled[i] = tier == fastModeParamValue
			}
		}
	}
	onCount := 0
	for _, on := range enabled {
		if on {
			onCount++
		}
	}

	switch onCount {
	case len(models):
		return fastModeStateOn, nil
	case 0:
		return fastModeStateOff, nil
	default:
		return fastModeStatePartial, nil
	}
}

func applyGroupFastMode(overrides map[string]json.RawMessage, models []string, enable bool) (map[string]json.RawMessage, bool, error) {
	rawRules, err := decodeParameterRuleSlice(overrides)
	if err != nil {
		return nil, false, err
	}
	// A later wildcard or protocol rule can override an earlier exact match.
	lastMatch := make(map[string]int, len(models))
	metas := make([]parameterRuleMeta, len(rawRules))
	for _, model := range models {
		lastMatch[model] = -1
	}
	for i, rawRule := range rawRules {
		meta, err := parseParameterRuleMeta(rawRule)
		if err != nil {
			return nil, false, err
		}
		metas[i] = meta
		for _, model := range models {
			if ruleMatchesModel(meta.match.Model, model) {
				lastMatch[model] = i
			}
		}
	}

	changed := false
	nextRules := make([]json.RawMessage, 0, len(rawRules))
	for i, raw := range rawRules {
		meta := metas[i]
		last, target := lastMatch[meta.match.Model]
		if !target || meta.match.Protocol != "" {
			nextRules = append(nextRules, raw)
			continue
		}
		fields := meta.fields
		set, remove, err := decodeRuleSetAndRemove(fields)
		if err != nil {
			return nil, false, err
		}
		wantSet := i == last && enable
		wantRemove := i == last && !enable
		if i == last {
			delete(lastMatch, meta.match.Model)
		}
		tier, hasTier := set[fastModeParamKey]
		setMatches := !hasTier
		if wantSet {
			setMatches = tier == fastModeParamValue
		}
		if setMatches && slices.Contains(remove, fastModeRemovePointer) == wantRemove {
			nextRules = append(nextRules, raw)
			continue
		}
		changed = true
		delete(set, fastModeParamKey)
		if wantSet {
			if set == nil {
				set = make(map[string]any)
			}
			set[fastModeParamKey] = fastModeParamValue
		}
		remove = slices.DeleteFunc(remove, func(ptr string) bool { return ptr == fastModeRemovePointer })
		if wantRemove {
			remove = append(remove, fastModeRemovePointer)
		}
		delete(fields, "set")
		delete(fields, "remove")
		if len(set) > 0 {
			fields["set"], err = json.Marshal(set)
			if err != nil {
				return nil, false, err
			}
		}
		if len(remove) > 0 {
			fields["remove"], err = json.Marshal(remove)
			if err != nil {
				return nil, false, err
			}
		}
		if len(fields) == 1 {
			continue
		}
		encoded, err := json.Marshal(fields)
		if err != nil {
			return nil, false, err
		}
		nextRules = append(nextRules, encoded)
	}
	for _, model := range models {
		if _, missing := lastMatch[model]; !missing {
			continue
		}
		rule := map[string]any{"match": map[string]string{"model": model}}
		if enable {
			rule["set"] = map[string]string{fastModeParamKey: fastModeParamValue}
		} else {
			rule["remove"] = []string{fastModeRemovePointer}
		}
		encoded, err := json.Marshal(rule)
		if err != nil {
			return nil, false, err
		}
		nextRules = append(nextRules, encoded)
		delete(lastMatch, model)
		changed = true
	}
	if !changed {
		return overrides, false, nil
	}

	nextOverrides := maps.Clone(overrides)
	if nextOverrides == nil {
		nextOverrides = make(map[string]json.RawMessage)
	}
	encodedRules, err := json.Marshal(nextRules)
	if err != nil {
		return nil, false, err
	}
	nextOverrides["parameter_overrides"] = encodedRules
	return nextOverrides, true, nil
}

func fastModeTargets(groups []subscription.Group) []fastModeTargetGroup {
	var targets []fastModeTargetGroup
	for _, g := range groups {
		if !g.Enabled || !g.IsSubscription() {
			continue
		}
		if models := extractFastModeModels(g.ModelNames); len(models) > 0 {
			targets = append(targets, fastModeTargetGroup{
				GroupID: g.ID,
				Models:  models,
			})
		}
	}
	slices.SortFunc(targets, func(a, b fastModeTargetGroup) int {
		return cmp.Compare(a.GroupID, b.GroupID)
	})
	return targets
}

func (m *subscriptionManager) fastStatus(ctx context.Context, snap subscriptionSnapshot, cfg fastModeConfig) *fastModeStatus {
	targets := snap.FastTargets
	if len(targets) == 0 {
		return nil
	}
	status := &fastModeStatus{
		fastModeConfig: cfg,
		State:          fastModeStateUnknown,
		Totals:         snap.FastTotals,
		Writable:       m.enabled,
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
			states[i], errs[i] = inspectGroupFastMode(overrides, target.Models)
		})
	}
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			if ctx.Err() == nil {
				log.Printf("GPT-Load fast mode status group=%d: %v", targets[i].GroupID, err)
			}
			status.State = fastModeStateUnknown
			status.Error = "Fast 模式状态暂时无法更新。"
			return status
		}
	}

	status.State = states[0]
	for _, state := range states[1:] {
		if state != status.State {
			status.State = fastModeStatePartial
			break
		}
	}
	return status
}

func syncFastMode(ctx context.Context, u *gptload.Client, snap subscriptionSnapshot, cfg fastModeConfig) error {
	if len(snap.FastTargets) == 0 {
		return nil
	}
	var enable bool
	switch cfg.Mode {
	case fastModePolicyAlwaysOn:
		enable = true
	case fastModePolicyAlwaysOff:
		enable = false
	case fastModePolicyAuto:
		total := snap.FastTotals.TotalSafeUSD
		if total == nil || *total == cfg.ThresholdUSD {
			return nil
		}
		enable = *total > cfg.ThresholdUSD
	case fastModePolicyResetCredits:
		count := snap.FastTotals.TotalResetCredits
		if count == nil {
			return nil
		}
		enable = *count >= cfg.ResetCreditThreshold
	default:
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
			next, changed, err := applyGroupFastMode(overrides, target.Models, enable)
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
func (m *subscriptionManager) withFastSync(ctx context.Context, snapshotVersion *uint64, run func(fastModeConfig) error) error {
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
	err = m.withFastSync(ctx, nil, func(cfg fastModeConfig) error {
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

func (m *subscriptionManager) unknownFastMode(cfg fastModeConfig) *fastModeStatus {
	return &fastModeStatus{fastModeConfig: cfg, State: fastModeStateUnknown, Writable: m.enabled, Error: "Fast 模式状态暂时无法更新。"}
}

func (m *subscriptionManager) syncAndInspect(ctx context.Context, validated fastModeConfig) (*fastModeStatus, error) {
	var err error
	var snap subscriptionSnapshot
	source := "订阅额度"
	if validated.Mode == fastModePolicyAlwaysOn || validated.Mode == fastModePolicyAlwaysOff {
		source = "目标分组列表"
		var groups gptload.Groups
		groups, err = m.upstream.Groups(ctx)
		snap.FastTargets = fastModeTargets(groups.Items)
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

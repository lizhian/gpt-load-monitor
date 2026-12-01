package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
)

const (
	defaultFastModeThresholdUSD = 100.0
	fastModeThresholdUSD        = defaultFastModeThresholdUSD
	maxFastModeThresholdUSD     = 1e9
	fastModePolicyAuto          = "auto"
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
	Mode         string  `json:"mode"`
	ThresholdUSD float64 `json:"threshold_usd"`
}

func defaultFastModeConfig() fastModeConfig {
	return fastModeConfig{
		Mode:         fastModePolicyAuto,
		ThresholdUSD: defaultFastModeThresholdUSD,
	}
}

func validateFastModeConfig(cfg fastModeConfig) (fastModeConfig, error) {
	mode := strings.TrimSpace(cfg.Mode)
	switch mode {
	case fastModePolicyAuto, fastModePolicyAlwaysOn, fastModePolicyAlwaysOff:
	default:
		return fastModeConfig{}, errors.New("Fast 模式策略仅支持自动、始终开启或始终关闭。")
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
	return fastModeConfig{
		Mode:         mode,
		ThresholdUSD: normalized,
	}, nil
}

type fastModeStore struct {
	mu   sync.RWMutex
	path string
	cfg  fastModeConfig
}

func newFastModeStore(path string) (*fastModeStore, error) {
	store := &fastModeStore{
		path: strings.TrimSpace(path),
		cfg:  defaultFastModeConfig(),
	}
	if store.path == "" {
		return store, nil
	}
	raw, err := os.ReadFile(store.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return store, nil
		}
		return nil, fmt.Errorf("read fast mode config %q: %w", store.path, err)
	}
	var loaded struct {
		Mode         *string  `json:"mode"`
		ThresholdUSD *float64 `json:"threshold_usd"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&loaded); err != nil {
		return nil, fmt.Errorf("parse fast mode config %q: %w", store.path, err)
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("parse fast mode config %q: unexpected trailing content", store.path)
	}
	if loaded.Mode == nil || loaded.ThresholdUSD == nil {
		return nil, fmt.Errorf("invalid fast mode config %q: missing mode or threshold_usd", store.path)
	}
	validated, err := validateFastModeConfig(fastModeConfig{
		Mode:         *loaded.Mode,
		ThresholdUSD: *loaded.ThresholdUSD,
	})
	if err != nil {
		return nil, fmt.Errorf("invalid fast mode config %q: %w", store.path, err)
	}
	store.cfg = validated
	return store, nil
}

func (s *fastModeStore) Get() fastModeConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg
}

func (s *fastModeStore) Save(cfg fastModeConfig) error {
	validated, err := validateFastModeConfig(cfg)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.path != "" {
		if err := writeJSONAtomically(s.path, validated); err != nil {
			return err
		}
	}
	s.cfg = validated
	return nil
}

func writeJSONAtomically(path string, value any) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	encoded, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	encoded = append(encoded, '\n')
	tmp, err := os.CreateTemp(dir, ".fast-mode-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(encoded); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

type fastModeStatus struct {
	Mode         string   `json:"mode"`
	State        string   `json:"state"`
	TotalSafeUSD *float64 `json:"total_safe_usd,omitempty"`
	ThresholdUSD float64  `json:"threshold_usd"`
	Writable     bool     `json:"writable"`
	Error        string   `json:"error,omitempty"`
}

func isFastModeModel(name string) bool {
	parts := strings.FieldsFunc(strings.ToLower(strings.TrimSpace(name)), func(r rune) bool {
		return !(r >= 'a' && r <= 'z') && !(r >= '0' && r <= '9')
	})
	for _, part := range parts {
		switch part {
		case "luna", "terra", "sol":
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

func totalFastModeSafeQuota(snap subscriptionSnapshot) (float64, bool) {
	if len(snap.FastTargets) == 0 {
		return 0, false
	}
	targetGroups := make(map[int64]bool, len(snap.FastTargets))
	for _, t := range snap.FastTargets {
		targetGroups[t.GroupID] = true
	}
	seenAccounts := make(map[int]bool)
	var total float64
	for _, m := range snap.Memberships {
		if !targetGroups[m.GroupID] || seenAccounts[m.AccountIndex] {
			continue
		}
		seenAccounts[m.AccountIndex] = true
		safe, ok := snap.Data.Items[m.AccountIndex].Credential.Observation.remainingSafeQuota()
		if !ok {
			return 0, false
		}
		total += safe
	}
	if len(seenAccounts) == 0 {
		return 0, false
	}
	// Round to cents so floating-point addition (e.g. 50.10 + 49.90) matches the $100 boundary cleanly.
	return math.Round(total*100) / 100, true
}

type upstreamGroupSettings struct {
	Overrides map[string]json.RawMessage `json:"overrides"`
}

func (u upstream) fetchGroupOverrides(ctx context.Context, groupID int64) (map[string]json.RawMessage, error) {
	path := fmt.Sprintf("/api/groups/%d/settings", groupID)
	resp, err := fetchUpstream[upstreamGroupSettings](ctx, u, path)
	if err != nil {
		return nil, err
	}
	if resp.Overrides == nil {
		return map[string]json.RawMessage{}, nil
	}
	return resp.Overrides, nil
}

func (u upstream) updateGroupOverrides(ctx context.Context, groupID int64, overrides map[string]json.RawMessage) error {
	if overrides == nil {
		overrides = map[string]json.RawMessage{}
	}
	path := fmt.Sprintf("/api/groups/%d/settings", groupID)
	_, err := doUpstream[json.RawMessage](ctx, u, http.MethodPut, path, struct {
		Overrides map[string]json.RawMessage `json:"overrides"`
	}{Overrides: overrides})
	return err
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
	type compiledRule struct {
		match  parameterRuleMatch
		set    map[string]any
		remove []string
	}
	rules := make([]compiledRule, 0, len(rawRules))
	for _, rawRule := range rawRules {
		meta, err := parseParameterRuleMeta(rawRule)
		if err != nil {
			return "", err
		}
		set, remove, err := decodeRuleSetAndRemove(meta.fields)
		if err != nil {
			return "", err
		}
		rules = append(rules, compiledRule{
			match:  meta.match,
			set:    set,
			remove: remove,
		})
	}

	onCount := 0
	for _, m := range models {
		effective := ""
		for _, r := range rules {
			if r.match.Protocol != "" || !ruleMatchesModel(r.match.Model, m) {
				continue
			}
			// Within a rule, GPT-Load applies remove before set.
			if slices.Contains(r.remove, fastModeRemovePointer) {
				effective = ""
			}
			if val, ok := r.set[fastModeParamKey]; ok {
				if s, isStr := val.(string); isStr {
					effective = s
				} else {
					effective = ""
				}
			}
		}
		if effective == fastModeParamValue {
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
	metas := make([]parameterRuleMeta, len(rawRules))
	for i, rawRule := range rawRules {
		meta, err := parseParameterRuleMeta(rawRule)
		if err != nil {
			return nil, false, err
		}
		metas[i] = meta
	}

	changed := false
	if enable {
		for _, m := range models {
			foundIdx := -1
			for idx := len(rawRules) - 1; idx >= 0; idx-- {
				if metas[idx].match.Protocol == "" && metas[idx].match.Model == m {
					foundIdx = idx
					break
				}
			}
			if foundIdx < 0 {
				var newRule struct {
					Match struct {
						Model string `json:"model"`
					} `json:"match"`
					Set map[string]string `json:"set"`
				}
				newRule.Match.Model = m
				newRule.Set = map[string]string{fastModeParamKey: fastModeParamValue}
				encodedRule, err := json.Marshal(newRule)
				if err != nil {
					return nil, false, err
				}
				meta, err := parseParameterRuleMeta(encodedRule)
				if err != nil {
					return nil, false, err
				}
				rawRules = append(rawRules, encodedRule)
				metas = append(metas, meta)
				changed = true
				continue
			}

			fields := metas[foundIdx].fields
			set, remove, err := decodeRuleSetAndRemove(fields)
			if err != nil {
				return nil, false, err
			}
			setNeedsUpdate := set[fastModeParamKey] != fastModeParamValue
			removeNeedsUpdate := slices.Contains(remove, fastModeRemovePointer)
			if !setNeedsUpdate && !removeNeedsUpdate {
				continue
			}
			if setNeedsUpdate {
				if set == nil {
					set = make(map[string]any)
				}
				set[fastModeParamKey] = fastModeParamValue
				encodedSet, err := json.Marshal(set)
				if err != nil {
					return nil, false, err
				}
				fields["set"] = encodedSet
			}
			if removeNeedsUpdate {
				nextRemove := make([]string, 0, len(remove))
				for _, ptr := range remove {
					if ptr != fastModeRemovePointer {
						nextRemove = append(nextRemove, ptr)
					}
				}
				if len(nextRemove) == 0 {
					delete(fields, "remove")
				} else {
					encodedRemove, err := json.Marshal(nextRemove)
					if err != nil {
						return nil, false, err
					}
					fields["remove"] = encodedRemove
				}
			}
			encodedRule, err := json.Marshal(fields)
			if err != nil {
				return nil, false, err
			}
			rawRules[foundIdx] = encodedRule
			changed = true
		}
	} else {
		targetSet := make(map[string]bool, len(models))
		for _, m := range models {
			targetSet[m] = true
		}
		nextRules := make([]json.RawMessage, 0, len(rawRules))
		for i, rawRule := range rawRules {
			meta := metas[i]
			if meta.match.Protocol != "" || meta.match.Model == "" || (!targetSet[meta.match.Model] && !isFastModeModel(meta.match.Model)) {
				nextRules = append(nextRules, rawRule)
				continue
			}
			set, remove, err := decodeRuleSetAndRemove(meta.fields)
			if err != nil {
				return nil, false, err
			}
			if _, hasKey := set[fastModeParamKey]; !hasKey {
				nextRules = append(nextRules, rawRule)
				continue
			}
			delete(set, fastModeParamKey)
			changed = true
			if len(set) == 0 && len(remove) == 0 {
				continue
			}
			if len(set) == 0 {
				delete(meta.fields, "set")
			} else {
				encodedSet, err := json.Marshal(set)
				if err != nil {
					return nil, false, err
				}
				meta.fields["set"] = encodedSet
			}
			encodedRule, err := json.Marshal(meta.fields)
			if err != nil {
				return nil, false, err
			}
			nextRules = append(nextRules, encodedRule)
		}
		rawRules = nextRules
	}

	if !changed {
		return overrides, false, nil
	}

	nextOverrides := maps.Clone(overrides)
	if nextOverrides == nil {
		nextOverrides = make(map[string]json.RawMessage)
	}
	if len(rawRules) == 0 {
		delete(nextOverrides, "parameter_overrides")
	} else {
		encodedRules, err := json.Marshal(rawRules)
		if err != nil {
			return nil, false, err
		}
		nextOverrides["parameter_overrides"] = encodedRules
	}
	return nextOverrides, true, nil
}

func (u upstream) loadFastModeTargets(ctx context.Context) ([]fastModeTargetGroup, error) {
	groupsResp, err := fetchUpstream[upstreamModernGroups](ctx, u, "/api/modern/groups")
	if err != nil {
		return nil, err
	}
	var targets []fastModeTargetGroup
	for _, g := range groupsResp.Items {
		if g.ID <= 0 || !g.Enabled || !strings.EqualFold(strings.TrimSpace(g.ConnectionType), "subscription") {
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
	return targets, nil
}

func (u upstream) loadFastModeStatus(ctx context.Context, snap subscriptionSnapshot, cfg fastModeConfig, writable bool) *fastModeStatus {
	var totalSafeUSD *float64
	if total, ok := totalFastModeSafeQuota(snap); ok {
		totalSafeUSD = roundedUSD(total)
	}
	return u.loadFastModeStatusForTargets(ctx, snap.FastTargets, cfg, totalSafeUSD, writable)
}

func (u upstream) loadFastModeStatusForTargets(ctx context.Context, targets []fastModeTargetGroup, cfg fastModeConfig, totalSafeUSD *float64, writable bool) *fastModeStatus {
	if len(targets) == 0 {
		return nil
	}
	status := &fastModeStatus{
		Mode:         cfg.Mode,
		State:        fastModeStateUnknown,
		TotalSafeUSD: totalSafeUSD,
		ThresholdUSD: cfg.ThresholdUSD,
		Writable:     writable,
	}

	states := make([]string, len(targets))
	errs := make([]error, len(targets))
	var wg sync.WaitGroup
	for i, target := range targets {
		wg.Go(func() {
			overrides, err := u.fetchGroupOverrides(ctx, target.GroupID)
			if err != nil {
				errs[i] = err
				return
			}
			state, err := inspectGroupFastMode(overrides, target.Models)
			if err != nil {
				errs[i] = err
				return
			}
			states[i] = state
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

	allOn, allOff := true, true
	for _, state := range states {
		if state != fastModeStateOn {
			allOn = false
		}
		if state != fastModeStateOff {
			allOff = false
		}
	}
	switch {
	case allOn:
		status.State = fastModeStateOn
	case allOff:
		status.State = fastModeStateOff
	default:
		status.State = fastModeStatePartial
	}
	return status
}

func (u upstream) syncFastMode(ctx context.Context, snap subscriptionSnapshot, cfg fastModeConfig) error {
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
		total, ok := totalFastModeSafeQuota(snap)
		if !ok || total == cfg.ThresholdUSD {
			return nil
		}
		enable = total > cfg.ThresholdUSD
	default:
		return nil
	}
	return u.syncFastModeTargets(ctx, snap.FastTargets, enable)
}

func (u upstream) syncFastModeTargets(ctx context.Context, targets []fastModeTargetGroup, enable bool) error {
	if len(targets) == 0 {
		return nil
	}
	var failed atomic.Int64
	var wg sync.WaitGroup
	for _, target := range targets {
		wg.Go(func() {
			overrides, err := u.fetchGroupOverrides(ctx, target.GroupID)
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
			if err := u.updateGroupOverrides(ctx, target.GroupID, next); err != nil {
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

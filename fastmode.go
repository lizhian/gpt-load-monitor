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
		Mode                 *string  `json:"mode"`
		ThresholdUSD         *float64 `json:"threshold_usd"`
		ResetCreditThreshold int64    `json:"reset_credit_threshold"`
	}
	loaded.ResetCreditThreshold = store.cfg.ResetCreditThreshold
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
		Mode:                 *loaded.Mode,
		ThresholdUSD:         *loaded.ThresholdUSD,
		ResetCreditThreshold: loaded.ResetCreditThreshold,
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

type fastModeTotals struct {
	TotalSafeUSD      *float64 `json:"total_safe_usd,omitempty"`
	TotalResetCredits *int64   `json:"total_reset_credits,omitempty"`
}

type fastModeStatus struct {
	fastModeConfig
	fastModeTotals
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

func calculateFastModeTotals(snap subscriptionSnapshot) fastModeTotals {
	if len(snap.FastTargets) == 0 {
		return fastModeTotals{}
	}
	targetGroups := make(map[int64]bool, len(snap.FastTargets))
	for _, t := range snap.FastTargets {
		targetGroups[t.GroupID] = true
	}
	seenAccounts := make(map[int]bool)
	var totals fastModeTotals
	var total float64
	safeComplete := true
	for _, m := range snap.Memberships {
		if !targetGroups[m.GroupID] || seenAccounts[m.AccountIndex] {
			continue
		}
		seenAccounts[m.AccountIndex] = true
		obs := snap.Data.Items[m.AccountIndex].Credential.Observation
		safe, ok := obs.remainingSafeQuota()
		safeComplete = safeComplete && ok
		total += safe
		if obs == nil || obs.Snapshot == nil {
			continue
		}
		if count := obs.Snapshot.ResetCreditsAvailable; count != nil && *count >= 0 {
			if totals.TotalResetCredits == nil {
				totals.TotalResetCredits = new(int64)
			}
			*totals.TotalResetCredits += *count
		}
	}
	if safeComplete && len(seenAccounts) > 0 {
		totals.TotalSafeUSD = roundedUSD(total)
	}
	return totals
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
	return u.loadFastModeStatusForTargets(ctx, snap.FastTargets, cfg, calculateFastModeTotals(snap), writable)
}

func (u upstream) loadFastModeStatusForTargets(ctx context.Context, targets []fastModeTargetGroup, cfg fastModeConfig, totals fastModeTotals, writable bool) *fastModeStatus {
	if len(targets) == 0 {
		return nil
	}
	status := &fastModeStatus{
		fastModeConfig: cfg,
		State:          fastModeStateUnknown,
		fastModeTotals: totals,
		Writable:       writable,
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
		total := calculateFastModeTotals(snap).TotalSafeUSD
		if total == nil || *total == cfg.ThresholdUSD {
			return nil
		}
		enable = *total > cfg.ThresholdUSD
	case fastModePolicyResetCredits:
		count := calculateFastModeTotals(snap).TotalResetCredits
		if count == nil {
			return nil
		}
		enable = *count >= cfg.ResetCreditThreshold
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

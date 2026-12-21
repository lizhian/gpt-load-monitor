package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

type resetCreditPolicy struct {
	Mode                    string `json:"mode"`
	Percent                 int    `json:"percent"`
	Window                  string `json:"window"`
	Minutes                 int    `json:"minutes"`
	WeeklyResetGuardMinutes int    `json:"weekly_reset_guard_minutes"`
}

func defaultResetCreditPolicy() resetCreditPolicy {
	return resetCreditPolicy{Mode: "manual", Percent: 1, Window: "weekly", Minutes: 10, WeeklyResetGuardMinutes: 180}
}

func (p resetCreditPolicy) validate() error {
	switch p.Mode {
	case "manual", "quota", "expiry", "either":
	default:
		return errors.New("请选择有效的重置卡使用策略。")
	}
	if p.Percent < 0 || p.Percent > 99 {
		return errors.New("窗口剩余百分比须为 0 到 99 的整数。")
	}
	switch p.Window {
	case "weekly", "five_hour", "both":
	default:
		return errors.New("请选择周窗口、5 小时窗口或两者。")
	}
	if p.WeeklyResetGuardMinutes < 0 || p.WeeklyResetGuardMinutes > int(math.MaxInt64/time.Minute) {
		return errors.New("周额度重置前停用时间须为 0 到 153722867 分钟。")
	}
	if p.Minutes < 1 || p.Minutes > int(math.MaxInt64/time.Minute) {
		return errors.New("到期时间须为 1 到 153722867 分钟。")
	}
	return nil
}

type resetCreditPolicyStatus struct {
	resetCreditPolicy
	Writable  bool   `json:"writable"`
	LastRunAt int64  `json:"last_run_at_ms,omitempty"`
	Error     string `json:"error,omitempty"`
}

type resetCreditPolicyStore struct {
	mu     sync.RWMutex
	path   string
	shared *monitorStateStore
	status resetCreditPolicyStatus
}

type resetCreditPolicyInput struct {
	Mode                    string  `json:"mode"`
	Percent                 *int    `json:"percent"`
	Window                  *string `json:"window"`
	Minutes                 *int    `json:"minutes"`
	WeeklyResetGuardMinutes *int    `json:"weekly_reset_guard_minutes"`
}

func (p *resetCreditPolicy) apply(input resetCreditPolicyInput) {
	p.Mode = input.Mode
	if input.Percent != nil {
		p.Percent = *input.Percent
	}
	if input.Window != nil {
		p.Window = *input.Window
	}
	if input.Minutes != nil {
		p.Minutes = *input.Minutes
	}
	if input.WeeklyResetGuardMinutes != nil {
		p.WeeklyResetGuardMinutes = *input.WeeklyResetGuardMinutes
	}
}

func decodeResetCreditPolicy(r io.Reader) (resetCreditPolicyInput, error) {
	var input resetCreditPolicyInput
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&input); err != nil {
		return input, err
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return input, errors.New("unexpected trailing content")
	}
	return input, nil
}

func newResetCreditPolicyStore(path string) (*resetCreditPolicyStore, error) {
	return newResetCreditPolicyStoreWithState(path, nil)
}

func newResetCreditPolicyStoreWithState(path string, shared *monitorStateStore) (*resetCreditPolicyStore, error) {
	s := &resetCreditPolicyStore{path: strings.TrimSpace(path)}
	s.status.resetCreditPolicy = defaultResetCreditPolicy()
	if s.path == "" {
		if shared != nil {
			s.shared = shared
			if p, ok := shared.ResetCreditPolicy(); ok {
				s.status.resetCreditPolicy = p
			}
		}
		return s, nil
	}
	file, err := os.Open(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read reset credit policy %q: %w", s.path, err)
	}
	defer file.Close()
	input, err := decodeResetCreditPolicy(file)
	if err != nil {
		return nil, fmt.Errorf("parse reset credit policy %q: %w", s.path, err)
	}
	if input.Percent == nil || input.Window == nil || input.Minutes == nil {
		return nil, fmt.Errorf("incomplete reset credit policy %q", s.path)
	}
	p := defaultResetCreditPolicy()
	p.apply(input)
	if err := p.validate(); err != nil {
		return nil, fmt.Errorf("invalid reset credit policy %q: %w", s.path, err)
	}
	s.status.resetCreditPolicy = p
	return s, nil
}

func (s *resetCreditPolicyStore) Status(writable bool) resetCreditPolicyStatus {
	s.mu.RLock()
	defer s.mu.RUnlock()
	status := s.status
	status.Writable = writable
	return status
}

func (s *resetCreditPolicyStore) Get() resetCreditPolicy {
	return s.Status(false).resetCreditPolicy
}

var errResetCreditSave = errors.New("重置卡使用策略保存失败，请检查存储目录权限。")

func (s *resetCreditPolicyStore) Save(input resetCreditPolicyInput) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.status.resetCreditPolicy
	p.apply(input)
	if err := p.validate(); err != nil {
		return err
	}
	if s.path != "" {
		if err := writeJSONAtomically(s.path, p); err != nil {
			log.Printf("GPT-Load save reset credit policy: %v", err)
			return errResetCreditSave
		}
	} else if s.shared != nil {
		if err := s.shared.SaveResetCreditPolicy(p); err != nil {
			log.Printf("GPT-Load save reset credit policy: %v", err)
			return errResetCreditSave
		}
	}
	s.status.resetCreditPolicy = p
	if p.Mode == "manual" {
		s.status.Error = ""
	}
	return nil
}

func (a *app) updateResetCreditPolicy(w http.ResponseWriter, req *http.Request) {
	if !a.authenticated(req) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "请重新登录。"})
		return
	}
	if !a.autoWeightEnabled {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "当前已关闭自动管理（AUTO_WEIGHT_ENABLED=false），看板处于只读模式。"})
		return
	}
	input, err := decodeResetCreditPolicy(http.MaxBytesReader(w, req.Body, 4096))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "配置请求格式无效。"})
		return
	}
	runner := a.resetCredits
	if err := runner.Save(input); err != nil {
		code := http.StatusBadRequest
		if errors.Is(err, errResetCreditSave) {
			code = http.StatusInternalServerError
		}
		writeJSON(w, code, map[string]string{"error": err.Error()})
		return
	}
	var syncError string
	if input.Mode != "manual" {
		ctx, cancel := context.WithTimeout(req.Context(), 13*time.Second)
		defer cancel()
		if err := runner.RunOnce(ctx); err != nil {
			syncError = err.Error()
		}
	}
	writeJSON(w, http.StatusOK, struct {
		Policy    resetCreditPolicyStatus `json:"reset_credit_policy"`
		SyncError string                  `json:"sync_error,omitempty"`
	}{runner.store.Status(a.autoWeightEnabled), syncError})
}

func isResetCreditWeeklyWindow(w quotaWindow) bool {
	return w.Seconds == weekSeconds || (w.Seconds == 0 && w.LabelKey == "weekly")
}

func resetCreditTrigger(p resetCreditPolicy, obs *upstreamObservation, now time.Time) string {
	if obs == nil || obs.State != "fresh" || obs.LastErrorCode != "" || obs.Snapshot == nil ||
		obs.Snapshot.ResetCreditsAvailable == nil || *obs.Snapshot.ResetCreditsAvailable <= 0 {
		return ""
	}
	if p.Mode == "expiry" || p.Mode == "either" {
		var nearest int64
		for _, credit := range obs.Snapshot.ResetCredits {
			if at := credit.ExpiresAtMS; at != nil && *at > now.UnixMilli() && (nearest == 0 || *at < nearest) {
				nearest = *at
			}
		}
		if nearest != 0 && nearest <= now.Add(time.Duration(p.Minutes)*time.Minute).UnixMilli() {
			return fmt.Sprintf("expiry:%d", nearest)
		}
	}
	if p.Mode == "quota" || p.Mode == "either" {
		// Check the weekly reset before a five-hour window can trigger redemption.
		if p.WeeklyResetGuardMinutes > 0 {
			cutoff := now.Add(time.Duration(p.WeeklyResetGuardMinutes) * time.Minute).UnixMilli()
			for _, w := range obs.Snapshot.Windows {
				if w.Scope == "account" && w.Unit == "percent" && isResetCreditWeeklyWindow(w) &&
					w.ResetAt != nil && *w.ResetAt > now.UnixMilli() && *w.ResetAt <= cutoff {
					return ""
				}
			}
		}
		for _, w := range obs.Snapshot.Windows {
			if w.Scope != "account" || w.Remaining == nil || w.Unit != "percent" || *w.Remaining > float64(p.Percent) {
				continue
			}
			var period string
			switch {
			case isResetCreditWeeklyWindow(w):
				period = "weekly"
			case w.Seconds == 5*3600 || (w.Seconds == 0 && w.LabelKey == "session"):
				period = "five_hour"
			default:
				continue
			}
			if p.Window != "both" && p.Window != period {
				continue
			}
			var reset int64
			if w.ResetAt != nil {
				reset = *w.ResetAt
				if reset <= now.UnixMilli() {
					continue
				}
			}
			return fmt.Sprintf("quota:%s:%d", period, reset)
		}
	}
	return ""
}

func resetCreditIdempotencyKey(groupID, credentialID int64, trigger string, available int64, attempt int) string {
	b := sha256.Sum256([]byte(fmt.Sprintf("%d:%d:%s:%d:%d", groupID, credentialID, trigger, available, attempt)))
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func (u upstream) refreshCredentialObservation(ctx context.Context, groupID, credentialID int64) (upstreamObservation, error) {
	path := fmt.Sprintf("/api/groups/%d/credentials/%d/observation-refresh", groupID, credentialID)
	obs, err := doUpstream[*upstreamObservation](ctx, u, http.MethodPost, path, struct{}{})
	if err != nil {
		return upstreamObservation{}, err
	}
	if obs == nil {
		return upstreamObservation{}, errors.New("management API did not return observation data")
	}
	return *obs, nil
}

func (u upstream) consumeCredentialResetCredit(ctx context.Context, groupID, credentialID int64, key string) error {
	path := fmt.Sprintf("/api/groups/%d/credentials/%d/reset-credits/consume", groupID, credentialID)
	_, err := doUpstreamWithKey[json.RawMessage](ctx, u, http.MethodPost, path, struct{}{}, key)
	return err
}

type resetCreditFailure int

const (
	resetCreditUncertain resetCreditFailure = iota
	resetCreditRejected
	resetCreditUnauthorized
)

// A business code takes precedence over HTTP status: a rejection can be a
// 502, while a 409 can mean that the credential needs reauthorization.
func classifyResetCreditFailure(err error) resetCreditFailure {
	var apiErr *upstreamAPIError
	if !errors.As(err, &apiErr) {
		return resetCreditUncertain
	}
	for _, code := range []string{apiErr.errorCode, apiErr.code, apiErr.message} {
		switch strings.ToLower(strings.TrimSpace(code)) {
		case "reset_credit_rejected", "reset_credit_unavailable", "credential_reauthorization_required":
			return resetCreditRejected
		case "reset_credit_outcome_unknown", "reset_credit_preparation_failed":
			return resetCreditUncertain
		}
	}
	switch apiErr.status {
	case http.StatusTooManyRequests, http.StatusConflict:
		return resetCreditRejected
	case http.StatusUnauthorized, http.StatusForbidden:
		return resetCreditUnauthorized
	default:
		return resetCreditUncertain
	}
}

type resetCreditRetry struct {
	trigger             string
	available           int64
	attempt             int
	cooldownUntil       time.Time
	pendingKey          string
	pendingGroupID      int64
	pendingCredentialID int64
}

type resetCreditRunner struct {
	upstream   upstream
	store      *resetCreditPolicyStore
	now        func() time.Time
	runMu      sync.Mutex
	running    chan struct{}
	cancelScan context.CancelFunc
	retries    map[accountKey]resetCreditRetry
}

func newResetCreditRunner(u upstream, store *resetCreditPolicyStore, now func() time.Time) *resetCreditRunner {
	return &resetCreditRunner{upstream: u, store: store, now: now, retries: make(map[accountKey]resetCreditRetry)}
}

func (r *resetCreditRunner) Save(input resetCreditPolicyInput) error {
	r.runMu.Lock()
	defer r.runMu.Unlock()
	if err := r.store.Save(input); err != nil {
		return err
	}
	if r.cancelScan != nil {
		r.cancelScan()
	}
	return nil
}

func (r *resetCreditRunner) Start(ctx context.Context) {
	run := func() {
		runCtx, cancel := context.WithTimeout(ctx, weightAdjustTimeout)
		defer cancel()
		_ = r.RunOnce(runCtx)
	}
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		run()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (r *resetCreditRunner) RunOnce(ctx context.Context) error {
	// Waiting for a background scan also counts against the PUT deadline.
	r.runMu.Lock()
	for r.running != nil {
		done := r.running
		r.runMu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-done:
		}
		r.runMu.Lock()
	}
	r.running = make(chan struct{})
	ctx, cancel := context.WithCancel(ctx)
	r.cancelScan = cancel
	r.runMu.Unlock()
	defer func() {
		cancel()
		r.runMu.Lock()
		r.cancelScan = nil
		close(r.running)
		r.running = nil
		r.runMu.Unlock()
	}()

	p := r.store.Get()
	if p.Mode == "manual" {
		return nil
	}
	err := r.scan(ctx, p)
	r.store.mu.Lock()
	defer r.store.mu.Unlock()
	if r.store.status.resetCreditPolicy == p {
		r.store.status.LastRunAt = r.now().UnixMilli()
		r.store.status.Error = ""
		if err != nil {
			r.store.status.Error = err.Error()
		}
	}
	return err
}

func (u upstream) resetCreditAccounts(ctx context.Context) (map[accountKey][]activeCredentialMember, error) {
	groups, err := fetchUpstream[upstreamModernGroups](ctx, u, "/api/modern/groups")
	if err != nil {
		return nil, err
	}
	accounts := make(map[accountKey][]activeCredentialMember)
	for _, g := range groups.Items {
		channel := strings.ToLower(strings.TrimSpace(g.ChannelID))
		if !g.Enabled || g.ID <= 0 || !strings.EqualFold(strings.TrimSpace(g.ConnectionType), "subscription") ||
			(channel != "codex" && channel != "claude") {
			continue
		}
		creds, _, err := u.fetchGroupCredentialsAllPages(ctx, g.ID)
		if err != nil {
			return nil, err
		}
		for _, cred := range creds {
			if cred.ID <= 0 || !isCredentialActive(cred.ConfiguredStatus, cred.EffectiveStatus) ||
				!strings.EqualFold(strings.TrimSpace(cred.AuthState), "ready") {
				continue
			}
			key := subscriptionAccountKey(channel, cred)
			accounts[key] = append(accounts[key], activeCredentialMember{groupID: g.ID, cred: cred})
		}
	}
	return accounts, nil
}

func (r *resetCreditRunner) scan(ctx context.Context, p resetCreditPolicy) error {
	accounts, err := r.upstream.resetCreditAccounts(ctx)
	if err != nil {
		log.Printf("GPT-Load reset credit accounts: %v", err)
		return errors.New("订阅账号拉取失败，本轮未使用重置卡。")
	}
	failed := 0
	for key, members := range accounts {
		if r.store.Get() != p {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		// The upstream idempotency digest binds the operation to both IDs.
		slices.SortFunc(members, func(a, b activeCredentialMember) int {
			return cmp.Or(cmp.Compare(a.groupID, b.groupID), cmp.Compare(a.cred.ID, b.cred.ID))
		})
		if err := r.processAccount(ctx, p, key, members); err != nil {
			failed++
			log.Printf("GPT-Load reset credit group=%d credential=%d: %v", members[0].groupID, members[0].cred.ID, err)
		}
	}
	if failed > 0 {
		return fmt.Errorf("本轮 %d 个订阅账号刷新或使用重置卡失败，详见服务端日志。", failed)
	}
	return nil
}

func (r *resetCreditRunner) processAccount(ctx context.Context, p resetCreditPolicy, key accountKey, members []activeCredentialMember) error {
	rep := members[0]
	now := r.now()
	retry := r.retries[key]
	if now.Before(retry.cooldownUntil) {
		return nil
	}
	// Only the original operation can resolve an unknown outcome, even if
	// the latest observation no longer triggers a new redemption.
	if retry.pendingKey != "" {
		return r.consume(ctx, p, key, members, retry)
	}
	obs := rep.cred.Observation
	recent := obs != nil && obs.LastAttemptAt != nil && *obs.LastAttemptAt > now.Add(-10*time.Minute).UnixMilli()
	anyTriggered := false
	for _, member := range members {
		if resetCreditTrigger(p, member.cred.Observation, now) != "" {
			anyTriggered = true
			break
		}
	}
	if retry.trigger == "" && recent && !anyTriggered {
		return nil
	}
	fresh, err := r.upstream.refreshCredentialObservation(ctx, rep.groupID, rep.cred.ID)
	if err != nil {
		return fmt.Errorf("refresh: %w", err)
	}
	trigger := resetCreditTrigger(p, &fresh, r.now())
	if trigger == "" {
		delete(r.retries, key)
		return nil
	}
	available := *fresh.Snapshot.ResetCreditsAvailable
	if retry.trigger != trigger || retry.available != available {
		retry = resetCreditRetry{trigger: trigger, available: available}
	}
	return r.consume(ctx, p, key, members, retry)
}

func (r *resetCreditRunner) consume(ctx context.Context, p resetCreditPolicy, key accountKey, members []activeCredentialMember, retry resetCreditRetry) error {
	groupID, credentialID, idempotencyKey := retry.pendingGroupID, retry.pendingCredentialID, retry.pendingKey
	if idempotencyKey == "" {
		groupID, credentialID = members[0].groupID, members[0].cred.ID
		idempotencyKey = resetCreditIdempotencyKey(groupID, credentialID, retry.trigger, retry.available, retry.attempt)
	}
	if r.store.Get() != p {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := r.upstream.consumeCredentialResetCredit(ctx, groupID, credentialID, idempotencyKey); err != nil {
		// Waiting for a slot returns ctx.Err() directly. Client.Do wraps
		// in-flight cancellation, which still needs confirmation.
		if err == ctx.Err() {
			return err
		}
		switch classifyResetCreditFailure(err) {
		case resetCreditUncertain:
			retry.pendingGroupID, retry.pendingCredentialID, retry.pendingKey = groupID, credentialID, idempotencyKey
		case resetCreditRejected:
			retry.pendingGroupID, retry.pendingCredentialID, retry.pendingKey = 0, 0, ""
			retry.cooldownUntil = r.now().Add(time.Minute)
			retry.attempt++
		case resetCreditUnauthorized:
			retry.cooldownUntil = r.now().Add(time.Minute)
			err = fmt.Errorf("authorization required: %w", err)
		}
		r.retries[key] = retry
		return fmt.Errorf("consume: %w", err)
	}
	delete(r.retries, key)
	for _, sibling := range members {
		if sibling.groupID == groupID && sibling.cred.ID == credentialID {
			continue
		}
		if _, err := r.upstream.refreshCredentialObservation(ctx, sibling.groupID, sibling.cred.ID); err != nil {
			log.Printf("GPT-Load reset credit sibling refresh group=%d credential=%d: %v", sibling.groupID, sibling.cred.ID, err)
		}
	}
	return nil
}

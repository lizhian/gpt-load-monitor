package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"sync"
	"time"

	"gpt-load-monitor/internal/gptload"
	"gpt-load-monitor/internal/subscription"
)

type resetCreditPolicyStatus struct {
	subscription.CreditPolicy
	Writable  bool   `json:"writable"`
	LastRunAt int64  `json:"last_run_at_ms,omitempty"`
	Error     string `json:"error,omitempty"`
}

type resetCreditPolicyStore struct {
	mu      sync.RWMutex
	persist func(subscription.CreditPolicy) error
	policy  subscription.CreditPolicy
}

type resetCreditPolicyInput struct {
	Mode                    string  `json:"mode"`
	Percent                 *int    `json:"percent"`
	Window                  *string `json:"window"`
	Minutes                 *int    `json:"minutes"`
	WeeklyResetGuardMinutes *int    `json:"weekly_reset_guard_minutes"`
}

func (input resetCreditPolicyInput) apply(p subscription.CreditPolicy) (subscription.CreditPolicy, error) {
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
	return p, p.Validate()
}

func (input resetCreditPolicyInput) fromFile() (subscription.CreditPolicy, error) {
	if input.Percent == nil || input.Window == nil || input.Minutes == nil {
		return subscription.CreditPolicy{}, errors.New("incomplete reset credit policy")
	}
	return input.apply(subscription.DefaultCreditPolicy())
}

func (s *resetCreditPolicyStore) Get() subscription.CreditPolicy {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.policy
}

var errResetCreditSave = errors.New("重置卡使用策略保存失败，请检查存储目录权限。")

func (s *resetCreditPolicyStore) Save(input resetCreditPolicyInput) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, err := input.apply(s.policy)
	if err != nil {
		return err
	}
	if err := s.persist(p); err != nil {
		log.Printf("GPT-Load save reset credit policy: %v", err)
		return errResetCreditSave
	}
	s.policy = p
	return nil
}

type resetCreditRetry struct {
	trigger       string
	available     int64
	attempt       int
	cooldownUntil time.Time
	pending       *creditOperation
}

// A pending consume must keep all three fields together even when the
// account's representative credential changes between scans.
type creditOperation struct {
	groupID, credentialID int64
	key                   string
}

type creditMember struct {
	groupID int64
	cred    subscription.Credential
}

type resetCreditRunner struct {
	upstream *gptload.Client
	store    *resetCreditPolicyStore
	now      func() time.Time
	slot     chan struct{}
	retries  map[subscription.AccountKey]resetCreditRetry

	mu         sync.Mutex
	cancelScan context.CancelFunc
	lastRunAt  int64
	lastError  string
	writable   bool
}

func newResetCreditRunner(u *gptload.Client, store *resetCreditPolicyStore, writable bool, now func() time.Time) *resetCreditRunner {
	return &resetCreditRunner{
		upstream: u, store: store, now: now, writable: writable,
		slot: make(chan struct{}, 1), retries: make(map[subscription.AccountKey]resetCreditRetry),
	}
}

func (r *resetCreditRunner) Save(input resetCreditPolicyInput) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.store.Save(input); err != nil {
		return err
	}
	if r.cancelScan != nil {
		r.cancelScan()
		r.cancelScan = nil
	}
	if input.Mode == "manual" {
		r.lastError = ""
	}
	return nil
}

func (r *resetCreditRunner) Start(ctx context.Context) {
	run := func() {
		runCtx, cancel := context.WithTimeout(ctx, backgroundTimeout)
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

func (r *resetCreditRunner) Status() resetCreditPolicyStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	return resetCreditPolicyStatus{CreditPolicy: r.store.Get(), Writable: r.writable, LastRunAt: r.lastRunAt, Error: r.lastError}
}

func (r *resetCreditRunner) RunOnce(ctx context.Context) error {
	// Each scan exclusively owns the retry map. Waiting is part of the
	// caller's deadline; a policy save never needs to acquire this slot.
	select {
	case r.slot <- struct{}{}:
		defer func() { <-r.slot }()
	case <-ctx.Done():
		return ctx.Err()
	}
	r.mu.Lock()
	p := r.store.Get()
	if p.Mode == "manual" {
		r.mu.Unlock()
		return nil
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	r.cancelScan = cancel
	r.mu.Unlock()

	err := r.scan(ctx, p)
	r.mu.Lock()
	defer r.mu.Unlock()
	// Even an identical re-save invalidates this scan. Only its owner can
	// publish a status while the slot is held.
	if r.cancelScan != nil {
		r.cancelScan = nil
		r.lastRunAt = r.now().UnixMilli()
		r.lastError = ""
		if err != nil {
			r.lastError = err.Error()
		}
	}
	return err
}

func (r *resetCreditRunner) accounts(ctx context.Context) (map[subscription.AccountKey][]creditMember, error) {
	groups, err := r.upstream.Groups(ctx)
	if err != nil {
		return nil, err
	}
	accounts := make(map[subscription.AccountKey][]creditMember)
	for _, g := range groups.Items {
		if !g.CanUseResetCredits() {
			continue
		}
		creds, _, err := r.upstream.GroupCredentials(ctx, g.ID)
		if err != nil {
			return nil, err
		}
		for _, cred := range creds {
			if !cred.Ready() {
				continue
			}
			key := g.AccountKey(cred)
			accounts[key] = append(accounts[key], creditMember{groupID: g.ID, cred: cred})
		}
	}
	return accounts, nil
}

func (r *resetCreditRunner) scan(ctx context.Context, p subscription.CreditPolicy) error {
	accounts, err := r.accounts(ctx)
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
		slices.SortFunc(members, func(a, b creditMember) int {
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

func (r *resetCreditRunner) processAccount(ctx context.Context, p subscription.CreditPolicy, key subscription.AccountKey, members []creditMember) error {
	rep := members[0]
	now := r.now()
	retry := r.retries[key]
	if now.Before(retry.cooldownUntil) {
		return nil
	}
	// Only the original operation can resolve an unknown outcome, even if
	// the latest observation no longer triggers a new redemption.
	if retry.pending != nil {
		return r.consume(ctx, p, key, members, retry)
	}
	obs := rep.cred.Observation
	recent := obs != nil && obs.LastAttemptAt != nil && *obs.LastAttemptAt > now.Add(-10*time.Minute).UnixMilli()
	anyTriggered := false
	for _, member := range members {
		if p.Trigger(member.cred.Observation, now) != "" {
			anyTriggered = true
			break
		}
	}
	if retry.trigger == "" && recent && !anyTriggered {
		return nil
	}
	fresh, err := r.upstream.RefreshObservation(ctx, rep.groupID, rep.cred.ID)
	if err != nil {
		return fmt.Errorf("refresh: %w", err)
	}
	trigger := p.Trigger(&fresh, r.now())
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

func (r *resetCreditRunner) consume(ctx context.Context, p subscription.CreditPolicy, key subscription.AccountKey, members []creditMember, retry resetCreditRetry) error {
	op := retry.pending
	if op == nil {
		groupID, id := members[0].groupID, members[0].cred.ID
		op = &creditOperation{groupID: groupID, credentialID: id, key: gptload.CreditKey(groupID, id, retry.trigger, retry.available, retry.attempt)}
	}
	if r.store.Get() != p {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := r.upstream.ConsumeResetCredit(ctx, op.groupID, op.credentialID, op.key); err != nil {
		switch gptload.ClassifyCreditFailure(err) {
		case gptload.CreditNotSent:
			return err
		case gptload.CreditUncertain:
			retry.pending = op
		case gptload.CreditRejected:
			retry.pending = nil
			retry.cooldownUntil = r.now().Add(time.Minute)
			retry.attempt++
		case gptload.CreditUnauthorized:
			retry.cooldownUntil = r.now().Add(time.Minute)
			err = fmt.Errorf("authorization required: %w", err)
		}
		r.retries[key] = retry
		return fmt.Errorf("consume: %w", err)
	}
	delete(r.retries, key)
	for _, sibling := range members {
		if sibling.groupID == op.groupID && sibling.cred.ID == op.credentialID {
			continue
		}
		if _, err := r.upstream.RefreshObservation(ctx, sibling.groupID, sibling.cred.ID); err != nil {
			log.Printf("GPT-Load reset credit sibling refresh group=%d credential=%d: %v", sibling.groupID, sibling.cred.ID, err)
		}
	}
	return nil
}

type resetCreditResponse struct {
	Policy    resetCreditPolicyStatus `json:"reset_credit_policy"`
	SyncError string                  `json:"sync_error,omitempty"`
}

func (r *resetCreditRunner) Update(ctx context.Context, input resetCreditPolicyInput) (resetCreditResponse, error) {
	if err := r.Save(input); err != nil {
		return resetCreditResponse{}, err
	}
	var syncError string
	if input.Mode != "manual" {
		ctx, cancel := context.WithTimeout(ctx, dashboardTimeout)
		defer cancel()
		if err := r.RunOnce(ctx); err != nil {
			syncError = err.Error()
		}
	}
	return resetCreditResponse{r.Status(), syncError}, nil
}

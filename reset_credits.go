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

type resetCreditPolicyInput struct {
	Mode                    *string `json:"mode"`
	Percent                 *int    `json:"percent,omitempty"`
	Window                  *string `json:"window,omitempty"`
	Minutes                 *int    `json:"minutes,omitempty"`
	WeeklyResetGuardMinutes *int    `json:"weekly_reset_guard_minutes,omitempty"`
}

func (input resetCreditPolicyInput) apply(p subscription.CreditPolicy) (subscription.CreditPolicy, error) {
	p.Mode = ""
	if input.Mode != nil {
		p.Mode = *input.Mode
	}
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

type resetCreditRetry struct {
	account       subscription.AccountKey
	trigger       string
	available     int64
	attempt       int
	cooldownUntil time.Time
	pendingKey    string
}

// The management API binds an attempt to both IDs. A newly learned
// email or a different account representative cannot change its identity.
type creditTarget struct {
	groupID, credentialID int64
}

type creditMember struct {
	groupID int64
	cred    subscription.Credential
}

func (m creditMember) target() creditTarget {
	return creditTarget{m.groupID, m.cred.ID}
}

type resetCreditRunner struct {
	upstream *gptload.Client
	store    *policyStore[subscription.CreditPolicy]
	now      func() time.Time
	slot     chan struct{}
	retries  map[creditTarget]resetCreditRetry

	mu         sync.Mutex
	cancelScan context.CancelFunc
	lastRunAt  int64
	lastError  string
	writable   bool
}

func newResetCreditRunner(u *gptload.Client, store *policyStore[subscription.CreditPolicy], writable bool, now func() time.Time) *resetCreditRunner {
	return &resetCreditRunner{
		upstream: u, store: store, now: now, writable: writable,
		slot:    make(chan struct{}, 1),
		retries: make(map[creditTarget]resetCreditRetry),
	}
}

// Each successful commit invalidates both active and waiting scans,
// even if a later save has exactly the same values.
func (r *resetCreditRunner) save(input resetCreditPolicyInput) (policyVersion[subscription.CreditPolicy], error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	saved, err := r.store.Apply(input)
	if err != nil {
		return saved, err
	}
	if r.cancelScan != nil {
		r.cancelScan()
		r.cancelScan = nil
	}
	// A new commit has no report until its own scan finishes.
	r.lastRunAt = 0
	r.lastError = ""
	return saved, nil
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
	return resetCreditPolicyStatus{CreditPolicy: r.store.Snapshot().Value, Writable: r.writable, LastRunAt: r.lastRunAt, Error: r.lastError}
}

func (r *resetCreditRunner) RunOnce(ctx context.Context) error {
	return r.run(ctx, r.store.Snapshot())
}

func (r *resetCreditRunner) run(ctx context.Context, p policyVersion[subscription.CreditPolicy]) error {
	if p.Value.Mode == subscription.CreditManual {
		return nil
	}
	// Each scan exclusively owns the retry map. Waiting is part of the
	// caller's deadline; a policy save never needs to acquire this slot.
	select {
	case r.slot <- struct{}{}:
		defer func() { <-r.slot }()
	case <-p.changed:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
	r.mu.Lock()
	// A save and a free slot can become ready at the same time.
	if p.superseded() {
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
	if p.superseded() {
		return nil
	}
	r.cancelScan = nil
	r.lastRunAt = r.now().UnixMilli()
	r.lastError = ""
	if err != nil {
		r.lastError = err.Error()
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

func (r *resetCreditRunner) scan(ctx context.Context, p policyVersion[subscription.CreditPolicy]) error {
	accounts, err := r.accounts(ctx)
	if err != nil {
		log.Printf("GPT-Load reset credit accounts: %v", err)
		return errors.New("订阅账号拉取失败，本轮未使用重置卡。")
	}
	// Reserve the last known account before any attempt is confirmed. Its
	// other credentials must not start a new redemption if the target has
	// moved or is no longer ready. Pending attempts can still be settled.
	reserved := make(map[subscription.AccountKey]bool, len(r.retries))
	now := r.now()
	for _, retry := range r.retries {
		if retry.pendingKey != "" || now.Before(retry.cooldownUntil) {
			reserved[retry.account] = true
		}
	}
	failed := 0
	for key, members := range accounts {
		if p.superseded() {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if reserved[key] && !slices.ContainsFunc(members, func(m creditMember) bool {
			return r.retries[m.target()].pendingKey != ""
		}) {
			continue
		}
		slices.SortFunc(members, func(a, b creditMember) int {
			return cmp.Or(cmp.Compare(a.groupID, b.groupID), cmp.Compare(a.cred.ID, b.cred.ID))
		})
		if err := r.processAccount(ctx, p, key, members); err != nil {
			failed++
			log.Printf("GPT-Load reset credit %v", err)
		}
	}
	if failed > 0 {
		return fmt.Errorf("本轮 %d 个订阅账号刷新或使用重置卡失败，详见服务端日志。", failed)
	}
	return nil
}

func (r *resetCreditRunner) processAccount(ctx context.Context, p policyVersion[subscription.CreditPolicy], key subscription.AccountKey, members []creditMember) error {
	rep := members[0]
	now := r.now()
	// Members are sorted. Settle at most one pending target in a scan,
	// even if several previously separate accounts have been merged.
	target := rep.target()
	for _, member := range members {
		previous, ok := r.retries[member.target()]
		if !ok {
			continue
		}
		if now.Before(previous.cooldownUntil) {
			return nil
		}
		if previous.pendingKey != "" && r.retries[target].pendingKey == "" {
			target = member.target()
		}
	}
	retry := r.retries[target]
	if retry.pendingKey != "" {
		return r.consume(ctx, p, key, members, target, retry)
	}
	obs := rep.cred.Observation
	recent := obs != nil && obs.LastAttemptAt != nil && *obs.LastAttemptAt > now.Add(-10*time.Minute).UnixMilli()
	anyTriggered := false
	for _, member := range members {
		if p.Value.Trigger(member.cred.Observation, now) != "" {
			anyTriggered = true
			break
		}
	}
	if retry.trigger == "" && recent && !anyTriggered {
		return nil
	}
	fresh, err := r.upstream.RefreshObservation(ctx, rep.groupID, rep.cred.ID)
	if err != nil {
		return fmt.Errorf("refresh group=%d credential=%d: %w", rep.groupID, rep.cred.ID, err)
	}
	trigger := p.Value.Trigger(&fresh, r.now())
	if trigger == "" {
		delete(r.retries, target)
		return nil
	}
	available := *fresh.Snapshot.ResetCreditsAvailable
	if retry.trigger != trigger || retry.available != available {
		retry = resetCreditRetry{trigger: trigger, available: available}
	}
	return r.consume(ctx, p, key, members, target, retry)
}

func (r *resetCreditRunner) consume(ctx context.Context, p policyVersion[subscription.CreditPolicy], key subscription.AccountKey, members []creditMember, target creditTarget, retry resetCreditRetry) error {
	idempotencyKey := retry.pendingKey
	if idempotencyKey == "" {
		idempotencyKey = gptload.CreditKey(target.groupID, target.credentialID, retry.trigger, retry.available, retry.attempt)
	}
	if p.superseded() {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := r.upstream.ConsumeResetCredit(ctx, target.groupID, target.credentialID, idempotencyKey); err != nil {
		switch gptload.ClassifyCreditFailure(err) {
		case gptload.CreditNotSent:
			return err
		case gptload.CreditUncertain:
			retry.pendingKey = idempotencyKey
		case gptload.CreditRejected:
			retry.pendingKey = ""
			retry.cooldownUntil = r.now().Add(time.Minute)
			retry.attempt++
		case gptload.CreditUnauthorized:
			retry.cooldownUntil = r.now().Add(time.Minute)
			err = fmt.Errorf("authorization required: %w", err)
		}
		retry.account = key
		r.retries[target] = retry
		return fmt.Errorf("consume group=%d credential=%d: %w", target.groupID, target.credentialID, err)
	}
	delete(r.retries, target)
	for _, sibling := range members {
		if sibling.target() == target {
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
	saved, err := r.save(input)
	if err != nil {
		return resetCreditResponse{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, dashboardTimeout)
	defer cancel()
	var syncError string
	if err := r.run(ctx, saved); err != nil {
		syncError = err.Error()
	}
	return resetCreditResponse{r.Status(), syncError}, nil
}

package main

import (
	"context"
	"fmt"
	"log"
	"sync"
	"time"

	"gpt-load-monitor/internal/gptload"
)

const (
	modelDetectAccessKeyName     = "模型检测"
	modelDetectDisableAttempts   = 3
	modelDetectDefaultRetryDelay = 250 * time.Millisecond
)

// The startup check and a live probe must not change the same key at once.
// Status remains readable during a probe or a slow cleanup.
type detectionKey struct {
	upstream          *gptload.Client
	store             *modelDetectStore
	disableRetryDelay time.Duration
	lifecycle         chan struct{}
	mu                sync.Mutex
	state, problem    string
}

func newDetectionKey(up *gptload.Client, store *modelDetectStore) *detectionKey {
	// Only the upstream check can establish whether a managed key exists
	// and is disabled. In read-only mode that check is never performed.
	return &detectionKey{
		upstream: up, store: store, state: "unknown",
		disableRetryDelay: modelDetectDefaultRetryDelay,
		lifecycle:         make(chan struct{}, 1),
	}
}

func (k *detectionKey) status() (string, string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.state, k.problem
}

func (k *detectionKey) report(state, problem string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.state, k.problem = state, problem
}

func findManagedAccessKey(keys []gptload.AccessKey, storedID int64) (gptload.AccessKey, bool) {
	if storedID > 0 {
		for _, k := range keys {
			if k.ID == storedID && k.Name == modelDetectAccessKeyName {
				return k, true
			}
		}
	}
	for _, k := range keys {
		if k.ID > 0 && k.Name == modelDetectAccessKeyName {
			return k, true
		}
	}
	return gptload.AccessKey{}, false
}

func (k *detectionKey) remember(id int64) {
	if err := k.store.SetAccessKeyID(id); err != nil {
		log.Printf("GPT-Load model detect save access key id: %v", err)
	}
}

func (k *detectionKey) lookup(ctx context.Context) (gptload.AccessKey, bool, error) {
	keys, err := k.upstream.AccessKeys(ctx)
	if err != nil {
		return gptload.AccessKey{}, false, err
	}
	found, ok := findManagedAccessKey(keys, k.store.AccessKeyID())
	if ok {
		k.remember(found.ID)
	}
	return found, ok, nil
}

func (k *detectionKey) ensureDisabled(ctx context.Context) {
	select {
	case k.lifecycle <- struct{}{}:
		defer func() { <-k.lifecycle }()
	case <-ctx.Done():
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	found, ok, err := k.lookup(ctx)
	switch {
	case err != nil:
		log.Printf("GPT-Load model detect startup key check: %v", err)
		k.report("unknown", fmt.Sprintf("启动检查检测专用 AccessKey 失败：%v", err))
	case !ok:
		k.remember(0)
		k.report("uncreated", "")
	case found.Status == "active":
		k.disable(found.ID)
	case found.Status == "disabled":
		k.report("disabled", "")
	default:
		const problem = "无法确认检测专用 AccessKey 的状态，请在 GPT-Load 核查是否已停用。"
		log.Printf("GPT-Load model detect startup key check: %s", problem)
		k.report("unknown", problem)
	}
}

// withKey is the only operation that exposes the plaintext, and only to
// the probe. Cleanup runs even when the activation response is lost.
func (k *detectionKey) withKey(ctx context.Context, modelID string, probe func(string)) error {
	select {
	case k.lifecycle <- struct{}{}:
		defer func() { <-k.lifecycle }()
	case <-ctx.Done():
		return ctx.Err()
	}
	found, ok, err := k.lookup(ctx)
	if err != nil {
		return fmt.Errorf("查询 AccessKey 列表失败：%w", err)
	}
	id := found.ID
	if !ok {
		id, err = k.upstream.CreateDisabledKey(ctx, modelDetectAccessKeyName, modelID)
		if err != nil {
			return fmt.Errorf("创建检测专用 AccessKey 失败：%w", err)
		}
		k.remember(id)
		k.report("disabled", "")
	}
	defer k.disable(id)
	if err := k.upstream.EnableKeyForModel(ctx, id, modelID); err != nil {
		return fmt.Errorf("启用检测专用 AccessKey 失败：%w", err)
	}
	k.report("active", "")
	plaintext, err := k.upstream.RevealKey(ctx, id)
	if err != nil {
		return fmt.Errorf("读取检测专用 AccessKey 失败：%w", err)
	}
	probe(plaintext)
	return nil
}

// Cleanup has its own deadline. A canceled probe must not cancel the
// attempt to disable its AccessKey.
func (k *detectionKey) disable(id int64) {
	var lastErr error
	for attempt := 1; attempt <= modelDetectDisableAttempts; attempt++ {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		err := k.upstream.DisableKey(ctx, id)
		cancel()
		if err == nil {
			k.report("disabled", "")
			return
		}
		lastErr = err
		if attempt < modelDetectDisableAttempts && k.disableRetryDelay > 0 {
			time.Sleep(k.disableRetryDelay)
		}
	}
	msg := fmt.Sprintf("检测专用 AccessKey 停用失败（已重试 %d 次）：%v，请在 GPT-Load 手动停用 %s。", modelDetectDisableAttempts, lastErr, modelDetectAccessKeyName)
	log.Printf("GPT-Load model detect: %s", msg)
	k.report("active", msg)
}

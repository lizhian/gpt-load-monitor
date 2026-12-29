package main

import (
	"log"
	"sync"
)

// Only the policy name is safe to return to a viewer. The underlying
// filesystem error (which can include a path) stays in the server log.
type policySaveError string

const (
	errFastModeSave    policySaveError = "Fast 模式配置"
	errResetCreditSave policySaveError = "重置卡使用策略"
	errModelDetectSave policySaveError = "模型检测配置"
)

func (e policySaveError) Error() string {
	return string(e) + "保存失败，请检查存储目录权限。"
}

// A value and its validity belong to the same commit. A subsequent
// successful save closes changed, even when the value is identical.
type policyVersion[T any] struct {
	Value   T
	changed <-chan struct{}
}

func (p policyVersion[T]) superseded() bool {
	select {
	case <-p.changed:
		return true
	default:
		return false
	}
}

// policyStore is for value-only policies. Detection also stores immutable
// history and a managed key ID and commits those together in modelDetectStore.
type policyStore[T any] struct {
	mu      sync.RWMutex
	value   T
	changed chan struct{}
	persist func(T) error
	failure policySaveError
}

func newPolicyStore[T any](value T, persist func(T) error, failure policySaveError) *policyStore[T] {
	return &policyStore[T]{value: value, changed: make(chan struct{}), persist: persist, failure: failure}
}

func (s *policyStore[T]) Snapshot() policyVersion[T] {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return policyVersion[T]{s.value, s.changed}
}

// The patch merges with the latest committed value under the same lock
// that protects persistence. No upstream work runs under this lock.
func (s *policyStore[T]) Apply(patch interface{ apply(T) (T, error) }) (policyVersion[T], error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var zero policyVersion[T]
	next, err := patch.apply(s.value)
	if err != nil {
		return zero, err
	}
	if err := s.persist(next); err != nil {
		log.Printf("GPT-Load save %s: %v", string(s.failure), err)
		return zero, s.failure
	}
	close(s.changed)
	s.changed = make(chan struct{})
	s.value = next
	return policyVersion[T]{s.value, s.changed}, nil
}

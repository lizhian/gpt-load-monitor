package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
)

type monitorState struct {
	FastMode          *fastModeConfig       `json:"fast_mode,omitempty"`
	ResetCreditPolicy *resetCreditPolicy    `json:"reset_credit_policy,omitempty"`
	ModelDetect       *modelDetectPersisted `json:"model_detect,omitempty"`
}

type monitorStateStore struct {
	mu    sync.Mutex
	path  string
	state monitorState
}

func cloneModelDetectPersisted(data modelDetectPersisted) modelDetectPersisted {
	return modelDetectPersisted{
		Config:      data.Config,
		AccessKeyID: data.AccessKeyID,
		History:     cloneModelDetectHistory(data.History),
	}
}

func newMonitorStateStore(path string) (*monitorStateStore, error) {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return nil, nil
	}
	s := &monitorStateStore{path: trimmed}
	file, err := os.Open(trimmed)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read config file %q: %w", trimmed, err)
	}
	defer file.Close()

	var loaded struct {
		FastMode *struct {
			Mode                 *string  `json:"mode"`
			ThresholdUSD         *float64 `json:"threshold_usd"`
			ResetCreditThreshold *int64   `json:"reset_credit_threshold"`
		} `json:"fast_mode"`
		ResetCreditPolicy *resetCreditPolicyInput `json:"reset_credit_policy"`
		ModelDetect       *struct {
			Config      *modelDetectConfig  `json:"config"`
			AccessKeyID int64               `json:"access_key_id"`
			History     []modelDetectRecord `json:"history"`
		} `json:"model_detect"`
	}
	dec := json.NewDecoder(file)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&loaded); err != nil {
		return nil, fmt.Errorf("parse config file %q: %w", trimmed, err)
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("parse config file %q: unexpected trailing content", trimmed)
	}

	if loaded.FastMode != nil {
		if loaded.FastMode.Mode == nil || loaded.FastMode.ThresholdUSD == nil {
			return nil, fmt.Errorf("invalid config file %q: fast_mode missing mode or threshold_usd", trimmed)
		}
		creditThreshold := defaultFastModeConfig().ResetCreditThreshold
		if loaded.FastMode.ResetCreditThreshold != nil {
			creditThreshold = *loaded.FastMode.ResetCreditThreshold
		}
		validated, err := validateFastModeConfig(fastModeConfig{
			Mode:                 *loaded.FastMode.Mode,
			ThresholdUSD:         *loaded.FastMode.ThresholdUSD,
			ResetCreditThreshold: creditThreshold,
		})
		if err != nil {
			return nil, fmt.Errorf("invalid config file %q: fast_mode: %w", trimmed, err)
		}
		s.state.FastMode = &validated
	}

	if loaded.ResetCreditPolicy != nil {
		if loaded.ResetCreditPolicy.Percent == nil || loaded.ResetCreditPolicy.Window == nil || loaded.ResetCreditPolicy.Minutes == nil {
			return nil, fmt.Errorf("invalid config file %q: incomplete reset_credit_policy", trimmed)
		}
		p := defaultResetCreditPolicy()
		p.apply(*loaded.ResetCreditPolicy)
		if err := p.validate(); err != nil {
			return nil, fmt.Errorf("invalid config file %q: reset_credit_policy: %w", trimmed, err)
		}
		s.state.ResetCreditPolicy = &p
	}

	if loaded.ModelDetect != nil {
		if loaded.ModelDetect.Config == nil {
			return nil, fmt.Errorf("invalid config file %q: model_detect missing config", trimmed)
		}
		validated, err := validateModelDetectConfig(*loaded.ModelDetect.Config)
		if err != nil {
			return nil, fmt.Errorf("invalid config file %q: model_detect: %w", trimmed, err)
		}
		if loaded.ModelDetect.AccessKeyID < 0 {
			return nil, fmt.Errorf("invalid config file %q: model_detect negative access_key_id", trimmed)
		}
		history := loaded.ModelDetect.History
		if len(history) > maxModelDetectHistory {
			history = history[:maxModelDetectHistory]
		}
		md := modelDetectPersisted{
			Config:      validated,
			AccessKeyID: loaded.ModelDetect.AccessKeyID,
			History:     cloneModelDetectHistory(history),
		}
		s.state.ModelDetect = &md
	}

	return s, nil
}

func (s *monitorStateStore) FastMode() (fastModeConfig, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.FastMode == nil {
		return fastModeConfig{}, false
	}
	return *s.state.FastMode, true
}

func (s *monitorStateStore) ResetCreditPolicy() (resetCreditPolicy, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.ResetCreditPolicy == nil {
		return resetCreditPolicy{}, false
	}
	return *s.state.ResetCreditPolicy, true
}

func (s *monitorStateStore) ModelDetect() (modelDetectPersisted, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.ModelDetect == nil {
		return modelDetectPersisted{}, false
	}
	return cloneModelDetectPersisted(*s.state.ModelDetect), true
}

func (s *monitorStateStore) SaveFastMode(cfg fastModeConfig) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.state
	copied := cfg
	next.FastMode = &copied
	if err := writeJSONAtomically(s.path, next); err != nil {
		return err
	}
	s.state = next
	return nil
}

func (s *monitorStateStore) SaveResetCreditPolicy(p resetCreditPolicy) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.state
	copied := p
	next.ResetCreditPolicy = &copied
	if err := writeJSONAtomically(s.path, next); err != nil {
		return err
	}
	s.state = next
	return nil
}

func (s *monitorStateStore) SaveModelDetect(data modelDetectPersisted) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.state
	copied := cloneModelDetectPersisted(data)
	next.ModelDetect = &copied
	if err := writeJSONAtomically(s.path, next); err != nil {
		return err
	}
	s.state = next
	return nil
}

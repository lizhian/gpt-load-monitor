package main

import (
	"errors"
	"log"
	"slices"
	"sync"

	"gpt-load-monitor/internal/detection"
)

type modelDetectPersisted struct {
	Config      detection.Config  `json:"config"`
	AccessKeyID int64             `json:"access_key_id,omitempty"`
	History     detection.History `json:"history,omitempty"`
}

type modelDetectConfigInput struct {
	Enabled         *bool   `json:"enabled,omitempty"`
	ModelID         *string `json:"model_id,omitempty"`
	IntervalMinutes *int    `json:"interval_minutes,omitempty"`
	Protocol        *string `json:"protocol,omitempty"`
}

func (input modelDetectConfigInput) apply(next detection.Config) (detection.Config, error) {
	if input.Enabled != nil {
		next.Enabled = *input.Enabled
	}
	if input.ModelID != nil {
		next.ModelID = *input.ModelID
	}
	if input.IntervalMinutes != nil {
		next.IntervalMinutes = *input.IntervalMinutes
	}
	if input.Protocol != nil {
		next.Protocol = *input.Protocol
	}
	return detection.Validate(next)
}

type modelDetectFileInput struct {
	Config      *detection.Config `json:"config"`
	AccessKeyID int64             `json:"access_key_id"`
	History     detection.History `json:"history"`
}

func (input modelDetectFileInput) fromFile() (modelDetectPersisted, error) {
	if input.Config == nil {
		return modelDetectPersisted{}, errors.New("missing config")
	}
	cfg, err := detection.Validate(*input.Config)
	if err != nil {
		return modelDetectPersisted{}, err
	}
	if input.AccessKeyID < 0 {
		return modelDetectPersisted{}, errors.New("negative access_key_id")
	}
	history := input.History
	if len(history) > detection.MaxHistory {
		history = slices.Clone(history[:detection.MaxHistory])
	}
	return modelDetectPersisted{Config: cfg, AccessKeyID: input.AccessKeyID, History: history}, nil
}

type modelDetectStore struct {
	mu      sync.RWMutex
	data    modelDetectPersisted
	persist func(modelDetectPersisted) error
}

func (s *modelDetectStore) Snapshot() modelDetectPersisted {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return modelDetectPersisted{
		Config:      s.data.Config,
		AccessKeyID: s.data.AccessKeyID,
		History:     s.data.History.Clone(),
	}
}

func (s *modelDetectStore) SaveConfig(input modelDetectConfigInput) (detection.Config, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	nextCfg, err := input.apply(s.data.Config)
	if err != nil {
		return detection.Config{}, err
	}
	next := s.data
	next.Config = nextCfg
	if err := s.commit(next); err != nil {
		log.Printf("GPT-Load save model detect config: %v", err)
		return detection.Config{}, errModelDetectSave
	}
	return nextCfg, nil
}

func (s *modelDetectStore) Config() detection.Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.data.Config
}

func (s *modelDetectStore) AccessKeyID() int64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.data.AccessKeyID
}

func (s *modelDetectStore) SetAccessKeyID(id int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.data.AccessKeyID == id {
		return nil
	}
	next := s.data
	next.AccessKeyID = id
	return s.commit(next)
}

func (s *modelDetectStore) AppendRecord(rec detection.Record) (detection.Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.data
	next.History = s.data.History.WithRecord(rec)
	if err := s.commit(next); err != nil {
		return rec, err
	}
	return next.History[0].Clone(), nil
}

// Call only while holding the store write lock. Failed writes never
// publish their config, key ID or history to readers.
func (s *modelDetectStore) commit(next modelDetectPersisted) error {
	if err := s.persist(next); err != nil {
		return err
	}
	s.data = next
	return nil
}

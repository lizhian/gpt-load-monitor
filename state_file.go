package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"

	"gpt-load-monitor/internal/detection"
	"gpt-load-monitor/internal/fastmode"
	"gpt-load-monitor/internal/subscription"
)

type monitorState struct {
	FastMode          *fastmode.Config           `json:"fast_mode,omitempty"`
	ResetCreditPolicy *subscription.CreditPolicy `json:"reset_credit_policy,omitempty"`
	ModelDetect       *modelDetectPersisted      `json:"model_detect,omitempty"`
}

// Every file and policy request contains exactly one JSON object. Upstream
// responses deliberately use a different, forward-compatible decoder.
func decodeStrictJSON[T any](r io.Reader, dst *T) error {
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	// Decoding null directly into a struct silently preserves its old
	// fields. A pointer lets us distinguish null from an empty object.
	if err := dec.Decode(&dst); err != nil {
		return err
	}
	if dst == nil {
		return errors.New("expected a JSON object")
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		return errors.New("unexpected trailing content")
	}
	return nil
}

func readConfigFile[T any](path string, dst *T) (bool, error) {
	if path == "" {
		return false, nil
	}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read config file %q: %w", path, err)
	}
	defer f.Close()
	if err := decodeStrictJSON(f, dst); err != nil {
		return false, fmt.Errorf("parse config file %q: %w", path, err)
	}
	return true, nil
}

type policyStores struct {
	fastMode     *policyStore[fastmode.Config]
	resetCredits *policyStore[subscription.CreditPolicy]
	modelDetect  *modelDetectStore
}

// configDocument serializes commits from different policies. Its sections
// are immutable once published, including the slices in detection history.
type configDocument struct {
	mu    sync.Mutex
	path  string
	state monitorState
}

func openStores(cfg config) (policyStores, error) {
	if err := cfg.validateStoragePaths(); err != nil {
		return policyStores{}, err
	}
	var input struct {
		FastMode     *fastModeInput          `json:"fast_mode"`
		ResetCredits *resetCreditPolicyInput `json:"reset_credit_policy"`
		ModelDetect  *modelDetectFileInput   `json:"model_detect"`
	}
	if _, err := readConfigFile(cfg.configFile, &input); err != nil {
		return policyStores{}, err
	}
	doc := &configDocument{path: cfg.configFile}
	fast, saveFast, err := bindSection(doc, cfg.fastModeConfigFile, input.FastMode, fastmode.DefaultConfig(),
		func(d *monitorState, v fastmode.Config) { d.FastMode = &v })
	if err != nil {
		return policyStores{}, fmt.Errorf("fast_mode: %w", err)
	}
	reset, saveReset, err := bindSection(doc, cfg.resetCreditPolicyFile, input.ResetCredits, subscription.DefaultCreditPolicy(),
		func(d *monitorState, v subscription.CreditPolicy) { d.ResetCreditPolicy = &v })
	if err != nil {
		return policyStores{}, fmt.Errorf("reset_credit_policy: %w", err)
	}
	detect, saveDetect, err := bindSection(doc, cfg.modelDetectConfigFile, input.ModelDetect, modelDetectPersisted{Config: detection.DefaultConfig()},
		func(d *monitorState, v modelDetectPersisted) { d.ModelDetect = &v })
	if err != nil {
		return policyStores{}, fmt.Errorf("model_detect: %w", err)
	}
	return policyStores{
		fastMode:     newPolicyStore(fast, saveFast, errFastModeSave),
		resetCredits: newPolicyStore(reset, saveReset, errResetCreditSave),
		modelDetect:  &modelDetectStore{data: detect, persist: saveDetect},
	}, nil
}

// Even an overridden section must be validated and retained in CONFIG_FILE.
// A missing override starts with defaults, never with the shadowed value.
func bindSection[T any, I interface{ fromFile() (T, error) }](doc *configDocument, override string, input *I, defaults T, set func(*monitorState, T)) (T, func(T) error, error) {
	value := defaults
	if input != nil {
		var err error
		value, err = (*input).fromFile()
		if err != nil {
			return defaults, nil, fmt.Errorf("invalid config file %q: %w", doc.path, err)
		}
		set(&doc.state, value)
	}
	if override != "" {
		var raw I
		exists, err := readConfigFile(override, &raw)
		if err != nil {
			return defaults, nil, err
		}
		value = defaults
		if exists {
			value, err = raw.fromFile()
			if err != nil {
				return defaults, nil, fmt.Errorf("invalid config file %q: %w", override, err)
			}
		}
		return value, func(next T) error { return writeJSONAtomically(override, next) }, nil
	}
	if doc.path == "" {
		return value, func(T) error { return nil }, nil
	}
	return value, func(next T) error {
		doc.mu.Lock()
		defer doc.mu.Unlock()
		updated := doc.state
		set(&updated, next)
		if err := writeJSONAtomically(doc.path, updated); err != nil {
			return err
		}
		doc.state = updated
		return nil
	}, nil
}

func writeJSONAtomically(path string, value any) error {
	// Use the same directory resolution as the final rename, including
	// any symlink followed by a parent segment.
	dir, _ := filepath.Split(path)
	if dir == "" {
		dir = "."
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	encoded, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	encoded = append(encoded, '\n')
	tmp, err := os.CreateTemp(dir, ".monitor-*.tmp")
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

package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	lmfpd "github.com/Ikaleio/dubias/sdk/go"
)

const (
	modelDetectAccessKeyName          = "模型检测"
	defaultModelDetectIntervalMinutes = 30
	minModelDetectIntervalMinutes     = 1
	maxModelDetectIntervalMinutes     = 10080
	maxModelDetectModelIDLen          = 200
	maxModelDetectHistory             = 30
	modelDetectWindowStartHour        = 8
	modelDetectWindowEndHour          = 21
	modelDetectWindowText             = "北京时间 08:00–21:00"
	modelDetectDisableAttempts        = 3
	modelDetectDefaultRetryDelay      = 250 * time.Millisecond
)

var (
	errModelDetectModelRequired = errors.New("请先配置需要检测的模型 ID。")
	errModelDetectRunning       = errors.New("模型检测正在进行中，请等待本轮完成。")
	errModelDetectSave          = errors.New("模型检测配置保存失败，请检查存储目录权限。")
)

type modelDetectConfig struct {
	Enabled         bool   `json:"enabled"`
	ModelID         string `json:"model_id"`
	IntervalMinutes int    `json:"interval_minutes"`
	Protocol        string `json:"protocol"`
}

func defaultModelDetectConfig() modelDetectConfig {
	return modelDetectConfig{
		Enabled:         false,
		ModelID:         "",
		IntervalMinutes: defaultModelDetectIntervalMinutes,
		Protocol:        "auto",
	}
}

func validateModelDetectConfig(cfg modelDetectConfig) (modelDetectConfig, error) {
	cfg.ModelID = strings.TrimSpace(cfg.ModelID)
	cfg.Protocol = strings.TrimSpace(cfg.Protocol)
	if len([]rune(cfg.ModelID)) > maxModelDetectModelIDLen {
		return modelDetectConfig{}, fmt.Errorf("模型 ID 长度不能超过 %d 个字符。", maxModelDetectModelIDLen)
	}
	for _, r := range cfg.ModelID {
		if unicode.IsControl(r) {
			return modelDetectConfig{}, errors.New("模型 ID 不能包含控制字符。")
		}
	}
	if cfg.Enabled && cfg.ModelID == "" {
		return modelDetectConfig{}, errors.New("启用模型检测前请先输入需要检测的模型 ID。")
	}
	if cfg.IntervalMinutes < minModelDetectIntervalMinutes || cfg.IntervalMinutes > maxModelDetectIntervalMinutes {
		return modelDetectConfig{}, fmt.Errorf("检测间隔须为 %d 到 %d 分钟的整数。", minModelDetectIntervalMinutes, maxModelDetectIntervalMinutes)
	}
	switch cfg.Protocol {
	case "auto", "responses", "chat_completions", "messages", "gemini":
	default:
		return modelDetectConfig{}, errors.New("请选择有效的检测协议。")
	}
	return cfg, nil
}

func resolveModelDetectProtocol(protocol, modelID string) lmfpd.API {
	switch protocol {
	case "responses":
		return lmfpd.APIResponses
	case "chat_completions":
		return lmfpd.APIChatCompletions
	case "messages":
		return lmfpd.APIMessages
	case "gemini":
		return lmfpd.APIGemini
	default:
		lower := strings.ToLower(strings.TrimSpace(modelID))
		switch {
		case strings.Contains(lower, "claude"):
			return lmfpd.APIMessages
		case strings.Contains(lower, "gemini"):
			return lmfpd.APIGemini
		default:
			return lmfpd.APIResponses
		}
	}
}

type modelDetectCandidate struct {
	Model       string   `json:"model"`
	DisplayName string   `json:"display_name"`
	FamilyName  string   `json:"family_name,omitempty"`
	Score       float64  `json:"score"`
	Probability *float64 `json:"probability,omitempty"`
}

type modelDetectRecord struct {
	ID                     string                 `json:"id"`
	Trigger                string                 `json:"trigger"`
	ModelID                string                 `json:"model_id"`
	Protocol               string                 `json:"protocol"`
	Decision               string                 `json:"decision"`
	Prediction             string                 `json:"prediction,omitempty"`
	PredictionName         string                 `json:"prediction_name,omitempty"`
	FamilyName             string                 `json:"family_name,omitempty"`
	Probability            *float64               `json:"probability,omitempty"`
	Candidates             []modelDetectCandidate `json:"candidates,omitempty"`
	UsableSamples          int                    `json:"usable_samples"`
	TotalSamples           int                    `json:"total_samples"`
	StartedAt              int64                  `json:"started_at_ms"`
	FinishedAt             int64                  `json:"finished_at_ms"`
	DurationMS             int64                  `json:"duration_ms"`
	Drifted                bool                   `json:"drifted,omitempty"`
	PreviousPrediction     string                 `json:"previous_prediction,omitempty"`
	PreviousPredictionName string                 `json:"previous_prediction_name,omitempty"`
	Error                  string                 `json:"error,omitempty"`
}

type modelDetectPersisted struct {
	Config      modelDetectConfig   `json:"config"`
	AccessKeyID int64               `json:"access_key_id,omitempty"`
	History     []modelDetectRecord `json:"history,omitempty"`
}

type modelDetectStatus struct {
	Config          modelDetectConfig   `json:"config"`
	EndpointURL     string              `json:"endpoint_url"`
	Writable        bool                `json:"writable"`
	Running         bool                `json:"running"`
	AccessKeyName   string              `json:"access_key_name"`
	AccessKeyID     int64               `json:"access_key_id,omitempty"`
	AccessKeyStatus string              `json:"access_key_status"`
	WindowText      string              `json:"window_text"`
	NextRunAt       int64               `json:"next_run_at_ms,omitempty"`
	Latest          *modelDetectRecord  `json:"latest,omitempty"`
	History         []modelDetectRecord `json:"history"`
	Error           string              `json:"error,omitempty"`
	KeyError        string              `json:"key_error,omitempty"`
	BankBuiltAt     string              `json:"bank_built_at,omitempty"`
}

type modelDetectConfigInput struct {
	Enabled         *bool   `json:"enabled"`
	ModelID         *string `json:"model_id"`
	IntervalMinutes *int    `json:"interval_minutes"`
	Protocol        *string `json:"protocol"`
}

func decodeModelDetectConfigInput(r io.Reader) (modelDetectConfigInput, error) {
	var input modelDetectConfigInput
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&input); err != nil {
		return input, err
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		return input, errors.New("unexpected trailing content")
	}
	return input, nil
}

func (c modelDetectConfig) applyInput(input modelDetectConfigInput) (modelDetectConfig, error) {
	next := c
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
	return validateModelDetectConfig(next)
}

func cloneModelDetectRecord(rec modelDetectRecord) modelDetectRecord {
	if rec.Probability != nil {
		p := *rec.Probability
		rec.Probability = &p
	}
	if len(rec.Candidates) > 0 {
		candidates := make([]modelDetectCandidate, len(rec.Candidates))
		for i, c := range rec.Candidates {
			if c.Probability != nil {
				p := *c.Probability
				c.Probability = &p
			}
			candidates[i] = c
		}
		rec.Candidates = candidates
	}
	return rec
}

func cloneModelDetectHistory(history []modelDetectRecord) []modelDetectRecord {
	out := make([]modelDetectRecord, len(history))
	for i, rec := range history {
		out[i] = cloneModelDetectRecord(rec)
	}
	return out
}

type modelDetectStore struct {
	mu     sync.RWMutex
	path   string
	shared *monitorStateStore
	data   modelDetectPersisted
}

func newModelDetectStore(path string) (*modelDetectStore, error) {
	return newModelDetectStoreWithState(path, nil)
}

func newModelDetectStoreWithState(path string, shared *monitorStateStore) (*modelDetectStore, error) {
	s := &modelDetectStore{
		path: strings.TrimSpace(path),
		data: modelDetectPersisted{Config: defaultModelDetectConfig()},
	}
	if s.path == "" {
		if shared != nil {
			s.shared = shared
			if data, ok := shared.ModelDetect(); ok {
				s.data = data
			}
		}
		return s, nil
	}
	file, err := os.Open(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read model detect config %q: %w", s.path, err)
	}
	defer file.Close()
	var loaded struct {
		Config      *modelDetectConfig  `json:"config"`
		AccessKeyID int64               `json:"access_key_id"`
		History     []modelDetectRecord `json:"history"`
	}
	dec := json.NewDecoder(file)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&loaded); err != nil {
		return nil, fmt.Errorf("parse model detect config %q: %w", s.path, err)
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("parse model detect config %q: unexpected trailing content", s.path)
	}
	if loaded.Config == nil {
		return nil, fmt.Errorf("invalid model detect config %q: missing config", s.path)
	}
	validated, err := validateModelDetectConfig(*loaded.Config)
	if err != nil {
		return nil, fmt.Errorf("invalid model detect config %q: %w", s.path, err)
	}
	if loaded.AccessKeyID < 0 {
		return nil, fmt.Errorf("invalid model detect config %q: negative access_key_id", s.path)
	}
	history := loaded.History
	if len(history) > maxModelDetectHistory {
		history = history[:maxModelDetectHistory]
	}
	s.data = modelDetectPersisted{
		Config:      validated,
		AccessKeyID: loaded.AccessKeyID,
		History:     cloneModelDetectHistory(history),
	}
	return s, nil
}

func (s *modelDetectStore) Snapshot() modelDetectPersisted {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return modelDetectPersisted{
		Config:      s.data.Config,
		AccessKeyID: s.data.AccessKeyID,
		History:     cloneModelDetectHistory(s.data.History),
	}
}

func (s *modelDetectStore) persist(next modelDetectPersisted) error {
	if s.path != "" {
		return writeJSONAtomically(s.path, next)
	}
	if s.shared != nil {
		return s.shared.SaveModelDetect(next)
	}
	return nil
}

func (s *modelDetectStore) SaveConfig(input modelDetectConfigInput) (modelDetectConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	nextCfg, err := s.data.Config.applyInput(input)
	if err != nil {
		return modelDetectConfig{}, err
	}
	next := s.data
	next.Config = nextCfg
	if err := s.persist(next); err != nil {
		log.Printf("GPT-Load save model detect config: %v", err)
		return modelDetectConfig{}, errModelDetectSave
	}
	s.data = next
	return nextCfg, nil
}

func (s *modelDetectStore) SetAccessKeyID(id int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.data.AccessKeyID == id {
		return nil
	}
	next := s.data
	next.AccessKeyID = id
	if err := s.persist(next); err != nil {
		return err
	}
	s.data = next
	return nil
}

func (s *modelDetectStore) AppendRecord(rec modelDetectRecord) (modelDetectRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec = cloneModelDetectRecord(rec)
	if rec.Decision == "scored" && rec.Prediction != "" {
		for _, prev := range s.data.History {
			if prev.ModelID == rec.ModelID && prev.Decision == "scored" && prev.Prediction != "" {
				if prev.Prediction != rec.Prediction {
					rec.Drifted = true
					rec.PreviousPrediction = prev.Prediction
					rec.PreviousPredictionName = prev.PredictionName
				}
				break
			}
		}
	}
	history := make([]modelDetectRecord, 0, min(len(s.data.History)+1, maxModelDetectHistory))
	history = append(history, rec)
	limit := maxModelDetectHistory - 1
	if len(s.data.History) < limit {
		limit = len(s.data.History)
	}
	history = append(history, s.data.History[:limit]...)
	next := s.data
	next.History = history
	if err := s.persist(next); err != nil {
		return rec, err
	}
	s.data = next
	return rec, nil
}

func inModelDetectWindow(t time.Time) bool {
	hour := t.In(shanghai).Hour()
	return hour >= modelDetectWindowStartHour && hour < modelDetectWindowEndHour
}

func clampToModelDetectWindow(t time.Time) time.Time {
	local := t.In(shanghai)
	if local.Hour() < modelDetectWindowStartHour {
		return time.Date(local.Year(), local.Month(), local.Day(), modelDetectWindowStartHour, 0, 0, 0, shanghai)
	}
	if local.Hour() >= modelDetectWindowEndHour {
		nextDay := local.AddDate(0, 0, 1)
		return time.Date(nextDay.Year(), nextDay.Month(), nextDay.Day(), modelDetectWindowStartHour, 0, 0, 0, shanghai)
	}
	return local
}

func nextModelDetectTime(now, lastRunAt time.Time, interval time.Duration) time.Time {
	due := now
	if !lastRunAt.IsZero() {
		candidate := lastRunAt.Add(interval)
		if candidate.After(now) {
			due = candidate
		}
	}
	return clampToModelDetectWindow(due)
}

type managedAccessKeyOption struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	Status    string `json:"status"`
	KeySuffix string `json:"key_suffix"`
}

type managedAccessKeyFilter struct {
	Groups       []int64  `json:"groups"`
	Protocols    []string `json:"protocols"`
	Models       []string `json:"models"`
	AllowedCIDRs []string `json:"allowed_cidrs"`
}

func (u upstream) listManagedAccessKeys(ctx context.Context) ([]managedAccessKeyOption, error) {
	return fetchUpstream[[]managedAccessKeyOption](ctx, u, "/api/access-keys/options")
}

func (u upstream) createManagedAccessKey(ctx context.Context, modelID, idempotencyKey string) (int64, string, error) {
	payload := struct {
		Name    string                 `json:"name"`
		Status  string                 `json:"status"`
		Filters managedAccessKeyFilter `json:"filters"`
	}{
		Name:   modelDetectAccessKeyName,
		Status: "disabled",
		Filters: managedAccessKeyFilter{
			Groups:       []int64{},
			Protocols:    []string{},
			Models:       []string{modelID},
			AllowedCIDRs: []string{},
		},
	}
	resp, err := doUpstreamWithKey[struct {
		ID     int64  `json:"id"`
		Status string `json:"status"`
	}](ctx, u, http.MethodPost, "/api/access-keys", payload, idempotencyKey)
	if err != nil {
		return 0, "", err
	}
	if resp.ID <= 0 {
		return 0, "", errors.New("management API did not return created access key ID")
	}
	return resp.ID, resp.Status, nil
}

func (u upstream) setManagedAccessKeyState(ctx context.Context, id int64, status string, modelID string) error {
	path := fmt.Sprintf("/api/access-keys/%d", id)
	var payload any
	if status == "active" {
		payload = struct {
			Status  string                 `json:"status"`
			Filters managedAccessKeyFilter `json:"filters"`
		}{
			Status: status,
			Filters: managedAccessKeyFilter{
				Groups:       []int64{},
				Protocols:    []string{},
				Models:       []string{modelID},
				AllowedCIDRs: []string{},
			},
		}
	} else {
		payload = struct {
			Status string `json:"status"`
		}{Status: status}
	}
	_, err := doUpstream[json.RawMessage](ctx, u, http.MethodPut, path, payload)
	return err
}

func (u upstream) revealManagedAccessKey(ctx context.Context, id int64) (string, error) {
	path := fmt.Sprintf("/api/access-keys/%d/reveal", id)
	resp, err := doUpstream[struct {
		ID  int64  `json:"id"`
		Key string `json:"key"`
	}](ctx, u, http.MethodPost, path, nil)
	if err != nil {
		return "", err
	}
	if resp.ID != id || strings.TrimSpace(resp.Key) == "" {
		return "", errors.New("management API did not return access key plaintext")
	}
	return resp.Key, nil
}

type modelDetectProbeFunc func(ctx context.Context, cfg lmfpd.DetectConfig) (*lmfpd.DetectResult, string, error)

type lmfpdProbeLoader struct {
	mu        sync.Mutex
	detector  *lmfpd.Detector
	loadedAt  time.Time
	cacheFile string
	dataDir   string
}

func newLMFPDProbeLoader(configFile, cacheFile, dataDir string) *lmfpdProbeLoader {
	cache := strings.TrimSpace(cacheFile)
	dir := strings.TrimSpace(dataDir)
	if cache == "" && dir == "" {
		if cfgPath := strings.TrimSpace(configFile); cfgPath != "" {
			cache = filepath.Join(filepath.Dir(cfgPath), "lmfpd-data.bin")
		} else {
			cache = filepath.Join(os.TempDir(), "lmfpd-data.bin")
		}
	}
	return &lmfpdProbeLoader{cacheFile: cache, dataDir: dir}
}

func (l *lmfpdProbeLoader) load(ctx context.Context) (*lmfpd.Detector, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.detector != nil && (l.dataDir != "" || time.Since(l.loadedAt) < 24*time.Hour) {
		return l.detector, nil
	}
	opts := lmfpd.LoadOptions{TTL: 24 * time.Hour}
	if l.dataDir != "" {
		opts.Sources = []string{l.dataDir}
	} else {
		opts.Cache = l.cacheFile
	}
	det, err := lmfpd.Load(ctx, opts)
	if err != nil {
		if l.detector != nil {
			log.Printf("GPT-Load model detect bank refresh failed, reusing cached bank: %v", err)
			return l.detector, nil
		}
		return nil, err
	}
	l.detector = det
	l.loadedAt = time.Now()
	return det, nil
}

func (l *lmfpdProbeLoader) probe(ctx context.Context, cfg lmfpd.DetectConfig) (*lmfpd.DetectResult, string, error) {
	det, err := l.load(ctx)
	if err != nil {
		return nil, "", fmt.Errorf("加载模型指纹库失败：%w", err)
	}
	res, err := det.Detect(ctx, cfg)
	if err != nil {
		return nil, det.BuiltAt(), err
	}
	return res, det.BuiltAt(), nil
}

func newModelDetectIdempotencyKey() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		sum := sha256.Sum256([]byte(fmt.Sprintf("model-detect:%d", time.Now().UnixNano())))
		copy(b[:], sum[:16])
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

type modelDetectRunner struct {
	upstream          upstream
	endpointURL       string
	store             *modelDetectStore
	probe             modelDetectProbeFunc
	now               func() time.Time
	writable          bool
	disableRetryDelay time.Duration

	mu              sync.Mutex
	baseCtx         context.Context
	running         bool
	nextRunAt       time.Time
	accessKeyStatus string
	statusError     string
	keyError        string
	bankBuiltAt     string
	notifyCh        chan struct{}
	seq             atomic.Int64
}

func newModelDetectRunner(up upstream, endpointURL, configFile, cacheFile, dataDir string, writable bool, now func() time.Time) (*modelDetectRunner, error) {
	return newModelDetectRunnerWithState(up, endpointURL, configFile, "", cacheFile, dataDir, writable, nil, now)
}

func newModelDetectRunnerWithState(up upstream, endpointURL, configFile, sharedStatePath, cacheFile, dataDir string, writable bool, shared *monitorStateStore, now func() time.Time) (*modelDetectRunner, error) {
	store, err := newModelDetectStoreWithState(configFile, shared)
	if err != nil {
		return nil, err
	}
	if now == nil {
		now = time.Now
	}
	effectiveConfigPath := strings.TrimSpace(configFile)
	if effectiveConfigPath == "" {
		effectiveConfigPath = strings.TrimSpace(sharedStatePath)
	}
	loader := newLMFPDProbeLoader(effectiveConfigPath, cacheFile, dataDir)
	snap := store.Snapshot()
	keyStatus := "uncreated"
	if snap.AccessKeyID > 0 {
		keyStatus = "disabled"
	}
	var lastErr string
	if len(snap.History) > 0 {
		last := snap.History[0]
		if last.Decision == "error" || last.Decision == "unscorable" || last.Decision == "not_model" {
			lastErr = last.Error
		}
	}
	return &modelDetectRunner{
		upstream:          up,
		endpointURL:       endpointURL,
		store:             store,
		probe:             loader.probe,
		now:               now,
		writable:          writable,
		disableRetryDelay: modelDetectDefaultRetryDelay,
		baseCtx:           context.Background(),
		accessKeyStatus:   keyStatus,
		statusError:       lastErr,
		notifyCh:          make(chan struct{}, 1),
	}, nil
}

func (r *modelDetectRunner) SetBaseContext(ctx context.Context) {
	r.mu.Lock()
	if ctx != nil {
		r.baseCtx = ctx
	}
	r.mu.Unlock()
}

func (r *modelDetectRunner) notify() {
	select {
	case r.notifyCh <- struct{}{}:
	default:
	}
}

func (r *modelDetectRunner) Status(writable bool) modelDetectStatus {
	snap := r.store.Snapshot()
	r.mu.Lock()
	running := r.running
	nextRunAt := r.nextRunAt
	keyStatus := r.accessKeyStatus
	statusErr := r.statusError
	keyErr := r.keyError
	bankBuiltAt := r.bankBuiltAt
	r.mu.Unlock()

	if keyStatus == "" {
		if snap.AccessKeyID > 0 {
			keyStatus = "disabled"
		} else {
			keyStatus = "uncreated"
		}
	}
	var nextMS int64
	if !nextRunAt.IsZero() && snap.Config.Enabled && snap.Config.ModelID != "" {
		nextMS = nextRunAt.UnixMilli()
	}
	var latest *modelDetectRecord
	if len(snap.History) > 0 {
		rec := cloneModelDetectRecord(snap.History[0])
		latest = &rec
	}
	history := snap.History
	if history == nil {
		history = []modelDetectRecord{}
	}
	return modelDetectStatus{
		Config:          snap.Config,
		EndpointURL:     r.endpointURL,
		Writable:        writable,
		Running:         running,
		AccessKeyName:   modelDetectAccessKeyName,
		AccessKeyID:     snap.AccessKeyID,
		AccessKeyStatus: keyStatus,
		WindowText:      modelDetectWindowText,
		NextRunAt:       nextMS,
		Latest:          latest,
		History:         history,
		Error:           statusErr,
		KeyError:        keyErr,
		BankBuiltAt:     bankBuiltAt,
	}
}

func (r *modelDetectRunner) SaveConfig(input modelDetectConfigInput) (modelDetectStatus, error) {
	if _, err := r.store.SaveConfig(input); err != nil {
		return modelDetectStatus{}, err
	}
	r.notify()
	return r.Status(r.writable), nil
}

func (r *modelDetectRunner) StartManualRun() (modelDetectStatus, error) {
	snap := r.store.Snapshot()
	if strings.TrimSpace(snap.Config.ModelID) == "" {
		return modelDetectStatus{}, errModelDetectModelRequired
	}
	r.mu.Lock()
	if r.running {
		r.mu.Unlock()
		return modelDetectStatus{}, errModelDetectRunning
	}
	r.running = true
	baseCtx := r.baseCtx
	r.mu.Unlock()

	go r.executeRun(baseCtx, "manual", snap.Config)
	return r.Status(r.writable), nil
}

func (r *modelDetectRunner) Start(ctx context.Context) {
	r.SetBaseContext(ctx)
	r.ensureAccessKeyDisabled(ctx)
	for {
		snap := r.store.Snapshot()
		if !snap.Config.Enabled || strings.TrimSpace(snap.Config.ModelID) == "" {
			r.mu.Lock()
			r.nextRunAt = time.Time{}
			r.mu.Unlock()
			select {
			case <-ctx.Done():
				return
			case <-r.notifyCh:
				continue
			}
		}
		var lastRun time.Time
		if len(snap.History) > 0 {
			ts := snap.History[0].FinishedAt
			if ts == 0 {
				ts = snap.History[0].StartedAt
			}
			if ts > 0 {
				lastRun = time.UnixMilli(ts)
			}
		}
		interval := time.Duration(snap.Config.IntervalMinutes) * time.Minute
		next := nextModelDetectTime(r.now(), lastRun, interval)
		r.mu.Lock()
		r.nextRunAt = next
		r.mu.Unlock()

		wait := next.Sub(r.now())
		if wait <= 0 {
			if ctx.Err() != nil {
				return
			}
			if inModelDetectWindow(r.now()) && r.tryClaimRun() {
				r.executeRun(ctx, "scheduled", snap.Config)
				continue
			}
			wait = time.Second
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-r.notifyCh:
			timer.Stop()
			continue
		case <-timer.C:
			latest := r.store.Snapshot()
			if !latest.Config.Enabled || strings.TrimSpace(latest.Config.ModelID) == "" {
				continue
			}
			if inModelDetectWindow(r.now()) && r.tryClaimRun() {
				r.executeRun(ctx, "scheduled", latest.Config)
			}
		}
	}
}

func (r *modelDetectRunner) tryClaimRun() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.running {
		return false
	}
	r.running = true
	return true
}

func findManagedAccessKey(keys []managedAccessKeyOption, storedID int64) (managedAccessKeyOption, bool) {
	if storedID > 0 {
		for _, k := range keys {
			if k.ID == storedID && k.Name == modelDetectAccessKeyName {
				return k, true
			}
		}
	}
	for _, k := range keys {
		if k.Name == modelDetectAccessKeyName {
			return k, true
		}
	}
	return managedAccessKeyOption{}, false
}

func (r *modelDetectRunner) disableKeyWithRetry(keyID int64) error {
	var lastErr error
	for attempt := 1; attempt <= modelDetectDisableAttempts; attempt++ {
		disableCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		err := r.upstream.setManagedAccessKeyState(disableCtx, keyID, "disabled", "")
		cancel()
		if err == nil {
			r.mu.Lock()
			r.accessKeyStatus = "disabled"
			r.keyError = ""
			r.mu.Unlock()
			return nil
		}
		lastErr = err
		if attempt < modelDetectDisableAttempts && r.disableRetryDelay > 0 {
			time.Sleep(r.disableRetryDelay)
		}
	}
	msg := fmt.Sprintf("检测专用 AccessKey 停用失败（已重试 %d 次）：%v，请在 GPT-Load 手动停用 %s。", modelDetectDisableAttempts, lastErr, modelDetectAccessKeyName)
	log.Printf("GPT-Load model detect: %s", msg)
	r.mu.Lock()
	r.accessKeyStatus = "active"
	r.keyError = msg
	r.mu.Unlock()
	return lastErr
}

func (r *modelDetectRunner) ensureAccessKeyDisabled(ctx context.Context) {
	checkCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	keys, err := r.upstream.listManagedAccessKeys(checkCtx)
	cancel()
	if err != nil {
		log.Printf("GPT-Load model detect startup key check: %v", err)
		r.mu.Lock()
		r.accessKeyStatus = "unknown"
		r.keyError = fmt.Sprintf("启动检查检测专用 AccessKey 失败：%v", err)
		r.mu.Unlock()
		return
	}
	storedID := r.store.Snapshot().AccessKeyID
	found, ok := findManagedAccessKey(keys, storedID)
	if !ok {
		if storedID != 0 {
			_ = r.store.SetAccessKeyID(0)
		}
		r.mu.Lock()
		r.accessKeyStatus = "uncreated"
		r.keyError = ""
		r.mu.Unlock()
		return
	}
	if found.ID != storedID {
		if err := r.store.SetAccessKeyID(found.ID); err != nil {
			log.Printf("GPT-Load model detect save access key id: %v", err)
		}
	}
	if found.Status == "active" {
		_ = r.disableKeyWithRetry(found.ID)
		return
	}
	r.mu.Lock()
	r.accessKeyStatus = "disabled"
	r.keyError = ""
	r.mu.Unlock()
}

func (r *modelDetectRunner) resolveOrCreateAccessKey(ctx context.Context, modelID string) (int64, error) {
	keys, err := r.upstream.listManagedAccessKeys(ctx)
	if err != nil {
		return 0, fmt.Errorf("查询 AccessKey 列表失败：%w", err)
	}
	storedID := r.store.Snapshot().AccessKeyID
	if found, ok := findManagedAccessKey(keys, storedID); ok {
		if found.ID != storedID {
			if err := r.store.SetAccessKeyID(found.ID); err != nil {
				log.Printf("GPT-Load model detect save access key id: %v", err)
			}
		}
		return found.ID, nil
	}
	id, _, err := r.upstream.createManagedAccessKey(ctx, modelID, newModelDetectIdempotencyKey())
	if err != nil {
		return 0, fmt.Errorf("创建检测专用 AccessKey 失败：%w", err)
	}
	if err := r.store.SetAccessKeyID(id); err != nil {
		log.Printf("GPT-Load model detect save created access key id: %v", err)
	}
	r.mu.Lock()
	r.accessKeyStatus = "disabled"
	r.mu.Unlock()
	return id, nil
}

func (r *modelDetectRunner) executeRun(ctx context.Context, trigger string, cfg modelDetectConfig) {
	started := r.now()
	api := resolveModelDetectProtocol(cfg.Protocol, cfg.ModelID)
	rec := modelDetectRecord{
		ID:        fmt.Sprintf("%d-%d", started.UnixMilli(), r.seq.Add(1)),
		Trigger:   trigger,
		ModelID:   cfg.ModelID,
		Protocol:  string(api),
		Decision:  "error",
		StartedAt: started.UnixMilli(),
	}
	var builtAt string

	defer func() {
		finished := r.now()
		rec.FinishedAt = finished.UnixMilli()
		rec.DurationMS = max(finished.Sub(started).Milliseconds(), int64(0))
		saved, err := r.store.AppendRecord(rec)
		if err != nil {
			log.Printf("GPT-Load model detect save history: %v", err)
		} else {
			rec = saved
		}
		r.mu.Lock()
		if rec.Decision == "error" || rec.Decision == "unscorable" || rec.Decision == "not_model" {
			r.statusError = rec.Error
		} else {
			r.statusError = ""
		}
		if builtAt != "" {
			r.bankBuiltAt = builtAt
		}
		r.running = false
		r.mu.Unlock()
		r.notify()
	}()

	keyID, err := r.resolveOrCreateAccessKey(ctx, cfg.ModelID)
	if err != nil {
		rec.Error = err.Error()
		return
	}
	if err := r.upstream.setManagedAccessKeyState(ctx, keyID, "active", cfg.ModelID); err != nil {
		rec.Error = fmt.Sprintf("启用检测专用 AccessKey 失败：%v", err)
		return
	}
	r.mu.Lock()
	r.accessKeyStatus = "active"
	r.mu.Unlock()
	defer func() {
		_ = r.disableKeyWithRetry(keyID)
	}()

	plaintext, err := r.upstream.revealManagedAccessKey(ctx, keyID)
	if err != nil {
		rec.Error = fmt.Sprintf("读取检测专用 AccessKey 失败：%v", err)
		return
	}

	probeCfg := lmfpd.DetectConfig{
		BaseURL:     r.endpointURL,
		APIKey:      plaintext,
		Model:       cfg.ModelID,
		API:         api,
		ServiceTier: "default",
		Count:       3,
		Parallel:    3,
		Timeout:     120 * time.Second,
	}
	res, bankAt, err := r.probe(ctx, probeCfg)
	builtAt = bankAt
	if err != nil {
		rec.Error = err.Error()
		return
	}
	if res == nil {
		rec.Error = "检测未返回结果。"
		return
	}
	rec.TotalSamples = len(res.Samples)
	if res.Analysis == nil {
		usable := 0
		for _, sample := range res.Samples {
			if sample.State == "complete" {
				usable++
			}
		}
		rec.UsableSamples = usable
		if res.Error != nil && strings.TrimSpace(*res.Error) != "" {
			rec.Error = strings.TrimSpace(*res.Error)
		} else {
			rec.Error = "检测未能生成有效指纹分析。"
		}
		return
	}

	analysis := res.Analysis
	rec.Decision = analysis.Decision
	rec.UsableSamples = analysis.UsedOutputs
	rec.Prediction = analysis.Prediction
	rec.PredictionName = analysis.PredictionName
	rec.FamilyName = analysis.FamilyPredictionName
	if analysis.Probability != nil {
		p := *analysis.Probability
		rec.Probability = &p
	}
	limit := min(len(analysis.Results), 3)
	if limit > 0 {
		candidates := make([]modelDetectCandidate, 0, limit)
		for _, item := range analysis.Results[:limit] {
			cand := modelDetectCandidate{
				Model:       item.Model,
				DisplayName: item.DisplayName,
				FamilyName:  item.FamilyName,
				Score:       item.Score,
			}
			if item.Probability != nil {
				p := *item.Probability
				cand.Probability = &p
			}
			candidates = append(candidates, cand)
		}
		rec.Candidates = candidates
	}
	if rec.Decision == "unscorable" || rec.Decision == "not_model" {
		switch {
		case res.Error != nil && strings.TrimSpace(*res.Error) != "":
			rec.Error = strings.TrimSpace(*res.Error)
		case strings.TrimSpace(analysis.Evidence.Reason) != "":
			rec.Error = strings.TrimSpace(analysis.Evidence.Reason)
		case rec.Decision == "not_model":
			rec.Error = "回复特征不符合模型随机序列，无法识别。"
		default:
			rec.Error = "样本不足或无法完成指纹打分。"
		}
	}
}

func (a *app) getModelDetect(w http.ResponseWriter, r *http.Request) {
	if !a.authenticated(r) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "请重新登录。"})
		return
	}
	writeJSON(w, http.StatusOK, a.modelDetect.Status(a.autoWeightEnabled))
}

func (a *app) updateModelDetectConfig(w http.ResponseWriter, r *http.Request) {
	if !a.authenticated(r) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "请重新登录。"})
		return
	}
	if !a.autoWeightEnabled {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "当前已关闭自动管理（AUTO_WEIGHT_ENABLED=false），看板处于只读模式。"})
		return
	}
	input, err := decodeModelDetectConfigInput(http.MaxBytesReader(w, r.Body, 4096))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "配置请求格式无效。"})
		return
	}
	status, err := a.modelDetect.SaveConfig(input)
	if err != nil {
		code := http.StatusBadRequest
		if errors.Is(err, errModelDetectSave) {
			code = http.StatusInternalServerError
		}
		writeJSON(w, code, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, struct {
		ModelDetect modelDetectStatus `json:"model_detect"`
	}{ModelDetect: status})
}

func (a *app) runModelDetect(w http.ResponseWriter, r *http.Request) {
	if !a.authenticated(r) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "请重新登录。"})
		return
	}
	if !a.autoWeightEnabled {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "当前已关闭自动管理（AUTO_WEIGHT_ENABLED=false），看板处于只读模式。"})
		return
	}
	status, err := a.modelDetect.StartManualRun()
	if err != nil {
		code := http.StatusInternalServerError
		if errors.Is(err, errModelDetectModelRequired) {
			code = http.StatusBadRequest
		} else if errors.Is(err, errModelDetectRunning) {
			code = http.StatusConflict
		}
		writeJSON(w, code, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusAccepted, struct {
		ModelDetect modelDetectStatus `json:"model_detect"`
	}{ModelDetect: status})
}

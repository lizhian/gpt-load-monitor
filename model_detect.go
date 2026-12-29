package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"gpt-load-monitor/internal/detection"
	"gpt-load-monitor/internal/fingerprint"
	"gpt-load-monitor/internal/gptload"
)

var (
	errModelDetectModelRequired = errors.New("请先配置需要检测的模型 ID。")
	errModelDetectRunning       = errors.New("模型检测正在进行中，请等待本轮完成。")
)

type modelDetectStatus struct {
	Config          detection.Config  `json:"config"`
	EndpointURL     string            `json:"endpoint_url"`
	Writable        bool              `json:"writable"`
	Running         bool              `json:"running"`
	AccessKeyName   string            `json:"access_key_name"`
	AccessKeyID     int64             `json:"access_key_id,omitempty"`
	AccessKeyStatus string            `json:"access_key_status"`
	WindowText      string            `json:"window_text"`
	NextRunAt       int64             `json:"next_run_at_ms,omitempty"`
	Latest          *detection.Record `json:"latest,omitempty"`
	History         detection.History `json:"history"`
	Error           string            `json:"error,omitempty"`
	KeyError        string            `json:"key_error,omitempty"`
	BankBuiltAt     string            `json:"bank_built_at,omitempty"`
}

type modelDetectRunner struct {
	key         *detectionKey
	endpointURL string
	store       *modelDetectStore
	prepare     func(context.Context) (fingerprint.Probe, error)
	now         func() time.Time
	writable    bool

	mu          sync.Mutex
	active      chan struct{}
	lastRunAt   time.Time
	nextRunAt   time.Time
	statusError string
	bankBuiltAt string
	notifyCh    chan struct{}
	seq         int64
}

func newModelDetectRunner(up *gptload.Client, cfg config, store *modelDetectStore, now func() time.Time) *modelDetectRunner {
	loader := fingerprint.New(cfg.bankCacheFile(), cfg.modelDetectDataDir)
	snap := store.Snapshot()
	var lastErr string
	if len(snap.History) > 0 {
		lastErr = snap.History[0].Failure()
	}
	runner := &modelDetectRunner{
		key:         newDetectionKey(up, store),
		endpointURL: cfg.modelDetectEndpointURL,
		store:       store,
		prepare:     loader.Prepare,
		now:         now,
		writable:    cfg.autoWeightEnabled,
		statusError: lastErr,
		notifyCh:    make(chan struct{}, 1),
		lastRunAt:   snap.History.LastRunAt(),
	}
	runner.reschedule(snap.Config, false)
	return runner
}

func (r *modelDetectRunner) notify() {
	select {
	case r.notifyCh <- struct{}{}:
	default:
	}
}

func (r *modelDetectRunner) Status() modelDetectStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.statusLocked()
}

func (r *modelDetectRunner) statusLocked() modelDetectStatus {
	snap := r.store.Snapshot()
	keyStatus, keyErr := r.key.status()

	var nextMS int64
	if !r.nextRunAt.IsZero() {
		nextMS = r.nextRunAt.UnixMilli()
	}
	var latest *detection.Record
	if len(snap.History) > 0 {
		rec := snap.History[0].Clone()
		latest = &rec
	}
	return modelDetectStatus{
		Config:          snap.Config,
		EndpointURL:     r.endpointURL,
		Writable:        r.writable,
		Running:         r.active != nil,
		AccessKeyName:   modelDetectAccessKeyName,
		AccessKeyID:     snap.AccessKeyID,
		AccessKeyStatus: keyStatus,
		WindowText:      detection.WindowText(),
		NextRunAt:       nextMS,
		Latest:          latest,
		History:         snap.History,
		Error:           r.statusError,
		KeyError:        keyErr,
		BankBuiltAt:     r.bankBuiltAt,
	}
}

// reschedule runs under mu (or during construction). Startup resumes an
// overdue run. A settings save alone never initiates an immediate probe.
func (r *modelDetectRunner) reschedule(cfg detection.Config, saved bool) {
	r.nextRunAt = time.Time{}
	if !r.writable || !cfg.Enabled || r.active != nil {
		return
	}
	now := r.now()
	interval := time.Duration(cfg.IntervalMinutes) * time.Minute
	r.nextRunAt = detection.NextTime(now, r.lastRunAt, interval)
	if saved && !r.nextRunAt.After(now) {
		r.nextRunAt = detection.NextTime(now, now, interval)
	}
}

func (r *modelDetectRunner) SaveConfig(input modelDetectConfigInput) (modelDetectStatus, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	// An empty partial update acknowledges the current settings without
	// moving the first scheduled probe or writing a file.
	if input == (modelDetectConfigInput{}) {
		return r.statusLocked(), nil
	}
	cfg, err := r.store.SaveConfig(input)
	if err != nil {
		return modelDetectStatus{}, err
	}
	r.reschedule(cfg, true)
	r.notify()
	return r.statusLocked(), nil
}

func (r *modelDetectRunner) StartManualRun(ctx context.Context) (modelDetectStatus, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	cfg := r.store.Config()
	if cfg.ModelID == "" {
		return modelDetectStatus{}, errModelDetectModelRequired
	}
	if r.active != nil {
		return modelDetectStatus{}, errModelDetectRunning
	}
	if err := r.launchLocked(ctx, "manual", cfg); err != nil {
		return modelDetectStatus{}, err
	}
	return r.statusLocked(), nil
}

// Manual and scheduled runs atomically claim the same execution slot.
func (r *modelDetectRunner) launchLocked(ctx context.Context, trigger string, cfg detection.Config) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	r.active = make(chan struct{})
	r.nextRunAt = time.Time{}
	r.seq++
	go r.executeRun(ctx, trigger, cfg)
	return nil
}

// Wait includes independent key cleanup and the history commit.
func (r *modelDetectRunner) Wait() {
	r.mu.Lock()
	done := r.active
	r.mu.Unlock()
	if done != nil {
		<-done
	}
}

func (r *modelDetectRunner) Start(ctx context.Context) {
	defer r.Wait()
	r.key.ensureDisabled(ctx)
	for ctx.Err() == nil {
		// A timer is only a wakeup. Check the current schedule under the
		// same lock as saves and manual starts before claiming a due run.
		r.mu.Lock()
		now := r.now()
		if !r.nextRunAt.IsZero() && !r.nextRunAt.After(now) {
			cfg := r.store.Config()
			if detection.InWindow(now) {
				if err := r.launchLocked(ctx, "scheduled", cfg); err != nil {
					r.mu.Unlock()
					return
				}
			} else {
				r.reschedule(cfg, false)
			}
		}
		next := r.nextRunAt
		r.mu.Unlock()

		var timer *time.Timer
		var wake <-chan time.Time
		if !next.IsZero() {
			timer = time.NewTimer(next.Sub(r.now()))
			wake = timer.C
		}
		select {
		case <-ctx.Done():
		case <-r.notifyCh:
		case <-wake:
		}
		if timer != nil {
			timer.Stop()
		}
	}
}

func (r *modelDetectRunner) executeRun(ctx context.Context, trigger string, cfg detection.Config) {
	started := r.now()
	api := detection.ResolveProtocol(cfg.Protocol, cfg.ModelID)
	rec := detection.Record{
		ID:        fmt.Sprintf("%d-%d", started.UnixMilli(), r.seq),
		Trigger:   trigger,
		ModelID:   cfg.ModelID,
		Protocol:  api,
		Result:    detection.Result{Decision: "error"},
		StartedAt: started.UnixMilli(),
	}
	var builtAt string

	defer func() { r.finish(rec, started, builtAt) }()

	probe, err := r.prepare(ctx)
	if err != nil {
		rec.Error = err.Error()
		return
	}
	err = r.key.withKey(ctx, cfg.ModelID, func(plaintext string) {
		result, bank, err := probe(ctx, detection.Request{BaseURL: r.endpointURL, APIKey: plaintext, Model: cfg.ModelID, API: api})
		if err != nil {
			rec.Error = err.Error()
		} else {
			rec.Result = result
		}
		rec.Redact(plaintext)
		builtAt = strings.ReplaceAll(bank, plaintext, "[redacted]")
	})
	if err != nil {
		rec.Error = err.Error()
	}
}

func (r *modelDetectRunner) finish(rec detection.Record, started time.Time, builtAt string) {
	finished := r.now()
	rec.FinishedAt = finished.UnixMilli()
	rec.DurationMS = max(finished.Sub(started).Milliseconds(), int64(0))
	r.mu.Lock()
	defer r.mu.Unlock()
	r.statusError = rec.Failure()
	if _, err := r.store.AppendRecord(rec); err != nil {
		log.Printf("GPT-Load model detect save history: %v", err)
		r.statusError = "检测历史保存失败，请检查存储目录权限。"
	}
	if builtAt != "" {
		r.bankBuiltAt = builtAt
	}
	// Even if the file is unavailable, respect the interval in this process.
	r.lastRunAt = finished
	close(r.active)
	r.active = nil
	r.reschedule(r.store.Config(), false)
	r.notify()
}

package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"sync/atomic"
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

type modelDetectProbeFunc func(context.Context, detection.Request) (detection.Result, string, error)

type modelDetectRunner struct {
	key         *detectionKey
	endpointURL string
	store       *modelDetectStore
	probe       modelDetectProbeFunc
	now         func() time.Time
	writable    bool

	mu          sync.Mutex
	baseCtx     context.Context
	running     bool
	nextRunAt   time.Time
	statusError string
	bankBuiltAt string
	notifyCh    chan struct{}
	seq         atomic.Int64
}

func newModelDetectRunner(up *gptload.Client, cfg config, store *modelDetectStore, now func() time.Time) *modelDetectRunner {
	configPath := cmp.Or(cfg.modelDetectConfigFile, cfg.configFile)
	loader := fingerprint.New(configPath, cfg.modelDetectDataCacheFile, cfg.modelDetectDataDir)
	snap := store.Snapshot()
	var lastErr string
	if len(snap.History) > 0 {
		lastErr = snap.History[0].Failure()
	}
	return &modelDetectRunner{
		key:         newDetectionKey(up, store),
		endpointURL: cfg.modelDetectEndpointURL,
		store:       store,
		probe:       loader.Probe,
		now:         now,
		writable:    cfg.autoWeightEnabled,
		baseCtx:     context.Background(),
		statusError: lastErr,
		notifyCh:    make(chan struct{}, 1),
	}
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

func (r *modelDetectRunner) Status() modelDetectStatus {
	snap := r.store.Snapshot()
	r.mu.Lock()
	running := r.running
	nextRunAt := r.nextRunAt
	keyStatus, keyErr := r.key.status()
	statusErr := r.statusError
	bankBuiltAt := r.bankBuiltAt
	r.mu.Unlock()

	var nextMS int64
	if !nextRunAt.IsZero() && snap.Config.Enabled {
		nextMS = nextRunAt.UnixMilli()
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
		Running:         running,
		AccessKeyName:   modelDetectAccessKeyName,
		AccessKeyID:     snap.AccessKeyID,
		AccessKeyStatus: keyStatus,
		WindowText:      detection.WindowText(),
		NextRunAt:       nextMS,
		Latest:          latest,
		History:         snap.History,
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
	return r.Status(), nil
}

func (r *modelDetectRunner) StartManualRun() (modelDetectStatus, error) {
	cfg := r.store.Config()
	if cfg.ModelID == "" {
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

	go r.executeRun(baseCtx, "manual", cfg)
	return r.Status(), nil
}

func (r *modelDetectRunner) Start(ctx context.Context) {
	r.SetBaseContext(ctx)
	r.key.ensureDisabled(ctx)
	for {
		snap := r.store.Snapshot()
		if !snap.Config.Enabled {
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
		next := detection.NextTime(r.now(), lastRun, interval)
		r.mu.Lock()
		r.nextRunAt = next
		r.mu.Unlock()

		wait := next.Sub(r.now())
		if wait <= 0 {
			if ctx.Err() != nil {
				return
			}
			if detection.InWindow(r.now()) && r.tryClaimRun() {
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
			latest := r.store.Config()
			if !latest.Enabled {
				continue
			}
			if detection.InWindow(r.now()) && r.tryClaimRun() {
				r.executeRun(ctx, "scheduled", latest)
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

func (r *modelDetectRunner) executeRun(ctx context.Context, trigger string, cfg detection.Config) {
	started := r.now()
	api := detection.ResolveProtocol(cfg.Protocol, cfg.ModelID)
	rec := detection.Record{
		ID:        fmt.Sprintf("%d-%d", started.UnixMilli(), r.seq.Add(1)),
		Trigger:   trigger,
		ModelID:   cfg.ModelID,
		Protocol:  api,
		Result:    detection.Result{Decision: "error"},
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
		r.statusError = rec.Failure()
		if builtAt != "" {
			r.bankBuiltAt = builtAt
		}
		r.running = false
		r.mu.Unlock()
		r.notify()
	}()

	err := r.key.withKey(ctx, cfg.ModelID, func(plaintext string) {
		result, bank, err := r.probe(ctx, detection.Request{BaseURL: r.endpointURL, APIKey: plaintext, Model: cfg.ModelID, API: api})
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

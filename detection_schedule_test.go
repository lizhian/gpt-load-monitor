package main

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"gpt-load-monitor/internal/detection"
	"gpt-load-monitor/internal/gptload"
)

func scheduledRunner(t *testing.T, store *modelDetectStore) *modelDetectRunner {
	t.Helper()
	client := gptload.New("https://upstream.test", "admin", creditTransport(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case "/api/access-keys/options":
			return creditData(`[{"id":7,"name":"模型检测","status":"disabled"}]`)
		case "/api/access-keys/7":
			return creditData(`{}`)
		case "/api/access-keys/7/reveal":
			return creditData(`{"id":7,"key":"fake-only"}`)
		default:
			t.Errorf("unexpected path %s", req.URL.Path)
			return creditResponse(404, "")
		}
	}))
	return newModelDetectRunner(client, config{autoWeightEnabled: true}, store, time.Now)
}

func TestDetectionSaveOnlyReschedules(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := scheduledRunner(t, testStores(t).modelDetect)
		var runs atomic.Int32
		r.useProbe(func(_ context.Context, req detection.Request) (detection.Result, string, error) {
			runs.Add(1)
			return scoredResult(req.Model, "model", .9), "bank", nil
		})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go r.Start(ctx)
		synctest.Wait()
		now := time.Now()
		if _, err := r.SaveConfig(modelDetectConfigInput{Enabled: boolPtr(true), ModelID: strPtr("model-a"), IntervalMinutes: intPtr(5)}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if runs.Load() != 0 {
			t.Fatalf("saving a policy triggered %d probe(s)", runs.Load())
		}
		if got := r.Status().NextRunAt; got != now.Add(5*time.Minute).UnixMilli() {
			t.Fatalf("due %d, want 5 minutes from save", got)
		}
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		if runs.Load() != 1 {
			t.Fatalf("after first interval: %d", runs.Load())
		}
		time.Sleep(time.Minute)
		if _, err := r.SaveConfig(modelDetectConfigInput{IntervalMinutes: intPtr(10), ModelID: strPtr("model-b")}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(4 * time.Minute)
		synctest.Wait()
		if runs.Load() != 1 {
			t.Fatal("old timer survived reschedule")
		}
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		if status := r.Status(); runs.Load() != 2 || status.Latest == nil || status.Latest.ModelID != "model-b" {
			t.Fatalf("wrong schedule or config: %+v", status)
		}
		if _, err := r.SaveConfig(modelDetectConfigInput{Enabled: boolPtr(false)}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(15 * time.Minute)
		synctest.Wait()
		if runs.Load() != 2 || r.Status().NextRunAt != 0 {
			t.Error("disabled schedule kept running")
		}
	})
}

func TestDetectionHistoryFailureRespectsInterval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := testStores(t).modelDetect
		if _, err := store.SaveConfig(modelDetectConfigInput{Enabled: boolPtr(true), ModelID: strPtr("model"), IntervalMinutes: intPtr(1)}); err != nil {
			t.Fatal(err)
		}
		store.persist = func(next modelDetectPersisted) error {
			if len(next.History) > 0 {
				return errors.New("private failure detail")
			}
			return nil
		}
		r := scheduledRunner(t, store)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		now := time.Now()
		var runs atomic.Int32
		r.useProbe(func(ctx context.Context, req detection.Request) (detection.Result, string, error) {
			n := runs.Add(1)
			if n > 1 && time.Since(now) < time.Minute || n > 2 {
				<-ctx.Done()
			}
			return scoredResult(req.Model, "model", .9), "bank", nil
		})
		go r.Start(ctx)
		synctest.Wait()
		if runs.Load() != 1 {
			t.Fatalf("failed history caused unbounded retry; immediate runs=%d", runs.Load())
		}
		status := r.Status()
		if status.Error == "" || strings.Contains(status.Error, "private") || len(status.History) != 0 || status.NextRunAt != now.Add(time.Minute).UnixMilli() {
			t.Fatalf("failed save: %+v", status)
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		if runs.Load() != 2 {
			t.Fatalf("runs after interval: %d", runs.Load())
		}
	})
}

func TestDetectionManualRunSupersedesTimer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := testStores(t).modelDetect
		if _, err := store.SaveConfig(modelDetectConfigInput{Enabled: boolPtr(true), ModelID: strPtr("alias"), IntervalMinutes: intPtr(5)}); err != nil {
			t.Fatal(err)
		}
		now := time.Now()
		if _, err := store.AppendRecord(detection.Record{StartedAt: now.Add(-4 * time.Minute).UnixMilli()}); err != nil {
			t.Fatal(err)
		}
		r := scheduledRunner(t, store)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var runs atomic.Int32
		start, release := make(chan struct{}), make(chan struct{})
		r.useProbe(func(ctx context.Context, req detection.Request) (detection.Result, string, error) {
			if runs.Add(1) == 1 {
				close(start)
				select {
				case <-release:
				case <-ctx.Done():
				}
			}
			return scoredResult(req.Model, req.Model, .9), "bank", nil
		})
		go r.Start(ctx)
		synctest.Wait()
		if got := r.Status().NextRunAt; got != now.Add(time.Minute).UnixMilli() {
			t.Fatalf("wrong resume timestamp: %d", got)
		}
		if _, err := r.StartManualRun(ctx); err != nil {
			t.Fatal(err)
		}
		<-start
		time.Sleep(3 * time.Minute)
		synctest.Wait()
		if !r.Status().Running || runs.Load() != 1 {
			t.Fatal("timer overlapped manual run")
		}
		if _, err := r.SaveConfig(modelDetectConfigInput{IntervalMinutes: intPtr(7)}); err != nil {
			t.Fatal(err)
		}
		close(release)
		synctest.Wait()
		if got := r.Status().NextRunAt; got != time.Now().Add(7*time.Minute).UnixMilli() {
			t.Fatalf("did not reschedule from manual completion: %d", got)
		}
		time.Sleep(7 * time.Minute)
		synctest.Wait()
		if runs.Load() != 2 || r.Status().Latest.Trigger != "scheduled" {
			t.Fatalf("runs=%d status=%+v", runs.Load(), r.Status())
		}
	})
}

func TestDetectionShutdownWaitsForCleanup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := scheduledRunner(t, testStores(t).modelDetect)
		if _, err := r.SaveConfig(modelDetectConfigInput{ModelID: strPtr("alias")}); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		started, release := make(chan struct{}), make(chan struct{})
		r.useProbe(func(ctx context.Context, req detection.Request) (detection.Result, string, error) {
			close(started)
			<-ctx.Done()
			<-release
			return detection.Result{}, "", ctx.Err()
		})
		stopped := make(chan struct{})
		go func() { r.Start(ctx); close(stopped) }()
		synctest.Wait()
		if _, err := r.StartManualRun(ctx); err != nil {
			t.Fatal(err)
		}
		<-started
		cancel()
		synctest.Wait()
		select {
		case <-stopped:
			t.Fatal("scheduler stopped before cleanup")
		default:
		}
		close(release)
		<-stopped
		status := r.Status()
		if status.Running || status.AccessKeyStatus != "disabled" || status.Latest == nil || status.Latest.Error == "" {
			t.Fatalf("shutdown: %+v", status)
		}
		if _, err := r.StartManualRun(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("accepted a manual run during shutdown: %v", err)
		}
	})
}

func TestCanceledSchedulerCannotClaimDueRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := testStores(t).modelDetect
		if _, err := store.SaveConfig(modelDetectConfigInput{Enabled: boolPtr(true), ModelID: strPtr("alias")}); err != nil {
			t.Fatal(err)
		}
		r := scheduledRunner(t, store)
		r.useProbe(func(context.Context, detection.Request) (detection.Result, string, error) {
			t.Error("canceled schedule reached a probe")
			return detection.Result{}, "", context.Canceled
		})
		// The service can be canceled after the loop wakes, before it
		// actually claims a due run under the scheduler lock.
		checking, release := make(chan struct{}), make(chan struct{})
		var first atomic.Bool
		r.now = func() time.Time {
			if first.CompareAndSwap(false, true) {
				close(checking)
				<-release
			}
			return time.Now()
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { defer close(done); r.Start(ctx) }()
		<-checking
		cancel()
		close(release)
		<-done
		if s := r.Status(); s.Running || len(s.History) > 0 || s.Error != "" {
			t.Errorf("shutdown recorded an unaccepted run: %+v", s.History)
		}
	})
}

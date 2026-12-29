package main

import (
	"bytes"
	"context"
	"embed"
	"errors"
	"html/template"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"gpt-load-monitor/internal/gptload"
	"gpt-load-monitor/internal/period"
)

//go:embed web/*.html web/assets/*
var web embed.FS

func main() {
	cfg, err := loadConfig()
	if err != nil {
		log.Fatal(err)
	}
	application, err := newApp(cfg, time.Now)
	if err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	listener, err := net.Listen("tcp", cfg.addr)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("GPT-Load dashboard listening on %s", listener.Addr())
	if err := application.serve(ctx, listener); err != nil {
		log.Fatal(err)
	}
}

func (a *app) serve(parent context.Context, listener net.Listener) error {
	ctx, cancel := context.WithCancel(parent)
	server := &http.Server{
		Handler:           a.handler(ctx),
		BaseContext:       func(net.Listener) context.Context { return ctx },
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       time.Minute,
	}

	var workers sync.WaitGroup
	if a.autoWeightEnabled {
		workers.Go(func() { a.subscriptions.Start(ctx) })
		workers.Go(func() { a.resetCredits.Start(ctx) })
		workers.Go(func() { a.modelDetect.Start(ctx) })
	}

	var shutdownErr error
	workers.Go(func() {
		<-ctx.Done()
		drain, stop := context.WithTimeout(context.Background(), server.WriteTimeout)
		defer stop()
		if shutdownErr = server.Shutdown(drain); shutdownErr != nil {
			_ = server.Close()
		}
	})

	err := server.Serve(listener)
	cancel() // A listener failure also stops the workers.
	workers.Wait()
	if errors.Is(err, http.ErrServerClosed) {
		return shutdownErr
	}
	return errors.Join(err, shutdownErr)
}

type app struct {
	monthlyPrices     map[string]float64
	upstream          *gptload.Client
	modelCache        *modelCacheStore
	subscriptions     *subscriptionManager
	resetCredits      *resetCreditRunner
	modelDetect       *modelDetectRunner
	autoWeightEnabled bool
	now               func() time.Time
	viewer            viewer
}

func newApp(cfg config, now func() time.Time) (*app, error) {
	stores, err := openStores(cfg)
	if err != nil {
		return nil, err
	}
	var indexPage bytes.Buffer
	indexTemplate := template.Must(template.ParseFS(web, "web/index.html"))
	defaultRange, _ := period.Parse("")
	page := struct {
		MainSiteURL       string
		Ranges            []period.Preset
		DefaultRangeLabel string
	}{cfg.baseURL, period.Presets(), defaultRange.Label}
	if err := indexTemplate.ExecuteTemplate(&indexPage, "index.html", page); err != nil {
		return nil, err
	}
	up := gptload.New(cfg.baseURL, cfg.upstreamKey, nil)
	manager := newSubscriptionManager(up, stores.fastMode, cfg.autoWeightEnabled, cfg.autoWeightInterval, now)
	return &app{
		monthlyPrices:     cfg.monthlyPrices,
		now:               now,
		upstream:          up,
		modelCache:        newModelCache(now, up.ModelUsage),
		subscriptions:     manager,
		resetCredits:      newResetCreditRunner(up, stores.resetCredits, cfg.autoWeightEnabled, now),
		modelDetect:       newModelDetectRunner(up, cfg, stores.modelDetect, now),
		autoWeightEnabled: cfg.autoWeightEnabled,
		viewer:            newViewer(cfg, indexPage.Bytes()),
	}, nil
}

package main

import (
	"bytes"
	"context"
	"embed"
	"html/template"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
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
	application.modelDetect.SetBaseContext(ctx)
	if cfg.autoWeightEnabled {
		go application.adjuster.Start(ctx)
		go application.resetCredits.Start(ctx)
		go application.modelDetect.Start(ctx)
	}
	server := &http.Server{
		Addr:              cfg.addr,
		Handler:           application.handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       time.Minute,
	}
	log.Printf("GPT-Load dashboard listening on %s", cfg.addr)
	log.Fatal(server.ListenAndServe())
}

type app struct {
	monthlyPrices     map[string]float64
	upstream          upstream
	modelCache        modelCacheStore
	adjuster          *weightAdjuster
	fastMode          *fastModeStore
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
	if err := indexTemplate.ExecuteTemplate(&indexPage, "index.html", struct{ MainSiteURL string }{cfg.baseURL}); err != nil {
		return nil, err
	}
	up := upstream{
		baseURL: cfg.baseURL,
		key:     cfg.upstreamKey,
		slots:   make(chan struct{}, 8),
		client: &http.Client{
			Timeout: 8 * time.Second,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
	adjuster := newWeightAdjuster(up, stores.fastMode, cfg.autoWeightEnabled, cfg.autoWeightInterval, now)
	return &app{
		monthlyPrices:     cfg.monthlyPrices,
		now:               now,
		upstream:          up,
		modelCache:        modelCacheStore{byRange: make(map[string]*modelCacheBatch), slots: make(chan struct{}, 2)},
		adjuster:          adjuster,
		fastMode:          stores.fastMode,
		resetCredits:      newResetCreditRunner(up, stores.resetCredits, now),
		modelDetect:       newModelDetectRunner(up, cfg, stores.modelDetect, now),
		autoWeightEnabled: cfg.autoWeightEnabled,
		viewer:            newViewer(cfg, indexPage.Bytes()),
	}, nil
}

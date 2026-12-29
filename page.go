package main

import (
	"bytes"
	"embed"
	"html/template"
	"strings"

	"gpt-load-monitor/internal/detection"
	"gpt-load-monitor/internal/fastmode"
	"gpt-load-monitor/internal/gptload"
	"gpt-load-monitor/internal/period"
	"gpt-load-monitor/internal/subscription"
)

//go:embed web/*.html web/assets/*
var web embed.FS

// Render only public defaults and constraints. Saved values come from the
// authenticated API on every refresh and never live in the page template.
func renderIndex(mainSiteURL string) ([]byte, error) {
	defaultRange, _ := period.Parse("")
	page := struct {
		MainSiteURL, DefaultRangeLabel           string
		Ranges                                   []period.Preset
		Fast                                     fastmode.Config
		FastFamilies                             string
		FastPresets                              []float64
		MaxThresholdUSD                          int64
		Credits                                  subscription.CreditPolicy
		MaxCreditPercent, MaxCreditMinutes       int
		Detection                                detection.Config
		DetectionWindow                          string
		MinIntervalMinutes, MaxIntervalMinutes   int
		CacheLimit, CacheModelBytes, SampleLimit int
		CacheModelPattern                        string
		MaxHistory, MaxModelIDLen                int
	}{
		MainSiteURL:        mainSiteURL,
		DefaultRangeLabel:  defaultRange.Label,
		Ranges:             period.Presets(),
		Fast:               fastmode.DefaultConfig(),
		FastPresets:        []float64{50, 100, 150, 200},
		FastFamilies:       strings.Join(fastmode.ModelFamilies(), "/"),
		MaxThresholdUSD:    fastmode.MaxThresholdUSD,
		Credits:            subscription.DefaultCreditPolicy(),
		MaxCreditPercent:   subscription.MaxCreditPercent,
		MaxCreditMinutes:   subscription.MaxCreditMinutes,
		Detection:          detection.DefaultConfig(),
		DetectionWindow:    detection.WindowText(),
		MinIntervalMinutes: detection.MinIntervalMinutes,
		MaxIntervalMinutes: detection.MaxIntervalMinutes,
		CacheLimit:         maxCacheModels,
		CacheModelBytes:    maxCacheModelBytes,
		CacheModelPattern:  invalidCacheModel.String(),
		SampleLimit:        gptload.ModelSampleLimit,
		MaxHistory:         detection.MaxHistory,
		MaxModelIDLen:      detection.MaxModelIDLen,
	}
	index := template.Must(template.ParseFS(web, "web/index.html"))
	var out bytes.Buffer
	if err := index.ExecuteTemplate(&out, "index.html", page); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

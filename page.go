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

type pageChoice struct {
	Value, Label string
}

// Render only public defaults and constraints. Saved values come from the
// authenticated API on every refresh and never live in the page template.
func renderIndex(mainSiteURL string) ([]byte, error) {
	defaultRange, _ := period.Parse("")
	page := struct {
		MainSiteURL, DefaultRangeLabel           string
		Ranges                                   []period.Preset
		FastModes, CreditWindows, Protocols      []pageChoice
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
		MainSiteURL:       mainSiteURL,
		DefaultRangeLabel: defaultRange.Label,
		Ranges:            period.Presets(),
		Fast:              fastmode.DefaultConfig(),
		FastModes: []pageChoice{
			{fastmode.Auto, "安全额度自动"},
			{fastmode.ResetCredits, "重置卡自动"},
			{fastmode.AlwaysOn, "始终开启"},
			{fastmode.AlwaysOff, "始终关闭"},
		},
		FastPresets:     []float64{50, 100, 150, 200},
		FastFamilies:    strings.Join(fastmode.ModelFamilies(), "/"),
		MaxThresholdUSD: fastmode.MaxThresholdUSD,
		Credits:         subscription.DefaultCreditPolicy(),
		CreditWindows: []pageChoice{
			{subscription.WeeklyWindow, "周额度"},
			{subscription.FiveHourWindow, "5 小时额度"},
			{subscription.BothWindows, "任一满足"},
		},
		MaxCreditPercent: subscription.MaxCreditPercent,
		MaxCreditMinutes: subscription.MaxCreditMinutes,
		Detection:        detection.DefaultConfig(),
		Protocols: []pageChoice{
			{detection.ProtocolAuto, "自动"},
			{detection.ProtocolResponses, "Responses"},
			{detection.ProtocolChatCompletions, "Chat"},
			{detection.ProtocolMessages, "Messages"},
			{detection.ProtocolGemini, "Gemini"},
		},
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

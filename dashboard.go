package main

import (
	"context"
	"log"
	"sync"
	"time"

	"gpt-load-monitor/internal/gptload"
	"gpt-load-monitor/internal/period"
	"gpt-load-monitor/internal/subscription"
	"gpt-load-monitor/internal/usage"
)

type section[T any] struct {
	Data      *T     `json:"data,omitempty"`
	UpdatedAt int64  `json:"updated_at_ms,omitempty"`
	Error     string `json:"error,omitempty"`
}

type dashboardResponse struct {
	Health            section[gptload.Health]      `json:"health"`
	Concurrency       section[gptload.Concurrency] `json:"concurrency"`
	Quota             section[quotaData]           `json:"quota"`
	Usage             section[usage.Dashboard]     `json:"usage"`
	AccessKeys        section[usage.AccessKeyData] `json:"access_keys"`
	WeightAdjust      *weightAdjustStatus          `json:"weight_adjust,omitempty"`
	ResetCreditPolicy *resetCreditPolicyStatus     `json:"reset_credit_policy,omitempty"`
	ModelDetect       *modelDetectStatus           `json:"model_detect,omitempty"`
}

func (a *app) dashboardData(ctx context.Context, preset period.Preset) dashboardResponse {
	var response dashboardResponse
	var group sync.WaitGroup
	ctx, cancel := context.WithTimeout(ctx, dashboardTimeout)
	defer cancel()
	now := a.now()
	span := preset.Span(now)
	healthReady := make(chan struct{})
	usageReady := make(chan struct{})
	var report *usage.Report
	group.Go(func() {
		defer close(healthReady)
		response.Health = loadSection(ctx, "health", "服务健康暂时无法更新。", a.upstream.Health)
	})
	group.Go(func() {
		response.Concurrency = loadSection(ctx, "concurrency", "并发数据暂时无法更新。", a.upstream.Concurrency)
	})
	group.Go(func() {
		snap, err := loadSubscriptionSnapshot(ctx, a.upstream, now)
		if err != nil {
			if ctx.Err() == nil {
				log.Printf("GPT-Load subscription snapshot: %v", err)
			}
			response.Quota = section[quotaData]{Error: "订阅额度暂时无法更新。"}
			return
		}
		data := quotaData{
			Snapshot:          snap.Snapshot,
			FastMode:          loadFastModeStatus(ctx, a.upstream, snap, a.fastMode.Get(), a.autoWeightEnabled),
			RelativeCostRatio: snap.RelativeCostRatio(a.monthlyPrices),
		}
		response.Quota = section[quotaData]{Data: &data, UpdatedAt: time.Now().UnixMilli()}
	})
	group.Go(func() {
		data, err := a.upstream.Usage(ctx, span, 0)
		if err == nil {
			report = &data
		}
		close(usageReady)
		if err != nil {
			log.Printf("GPT-Load usage: %v", err)
			response.Usage.Error = "用量统计暂时无法更新。"
			return
		}
		<-healthReady
		var names map[int64]string
		if health := response.Health.Data; health != nil {
			names = make(map[int64]string, len(health.Groups))
			for _, group := range health.Groups {
				names[group.ID] = group.Name
			}
		}
		projection := data.Dashboard(preset.Key, span, names)
		if rows, err := a.upstream.ModelSamples(ctx, span); err == nil {
			projection.ApplySamples(rows)
		} else if ctx.Err() == nil {
			log.Printf("GPT-Load model samples: %v", err)
		}
		response.Usage = section[usage.Dashboard]{Data: &projection, UpdatedAt: time.Now().UnixMilli()}
	})
	group.Go(func() {
		options, err := a.upstream.AccessKeys(ctx)
		if err != nil {
			log.Printf("GPT-Load access key options: %v", err)
			response.AccessKeys.Error = "AccessKey 列表暂时无法更新。"
			return
		}
		keys := make([]usage.AccessKey, len(options))
		for i, key := range options {
			keys[i] = usage.AccessKey{ID: key.ID, Name: key.Name, Deleted: key.Deleted}
		}
		<-usageReady
		if report != nil {
			keys = report.IncludeHistoricalKeys(keys)
		}
		response.AccessKeys = a.accessKeyUsage(ctx, span, keys)
	})
	group.Wait()
	weights := a.adjuster.Status()
	response.WeightAdjust = &weights
	policy := a.resetCredits.store.Status(a.autoWeightEnabled)
	response.ResetCreditPolicy = &policy
	models := a.modelDetect.Status(a.autoWeightEnabled)
	response.ModelDetect = &models
	return response
}

func loadSection[T any](ctx context.Context, source, message string, load func(context.Context) (T, error)) section[T] {
	data, err := load(ctx)
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("GPT-Load %s: %v", source, err)
		}
		return section[T]{Error: message}
	}
	return section[T]{Data: &data, UpdatedAt: time.Now().UnixMilli()}
}

type quotaData struct {
	RelativeCostRatio float64 `json:"relative_cost_ratio,omitempty"`
	subscription.Snapshot
	FastMode *fastModeStatus `json:"fast_mode,omitempty"`
}

func (a *app) accessKeyUsage(ctx context.Context, span period.Span, keys []usage.AccessKey) section[usage.AccessKeyData] {
	data := usage.AccessKeyData{Span: span, Items: make([]usage.AccessKeyRow, 0, len(keys))}
	for _, key := range keys {
		if key.ID > 0 {
			data.Items = append(data.Items, usage.AccessKeyRow{AccessKey: key})
		}
	}
	var group sync.WaitGroup
	for i := range data.Items {
		group.Go(func() {
			row := &data.Items[i]
			report, err := a.upstream.Usage(ctx, span, row.ID)
			if err != nil {
				row.Error = "用量暂时无法更新"
				return
			}
			*row = report.ForKey(row.AccessKey, span)
		})
	}
	group.Wait()
	data.Sort()
	if len(data.Items) > 0 && data.Items[0].Error != "" {
		return section[usage.AccessKeyData]{Error: "AccessKey 用量暂时无法更新。"}
	}
	return section[usage.AccessKeyData]{Data: &data, UpdatedAt: time.Now().UnixMilli()}
}

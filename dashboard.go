package main

import (
	"context"
	"log"
	"slices"
	"sync"
	"time"

	"gpt-load-monitor/internal/gptload"
	"gpt-load-monitor/internal/period"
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
	// Producers publish once, even when a failed dependent no longer
	// needs the result. Only the final usage projection needs group names.
	health := make(chan *gptload.Health, 1)
	history := make(chan *usage.Report, 1)
	group.Go(func() {
		response.Health = loadSection(ctx, "health", "服务健康暂时无法更新。", a.upstream.Health)
		health <- response.Health.Data
	})
	group.Go(func() {
		response.Concurrency = loadSection(ctx, "concurrency", "并发数据暂时无法更新。", a.upstream.Concurrency)
	})
	group.Go(func() {
		response.Quota = loadSection(ctx, "subscription snapshot", "订阅额度暂时无法更新。", func(ctx context.Context) (quotaData, error) {
			return a.subscriptions.Quota(ctx, now, a.monthlyPrices)
		})
	})
	group.Go(func() {
		response.AccessKeys = a.accessKeyUsage(ctx, span, history)
	})
	response.Usage = loadSection(ctx, "usage", "用量统计暂时无法更新。", func(ctx context.Context) (usage.Dashboard, error) {
		report, err := a.upstream.Usage(ctx, span, 0)
		if err != nil {
			history <- nil
			return usage.Dashboard{}, err
		}
		history <- &report
		rows, err := a.upstream.ModelSamples(ctx, span)
		projection := report.Dashboard(preset.Key, span, groupNames(<-health))
		if err == nil {
			projection.ApplySamples(rows)
		} else {
			logDashboardError(ctx, "model samples", err)
		}
		return projection, nil
	})
	group.Wait()
	weights := a.subscriptions.Status()
	response.WeightAdjust = &weights
	policy := a.resetCredits.Status()
	response.ResetCreditPolicy = &policy
	models := a.modelDetect.Status()
	response.ModelDetect = &models
	return response
}

func groupNames(health *gptload.Health) map[int64]string {
	if health == nil {
		return nil
	}
	names := make(map[int64]string, len(health.Groups))
	for _, group := range health.Groups {
		names[group.ID] = group.Name
	}
	return names
}

func loadSection[T any](ctx context.Context, source, message string, load func(context.Context) (T, error)) section[T] {
	data, err := load(ctx)
	if err != nil {
		logDashboardError(ctx, source, err)
		return section[T]{Error: message}
	}
	return updatedSection(data)
}

func logDashboardError(ctx context.Context, source string, err error) {
	if ctx.Err() == nil {
		log.Printf("GPT-Load %s: %v", source, err)
	}
}

func updatedSection[T any](data T) section[T] {
	return section[T]{Data: &data, UpdatedAt: time.Now().UnixMilli()}
}

func (a *app) accessKeyUsage(ctx context.Context, span period.Span, history <-chan *usage.Report) section[usage.AccessKeyData] {
	options, err := a.upstream.AccessKeys(ctx)
	if err != nil {
		logDashboardError(ctx, "access key options", err)
		return section[usage.AccessKeyData]{Error: "AccessKey 列表暂时无法更新。"}
	}
	keys := make([]usage.AccessKey, len(options))
	for i, key := range options {
		keys[i] = usage.AccessKey{ID: key.ID, Name: key.Name, Deleted: key.Deleted}
	}
	if report := <-history; report != nil {
		keys = report.IncludeHistoricalKeys(keys)
	}
	data := usage.AccessKeyData{Span: span, Items: make([]usage.AccessKeyRow, 0, len(keys))}
	for _, key := range keys {
		if key.ID > 0 {
			data.Items = append(data.Items, usage.AccessKeyRow{AccessKey: key})
		}
	}
	runRequestBatch(len(data.Items), func(i int) {
		row := &data.Items[i]
		report, err := a.upstream.Usage(ctx, span, row.ID)
		if err != nil {
			row.Error = "用量暂时无法更新"
			return
		}
		*row = report.ForKey(row.AccessKey, span)
	})
	if len(data.Items) > 0 && !slices.ContainsFunc(data.Items, func(row usage.AccessKeyRow) bool { return row.Error == "" }) {
		return section[usage.AccessKeyData]{Error: "AccessKey 用量暂时无法更新。"}
	}
	data.Sort()
	return updatedSection(data)
}

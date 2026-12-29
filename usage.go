package main

import (
	"context"
	"net/url"
	"strconv"
	"sync"
	"time"

	"gpt-load-monitor/internal/usage"
)

var shanghai = time.FixedZone("Asia/Shanghai", 8*60*60)

func usageRange(value string) string {
	switch value {
	case "":
		return "24h"
	case "6h", "12h", "24h", "today", "yesterday", "7d", "30d":
		return value
	}
	return ""
}

func localMidnight(t time.Time) time.Time {
	local := t.In(shanghai)
	return time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, shanghai)
}

func selectedUsageSpan(period string, now time.Time) usage.Span {
	to, from := now, now.Add(-24*time.Hour)
	switch period {
	case "6h":
		from = now.Add(-6 * time.Hour)
	case "12h":
		from = now.Add(-12 * time.Hour)
	case "today":
		from = localMidnight(now)
	case "yesterday":
		to = localMidnight(now)
		from = to.AddDate(0, 0, -1)
	case "7d":
		from = now.Add(-7 * 24 * time.Hour)
	case "30d":
		from = now.Add(-30 * 24 * time.Hour)
	}
	return usage.Span{From: from.UnixMilli(), To: to.UnixMilli()}
}

func queryPath(span usage.Span, filters url.Values) string {
	if filters == nil {
		filters = make(url.Values)
	}
	filters.Set("from_ms", strconv.FormatInt(span.From, 10))
	filters.Set("to_ms", strconv.FormatInt(span.To, 10))
	return "/api/usage?" + filters.Encode()
}

func (u upstream) readUsage(ctx context.Context, span usage.Span, filters url.Values) (usage.Report, error) {
	if span.To <= span.From {
		return usage.Report{Granularity: "hour", Summary: usage.Summary{Totals: usage.Totals{Cost: "0"}}}, nil
	}
	return fetchUpstream[usage.Report](ctx, u, queryPath(span, filters))
}

type summaryReport struct {
	Summary usage.Summary `json:"summary"`
}

func (u upstream) readUsageSummary(ctx context.Context, span usage.Span, filters url.Values) (usage.Summary, error) {
	if span.To <= span.From {
		return usage.Summary{Totals: usage.Totals{Cost: "0"}}, nil
	}
	report, err := fetchUpstream[summaryReport](ctx, u, queryPath(span, filters))
	return report.Summary, err
}

func (u upstream) loadModelSamples(ctx context.Context, span usage.Span, d *usage.Dashboard) error {
	if span.To <= span.From {
		d.ModelRoutes = []usage.ModelRoute{}
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	// shortcut: sample the newest 200 eligible logs, use server-side aggregation if full-window coverage is needed.
	filters := url.Values{
		"from_ms":           {strconv.FormatInt(span.From, 10)},
		"to_ms":             {strconv.FormatInt(span.To, 10)},
		"status":            {"success"},
		"usage_state":       {"complete"},
		"output_tokens_min": {"1"},
		"duration_min_ms":   {"1"},
		"limit":             {"200"},
	}
	logs, err := fetchUpstream[struct {
		Items []usage.Sample `json:"items"`
	}](ctx, u, "/api/logs?"+filters.Encode())
	if err != nil {
		return err
	}
	d.ApplySamples(logs.Items)
	return nil
}

func (u upstream) accessKeyUsage(ctx context.Context, span usage.Span, keys []usage.AccessKey) section[usage.AccessKeyData] {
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
			report, err := u.readUsage(ctx, span, url.Values{"access_key_id": {strconv.FormatInt(row.ID, 10)}})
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

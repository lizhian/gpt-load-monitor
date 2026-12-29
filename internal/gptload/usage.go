package gptload

import (
	"context"
	"net/url"
	"strconv"
	"time"

	"gpt-load-monitor/internal/period"
	"gpt-load-monitor/internal/usage"
)

func timeFilter(span period.Span) url.Values {
	return url.Values{"from_ms": {strconv.FormatInt(span.From, 10)}, "to_ms": {strconv.FormatInt(span.To, 10)}}
}

// Usage reads the full distribution for a period, optionally scoped to one
// AccessKey. The instant of midnight is a valid empty "today" window.
func (c *Client) Usage(ctx context.Context, span period.Span, accessKeyID int64) (usage.Report, error) {
	if span.To <= span.From {
		return usage.Report{Granularity: "hour", Summary: emptySummary()}, nil
	}
	query := timeFilter(span)
	if accessKeyID > 0 {
		query.Set("access_key_id", strconv.FormatInt(accessKeyID, 10))
	}
	return get[usage.Report](ctx, c, "/api/usage?"+query.Encode())
}

func emptySummary() usage.Summary { return usage.Summary{Totals: usage.Totals{Cost: "0"}} }

func (c *Client) CredentialUsage(ctx context.Context, span period.Span, id int64) (usage.Summary, error) {
	return c.summary(ctx, span, "credential_id", strconv.FormatInt(id, 10))
}

func (c *Client) ModelUsage(ctx context.Context, span period.Span, model string) (usage.Summary, error) {
	return c.summary(ctx, span, "upstream_model", model)
}

func (c *Client) summary(ctx context.Context, span period.Span, field, value string) (usage.Summary, error) {
	if span.To <= span.From {
		return emptySummary(), nil
	}
	query := timeFilter(span)
	query.Set(field, value)
	data, err := get[struct {
		Summary usage.Summary `json:"summary"`
	}](ctx, c, "/api/usage?"+query.Encode())
	return data.Summary, err
}

const ModelSampleLimit = 200

// Routes and average speeds share one sample of successful complete logs.
func (c *Client) ModelSamples(ctx context.Context, span period.Span) ([]usage.Sample, error) {
	if span.To <= span.From {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	filters := timeFilter(span)
	filters.Set("status", "success")
	filters.Set("usage_state", "complete")
	filters.Set("output_tokens_min", "1")
	filters.Set("duration_min_ms", "1")
	filters.Set("limit", strconv.Itoa(ModelSampleLimit))
	logs, err := get[struct {
		Items []usage.Sample `json:"items"`
	}](ctx, c, "/api/logs?"+filters.Encode())
	return logs.Items, err
}

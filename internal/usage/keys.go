package usage

import (
	"cmp"
	"slices"

	"gpt-load-monitor/internal/period"
)

type accessKeyUsagePoint struct {
	Start             int64    `json:"bucket_start_ms"`
	End               int64    `json:"bucket_end_ms"`
	Requests          int64    `json:"request_count"`
	Tokens            *int64   `json:"total_tokens"`
	CacheHitRate      *float64 `json:"cache_hit_rate"`
	Cost              string   `json:"estimated_cost_nano_usd,omitempty"`
	PricingIncomplete bool     `json:"pricing_incomplete,omitempty"`
}

func (r Report) accessKeySeries(span period.Span) []accessKeyUsagePoint {
	if len(r.Series) == 0 {
		return nil
	}
	buckets := r.fillBuckets(span)
	points := make([]accessKeyUsagePoint, 0, len(buckets))
	for _, bucket := range buckets {
		point := accessKeyUsagePoint{
			Start: bucket.Start, End: bucket.End, Requests: bucket.Requests,
			Tokens: bucket.Tokens, CacheHitRate: bucket.CacheHitRate(), Cost: bucket.Cost,
			PricingIncomplete: bucket.Unpriced > 0 || bucket.PartialPricing > 0,
		}
		tokenIncomplete := bucket.MissingUsage > 0 || bucket.PartialUsage > 0
		if tokenIncomplete && point.Tokens != nil && *point.Tokens == 0 {
			point.Tokens = nil
		} else if !tokenIncomplete && point.Tokens == nil && point.Requests == 0 {
			point.Tokens = new(int64)
		}
		if point.PricingIncomplete && point.Cost == "0" {
			point.Cost = ""
		} else if !point.PricingIncomplete && point.Cost == "" && point.Requests == 0 {
			point.Cost = "0"
		}
		points = append(points, point)
	}
	return points
}

type AccessKey struct {
	ID      int64  `json:"id"`
	Name    string `json:"name"`
	Deleted bool   `json:"deleted,omitempty"`
}

func (r Report) IncludeHistoricalKeys(keys []AccessKey) []AccessKey {
	seen := make(map[int64]bool, len(keys))
	for _, key := range keys {
		seen[key.ID] = true
	}
	for _, distribution := range r.Distribution.AccessKey {
		for _, key := range distribution.Items {
			if key.ID > 0 && !seen[key.ID] {
				keys = append(keys, AccessKey{ID: key.ID, Deleted: true})
				seen[key.ID] = true
			}
		}
	}
	return keys
}

type AccessKeyRow struct {
	AccessKey
	*Totals
	CacheHitRate      *float64              `json:"cache_hit_rate,omitempty"`
	Series            []accessKeyUsagePoint `json:"series,omitempty"`
	CostPerMillion    *float64              `json:"cost_per_million_tokens_usd,omitempty"`
	CostPerThousand   *float64              `json:"cost_per_thousand_requests_usd,omitempty"`
	TokensPerRequest  *float64              `json:"tokens_per_request,omitempty"`
	PricingIncomplete bool                  `json:"pricing_incomplete,omitempty"`
	Error             string                `json:"error,omitempty"`
	costNano          int64
}

type AccessKeyData struct {
	period.Span
	Items []AccessKeyRow `json:"items"`
}

func (data *AccessKeyData) Sort() {
	slices.SortFunc(data.Items, func(a, b AccessKeyRow) int {
		if a.Error != "" && b.Error == "" {
			return 1
		}
		if a.Error == "" && b.Error != "" {
			return -1
		}
		if order := cmp.Compare(b.costNano, a.costNano); order != 0 {
			return order
		}
		return cmp.Compare(a.ID, b.ID)
	})
}

func (report Report) ForKey(key AccessKey, span period.Span) AccessKeyRow {
	r := AccessKeyRow{AccessKey: key, Series: report.accessKeySeries(span)}
	summary := report.Summary
	r.Totals = &summary.Totals
	r.PricingIncomplete = summary.Incomplete()
	r.CacheHitRate = summary.CacheHitRate()
	r.TokensPerRequest = divided(float64(summary.Tokens), summary.Requests)
	if cost, ok := summary.CostNano(); ok {
		r.costNano = cost
		r.CostPerMillion = divided(float64(cost)/1e3, summary.Tokens)
		r.CostPerThousand = divided(float64(cost)/1e6, summary.Requests)
	}
	return r
}

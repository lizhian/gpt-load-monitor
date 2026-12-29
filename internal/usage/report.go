// Package usage projects usage reports into dashboard metrics without I/O.
package usage

import (
	"strconv"
	"strings"

	"gpt-load-monitor/internal/period"
)

type Dashboard struct {
	Range       string `json:"range"`
	Granularity string `json:"granularity"`
	period.Span
	ObservedAt int64 `json:"observed_at_ms"`
	Summary    struct {
		Summary
		InputTokens int64 `json:"input_tokens"`
	} `json:"summary"`
	Series      []Bucket     `json:"series"`
	ModelRoutes []ModelRoute `json:"model_routes"`
	Rankings    struct {
		Models []modelRanking `json:"models"`
		Groups []groupRanking `json:"groups"`
	} `json:"rankings"`
}

type Bucket struct {
	Start    int64 `json:"bucket_start_ms"`
	End      int64 `json:"bucket_end_ms"`
	Requests int64 `json:"request_count"`
	Failures int64 `json:"failure_count"`
}

type Totals struct {
	Requests int64  `json:"request_count"`
	Tokens   int64  `json:"total_tokens"`
	Cost     string `json:"estimated_cost_nano_usd"`
}

type Summary struct {
	Totals
	CacheTokens
	Success        int64 `json:"success_count"`
	Failure        int64 `json:"failure_count"`
	Unpriced       int64 `json:"unpriced_request_count"`
	PartialPricing int64 `json:"pricing_partial_count"`
	MissingUsage   int64 `json:"usage_missing_count"`
}

type CacheTokens struct {
	UncachedInput  int64 `json:"uncached_input_tokens"`
	CacheRead      int64 `json:"cache_read_tokens"`
	CacheWrite5m   int64 `json:"cache_write_5m_tokens"`
	CacheWrite1h   int64 `json:"cache_write_1h_tokens"`
	CacheWriteElse int64 `json:"cache_write_unknown_tokens"`
}

func (s CacheTokens) promptTokens() int64 {
	return s.UncachedInput + s.CacheRead + s.CacheWrite5m + s.CacheWrite1h + s.CacheWriteElse
}

func (s CacheTokens) CacheHitRate() *float64 {
	return divided(float64(s.CacheRead), s.promptTokens())
}

func (s Summary) Incomplete() bool {
	return s.Unpriced > 0 || s.PartialPricing > 0 || s.MissingUsage > 0
}

type ReportBucket struct {
	Bucket
	CacheTokens
	Tokens         *int64 `json:"total_tokens"`
	Cost           string `json:"estimated_cost_nano_usd"`
	Unpriced       int64  `json:"unpriced_request_count"`
	PartialPricing int64  `json:"pricing_partial_count"`
	MissingUsage   int64  `json:"usage_missing_count"`
	PartialUsage   int64  `json:"partial_count"`
}

type Report struct {
	Granularity  string         `json:"granularity"`
	BucketWidth  int64          `json:"bucket_width_ms"`
	ObservedAt   int64          `json:"observed_at_ms"`
	Summary      Summary        `json:"summary"`
	Series       []ReportBucket `json:"series"`
	Distribution struct {
		Model struct {
			Requests struct{ Items []modelUsage } `json:"requests"`
		} `json:"model"`
		Group struct {
			Requests struct {
				Items []struct {
					ID int64 `json:"group_id"`
					Totals
				}
			} `json:"requests"`
		} `json:"group"`
		AccessKey map[string]struct {
			Items []struct {
				ID int64 `json:"access_key_id"`
			} `json:"items"`
		} `json:"access_key"`
	} `json:"distributions"`
}

type modelUsage struct {
	Model string `json:"model"`
	Totals
}

// Speeds are derived from the log sample, never from the distribution.
type modelRanking struct {
	modelUsage
	OutputTokensPerSecond *float64 `json:"output_tokens_per_second,omitempty"`
	SpeedSamples          int64    `json:"speed_samples,omitempty"`
}

type groupRanking struct {
	Group struct {
		Name string `json:"name"`
	} `json:"group"`
	Totals
}

type ModelRoute struct {
	Client   string `json:"client_model"`
	Upstream string `json:"upstream_model"`
	Requests int    `json:"request_count"`
}

type Sample struct {
	Client       string `json:"client_model"`
	Model        string `json:"upstream_model"`
	OutputTokens string `json:"output_tokens"`
	DurationMS   int64  `json:"duration_ms"`
}

// ApplySamples keeps a successful empty sample distinct from unavailable logs.
// A speed sample needs an upstream model, a route also needs a client model.
func (d *Dashboard) ApplySamples(rows []Sample) {
	type sample struct {
		total float64
		count int64
	}
	samples := make(map[string]sample)
	routeIndex := make(map[[2]string]int)
	d.ModelRoutes = []ModelRoute{}
	for _, row := range rows {
		tokens, err := strconv.ParseInt(row.OutputTokens, 10, 64)
		if err != nil || tokens <= 0 || row.DurationMS <= 0 || row.Model == "" {
			continue
		}
		speed := samples[row.Model]
		speed.total += float64(tokens) * 1000 / float64(row.DurationMS)
		speed.count++
		samples[row.Model] = speed
		client, upstream := strings.TrimSpace(row.Client), strings.TrimSpace(row.Model)
		if client == "" || upstream == "" {
			continue
		}
		key := [2]string{client, upstream}
		if i, ok := routeIndex[key]; ok {
			d.ModelRoutes[i].Requests++
		} else {
			routeIndex[key] = len(d.ModelRoutes)
			d.ModelRoutes = append(d.ModelRoutes, ModelRoute{client, upstream, 1})
		}
	}
	models := d.Rankings.Models
	for i, model := range models {
		speed := samples[model.Model]
		models[i].OutputTokensPerSecond = divided(speed.total, speed.count)
		models[i].SpeedSamples = speed.count
	}
}

func (r Report) Dashboard(rangeKey string, span period.Span, names map[int64]string) Dashboard {
	result := Dashboard{
		Range: rangeKey, Granularity: r.Granularity, Span: span,
		ObservedAt: r.ObservedAt,
	}
	result.Summary.Summary = r.Summary
	result.Summary.InputTokens = r.Summary.promptTokens()
	if models := r.Distribution.Model.Requests.Items; models != nil {
		result.Rankings.Models = make([]modelRanking, len(models))
		for i, model := range models {
			result.Rankings.Models[i].modelUsage = model
		}
	}
	for _, group := range r.Distribution.Group.Requests.Items {
		row := groupRanking{Totals: group.Totals}
		row.Group.Name = names[group.ID]
		if row.Group.Name == "" {
			row.Group.Name = "分组 #" + strconv.FormatInt(group.ID, 10)
		}
		result.Rankings.Groups = append(result.Rankings.Groups, row)
	}
	for _, bucket := range r.fillBuckets(span) {
		result.Series = append(result.Series, bucket.Bucket)
	}
	return result
}

func (r Report) fillBuckets(span period.Span) []ReportBucket {
	width := r.BucketWidth
	if width <= 0 || span.To <= span.From {
		return r.Series
	}
	start := span.From / width * width
	if (span.To-start)/width > 1000 {
		return r.Series
	}
	result := make([]ReportBucket, 1+(span.To-start-1)/width)
	for _, bucket := range r.Series {
		index := bucket.Start/width - start/width
		if index >= 0 && index < int64(len(result)) {
			result[index] = bucket
		}
	}
	for i := range result {
		result[i].Start = max(start, span.From)
		result[i].End = min(start+width, span.To)
		start += width
	}
	return result
}

func (s Summary) CostNano() (int64, bool) {
	cost, err := strconv.ParseInt(s.Cost, 10, 64)
	return cost, err == nil && cost >= 0
}

func divided(numerator float64, denominator int64) *float64 {
	if denominator <= 0 {
		return nil
	}
	value := numerator / float64(denominator)
	return &value
}

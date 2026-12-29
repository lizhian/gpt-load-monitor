package usage

import (
	"encoding/json"
	"testing"

	"gpt-load-monitor/internal/period"
)

func TestAccessKeySeriesUnknownVersusZero(t *testing.T) {
	var report Report
	if err := json.Unmarshal([]byte(`{"bucket_width_ms":10,"series":[
		{"bucket_start_ms":0,"request_count":1,"total_tokens":0,"usage_missing_count":1,"estimated_cost_nano_usd":"0","pricing_partial_count":1},
		{"bucket_start_ms":20,"request_count":2,"total_tokens":23,"partial_count":1,"estimated_cost_nano_usd":"19","unpriced_request_count":1,"uncached_input_tokens":1,"cache_read_tokens":3}
	]}`), &report); err != nil {
		t.Fatal(err)
	}
	points := report.accessKeySeries(period.Span{From: 0, To: 30})
	if len(points) != 3 {
		t.Fatalf("buckets: %+v", points)
	}
	if p := points[0]; p.Tokens != nil || p.Cost != "" || !p.PricingIncomplete || p.CacheHitRate != nil {
		t.Errorf("Incomplete bucket: %+v", p)
	}
	if p := points[1]; p.Tokens == nil || *p.Tokens != 0 || p.Cost != "0" || p.PricingIncomplete || p.CacheHitRate != nil {
		t.Errorf("gap: %+v", p)
	}
	if p := points[2]; p.Tokens == nil || *p.Tokens != 23 || p.Cost != "19" || !p.PricingIncomplete || p.CacheHitRate == nil || *p.CacheHitRate != .75 {
		t.Errorf("partial: %+v", p)
	}
}

func TestFillBucketsClipsAndAlignsUnorderedSamples(t *testing.T) {
	report := Report{BucketWidth: 10}
	for _, start := range []int64{30, 0, 11, 40, 15} {
		report.Series = append(report.Series, ReportBucket{
			Bucket: Bucket{Start: start, Requests: start},
		})
	}
	got := report.fillBuckets(period.Span{From: 12, To: 36})
	want := []Bucket{
		{Start: 12, End: 20, Requests: 15},
		{Start: 20, End: 30},
		{Start: 30, End: 36, Requests: 30},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d buckets, want %d", len(got), len(want))
	}
	for i, bucket := range want {
		if got[i].Bucket != bucket {
			t.Errorf("bucket %d: got %+v, want %+v", i, got[i].Bucket, bucket)
		}
	}
}

func TestSampleProjectionIsIndependentAndKeepsRouteOrder(t *testing.T) {
	var report Report
	if err := json.Unmarshal([]byte(`{"distributions":{"model":{"requests":{"items":[{"model":"m"}]}}}}`), &report); err != nil {
		t.Fatal(err)
	}
	d := report.Dashboard("24h", period.Span{From: 1, To: 10}, nil)
	d.ApplySamples([]Sample{
		{Model: "m", Client: " alias ", OutputTokens: "1", DurationMS: 100},
		{Model: "m", Client: "", OutputTokens: "3", DurationMS: 100},
		{Model: "m", Client: "m", OutputTokens: "6", DurationMS: 200},
		{Model: "m", Client: "alias", OutputTokens: "1", DurationMS: 100},
		{Model: "m", Client: "invalid", OutputTokens: "3", DurationMS: 0},
	})
	if len(d.ModelRoutes) != 2 || d.ModelRoutes[0] != (ModelRoute{"alias", "m", 2}) || d.ModelRoutes[1] != (ModelRoute{"m", "m", 1}) {
		t.Fatalf("routes: %+v", d.ModelRoutes)
	}
	if m := d.Rankings.Models[0]; m.SpeedSamples != 4 || m.OutputTokensPerSecond == nil || *m.OutputTokensPerSecond != 20 {
		t.Errorf("speed: %+v", m)
	}
	d.Rankings.Models[0].Model = "edited"
	if report.Distribution.Model.Requests.Items[0].Model != "m" {
		t.Fatal("editing a ranking mutated the source report")
	}
	d.ApplySamples(nil)
	if d.ModelRoutes == nil || len(d.ModelRoutes) != 0 || d.Rankings.Models[0].SpeedSamples != 0 {
		t.Fatal("empty sample should clear results")
	}
}

func TestSummaryCostAndCache(t *testing.T) {
	for _, raw := range []string{"", "-1", "1.0", "9223372036854775808"} {
		if _, ok := (Summary{Totals: Totals{Cost: raw}}).CostNano(); ok {
			t.Errorf("accepted %q", raw)
		}
	}
	s := Summary{Totals: Totals{Cost: "0"}}
	if cost, ok := s.CostNano(); !ok || cost != 0 || s.CacheHitRate() != nil {
		t.Fatal("zero and unknown should be distinct")
	}
	s.CacheTokens = CacheTokens{CacheRead: 6, UncachedInput: 1, CacheWrite5m: 1, CacheWrite1h: 1, CacheWriteElse: 1}
	if rate := s.CacheHitRate(); rate == nil || *rate != .6 {
		t.Errorf("cache rate = %v", rate)
	}
}

func TestOnlyLogSamplesCanEstablishModelSpeed(t *testing.T) {
	var report Report
	if err := json.Unmarshal([]byte(`{"distributions":{"model":{"requests":{"items":[
		{"model":"alpha","request_count":4,"estimated_cost_nano_usd":"5","speed_samples":12,"output_tokens_per_second":999}
	]}}}}`), &report); err != nil {
		t.Fatal(err)
	}
	d := report.Dashboard("24h", period.Span{From: 1, To: 10}, nil)
	if m := d.Rankings.Models[0]; m.Model != "alpha" || m.Requests != 4 || m.Cost != "5" || m.SpeedSamples != 0 || m.OutputTokensPerSecond != nil || d.ModelRoutes != nil {
		t.Fatalf("distribution supplied a speed without log samples: %+v", m)
	}
	d.ApplySamples([]Sample{{Model: "alpha", OutputTokens: "2", DurationMS: 500}})
	raw, err := json.Marshal(d.Rankings.Models)
	if err != nil {
		t.Fatal(err)
	}
	var rows []map[string]any
	if err := json.Unmarshal(raw, &rows); err != nil || len(rows) != 1 ||
		rows[0]["model"] != "alpha" || rows[0]["estimated_cost_nano_usd"] != "5" ||
		rows[0]["output_tokens_per_second"] != 4.0 || rows[0]["speed_samples"] != 1.0 {
		t.Errorf("model projection: %s, %v", raw, err)
	}
}

func TestModelRankingPreservesAbsentAndEmptyLists(t *testing.T) {
	for _, value := range []string{"null", "[]"} {
		var r Report
		if err := json.Unmarshal([]byte(`{"distributions":{"model":{"requests":{"items":`+value+`}}}}`), &r); err != nil {
			t.Fatal(err)
		}
		d := r.Dashboard("today", period.Span{}, nil)
		raw, err := json.Marshal(d.Rankings.Models)
		if err != nil || string(raw) != value {
			t.Errorf("got %s, want %s: %v", raw, value, err)
		}
	}
}

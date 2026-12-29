package fingerprint

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	lmfpd "github.com/Ikaleio/dubias/sdk/go"

	"gpt-load-monitor/internal/detection"
)

func floatPtr(v float64) *float64 { return &v }

func scoredResult(model, name string, prob float64) *lmfpd.DetectResult {
	return &lmfpd.DetectResult{
		Samples: []lmfpd.Sample{
			{State: "complete"},
			{State: "complete"},
			{State: "complete"},
		},
		Analysis: &lmfpd.Analysis{
			Decision:             "scored",
			Prediction:           model,
			PredictionName:       name,
			FamilyPredictionName: "Family",
			Probability:          floatPtr(prob),
			UsedOutputs:          3,
			Results: []lmfpd.AnalysisResult{
				{Model: model, DisplayName: name, Score: 3.5, Probability: floatPtr(prob)},
				{Model: "alt-1", DisplayName: "Alt 1", Score: 2.1, Probability: floatPtr(0.1)},
				{Model: "alt-2", DisplayName: "Alt 2", Score: 1.5, Probability: floatPtr(0.05)},
			},
		},
	}
}

func TestBankLocation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	if got := New(path, "", "").cacheFile; got != filepath.Join(dir, "lmfpd-data.bin") {
		t.Fatalf("bank cache=%q", got)
	}
	if got := New(path, "custom.bin", "").cacheFile; got != "custom.bin" {
		t.Fatalf("explicit cache=%q", got)
	}
	if got := New(path, "", dir); got.dataDir != dir || got.cacheFile != "" {
		t.Fatal("offline bank must not select the remote cache")
	}
	if got := New("", "", "").cacheFile; got != filepath.Join(os.TempDir(), "lmfpd-data.bin") {
		t.Fatalf("memory-only bank=%q", got)
	}
}

func TestProbeConfig(t *testing.T) {
	for _, api := range []lmfpd.API{lmfpd.APIResponses, lmfpd.APIChatCompletions, lmfpd.APIMessages, lmfpd.APIGemini} {
		req := detection.Request{BaseURL: "https://example.test", APIKey: "ephemeral", Model: "alias", API: string(api)}
		got := probeConfig(req)
		if got.Model != req.Model || got.APIKey != req.APIKey || got.API != api || got.BaseURL != req.BaseURL || got.ServiceTier != "default" || got.Timeout != 120*time.Second || got.Count != 3 || got.Parallel != 3 {
			t.Errorf("incorrect probe configuration for %s", api)
		}
	}
}

func TestProjectProbe(t *testing.T) {
	raw := scoredResult("model", "display", .9)
	raw.Analysis.Results = append(raw.Analysis.Results, lmfpd.AnalysisResult{Model: "omitted"})
	raw.Samples[0].Text = "private"
	raw.Samples[0].RawText = "secret"
	res := project(raw)
	if res.Decision != "scored" || res.UsableSamples != 3 || res.TotalSamples != 3 || len(res.Candidates) != 3 || res.Candidates[1].Model != "alt-1" || res.FamilyName != "Family" || res.Failure() != "" {
		t.Fatalf("projection: %+v", res)
	}
	*raw.Analysis.Probability = 0
	*raw.Analysis.Results[0].Probability = 0
	if *res.Probability != .9 || *res.Candidates[0].Probability != .9 {
		t.Fatal("result aliases mutable SDK data")
	}
	b, err := json.Marshal(res)
	if err != nil || strings.Contains(string(b), "secret") || strings.Contains(string(b), "private") || strings.Contains(string(b), "omitted") {
		t.Fatalf("exposed raw data: %s err=%v", b, err)
	}
	for _, decision := range []string{"not_model", "unscorable"} {
		raw.Analysis.Decision = decision
		if got := project(raw); got.Failure() == "" {
			t.Errorf("missing reason for %s", decision)
		}
		raw.Analysis.Evidence.Reason = " evidence "
		if got := project(raw); got.Failure() != "evidence" {
			t.Errorf("ignored evidence for %s", decision)
		}
		msg := " more specific "
		raw.Error = &msg
		if got := project(raw); got.Failure() != "more specific" {
			t.Errorf("ignored SDK error for %s", decision)
		}
		raw.Error = nil
		raw.Analysis.Evidence.Reason = ""
	}
	raw.Analysis = nil
	raw.Samples[0].State = "truncated"
	if got := project(raw); got.Failure() == "" || got.UsableSamples != 2 || got.TotalSamples != 3 {
		t.Fatalf("no analysis: %+v", got)
	}
	if got := project(nil); got.Failure() == "" {
		t.Fatal("missing result not reported")
	}
}

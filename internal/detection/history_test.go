package detection

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRecordCompatibility(t *testing.T) {
	const raw = `{"id":"r1","model_id":"alias","decision":"scored","prediction":"m1","candidates":[{"model":"m1","probability":0.8}],"finished_at_ms":100}`
	var rec Record
	if err := json.Unmarshal([]byte(raw), &rec); err != nil {
		t.Fatal(err)
	}
	if rec.ID != "r1" || rec.Prediction != "m1" || len(rec.Candidates) != 1 || *rec.Candidates[0].Probability != .8 {
		t.Fatalf("record=%+v", rec)
	}
	history := History{rec}.WithRecord(Record{ModelID: "alias", Result: Result{Decision: "scored", Prediction: "m2"}})
	b, err := json.Marshal(history[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"previous_prediction":"m1"`) || !strings.Contains(string(b), `"prediction":"m2"`) || strings.Contains(string(b), "Result") {
		t.Fatalf("unexpected schema: %s", b)
	}
	copy := history.Clone()
	*copy[1].Candidates[0].Probability = 1
	if *history[1].Candidates[0].Probability != .8 {
		t.Fatal("history clone shares a probability")
	}
}

func TestProbeSecretsStayOutOfJSON(t *testing.T) {
	req := Request{APIKey: "fake-credential"}
	result := Result{Error: "contains fake-credential", Candidates: []Candidate{{Model: req.APIKey, DisplayName: req.APIKey, FamilyName: req.APIKey}}}
	result.Redact(req.APIKey)
	raw, err := json.Marshal([]any{req, result})
	if err != nil || strings.Contains(string(raw), req.APIKey) {
		t.Fatal("request or reflected result exposed the key")
	}
}

func TestLastRunAtUsesLegacyStartOnlyWhenFinishIsAbsent(t *testing.T) {
	for _, tc := range []struct {
		history History
		want    int64
	}{
		{nil, 0}, {History{{StartedAt: 123}}, 123},
		{History{{StartedAt: 123, FinishedAt: 456}, {FinishedAt: 789}}, 456},
		{History{{StartedAt: -1}}, 0},
	} {
		got := tc.history.LastRunAt()
		if tc.want == 0 && !got.IsZero() || tc.want != 0 && got.UnixMilli() != tc.want {
			t.Errorf("last run %v want %d", got, tc.want)
		}
	}
}

func TestOnlyFailedDecisionsReportProbeErrors(t *testing.T) {
	for _, decision := range []string{"scored", "partial", "error", "unscorable", "not_model"} {
		r := Result{Decision: decision, Error: "diagnostic"}
		want := "diagnostic"
		if decision == "scored" || decision == "partial" {
			want = ""
		}
		if got := r.Failure(); got != want {
			t.Errorf("%s: got %q, want %q", decision, got, want)
		}
	}
}

package detection

import (
	"strings"
	"time"
)

type Candidate struct {
	Model       string   `json:"model"`
	DisplayName string   `json:"display_name"`
	FamilyName  string   `json:"family_name,omitempty"`
	Score       float64  `json:"score"`
	Probability *float64 `json:"probability,omitempty"`
}

// Request is ephemeral. It must never be embedded in a record or a status.
type Request struct {
	BaseURL string
	APIKey  string `json:"-"`
	Model   string
	API     string
}

type Result struct {
	Decision       string      `json:"decision"`
	Prediction     string      `json:"prediction,omitempty"`
	PredictionName string      `json:"prediction_name,omitempty"`
	FamilyName     string      `json:"family_name,omitempty"`
	Probability    *float64    `json:"probability,omitempty"`
	Candidates     []Candidate `json:"candidates,omitempty"`
	UsableSamples  int         `json:"usable_samples"`
	TotalSamples   int         `json:"total_samples"`
	Error          string      `json:"error,omitempty"`
}

type Record struct {
	ID       string `json:"id"`
	Trigger  string `json:"trigger"`
	ModelID  string `json:"model_id"`
	Protocol string `json:"protocol"`
	Result
	StartedAt              int64  `json:"started_at_ms"`
	FinishedAt             int64  `json:"finished_at_ms"`
	DurationMS             int64  `json:"duration_ms"`
	Drifted                bool   `json:"drifted,omitempty"`
	PreviousPrediction     string `json:"previous_prediction,omitempty"`
	PreviousPredictionName string `json:"previous_prediction_name,omitempty"`
}

func (r Result) Failure() string {
	switch r.Decision {
	case "error", "unscorable", "not_model":
		return r.Error
	}
	return ""
}

// A probe can return error text or metadata originating from the external
// service. Never let a reflected credential reach status or history.
func (rec *Result) Redact(secret string) {
	clean := func(value string) string { return strings.ReplaceAll(value, secret, "[redacted]") }
	rec.Error = clean(rec.Error)
	rec.Decision = clean(rec.Decision)
	rec.Prediction = clean(rec.Prediction)
	rec.PredictionName = clean(rec.PredictionName)
	rec.FamilyName = clean(rec.FamilyName)
	for i := range rec.Candidates {
		c := &rec.Candidates[i]
		c.Model = clean(c.Model)
		c.DisplayName = clean(c.DisplayName)
		c.FamilyName = clean(c.FamilyName)
	}
}

func (rec Record) Clone() Record {
	if rec.Probability != nil {
		p := *rec.Probability
		rec.Probability = &p
	}
	if len(rec.Candidates) > 0 {
		candidates := make([]Candidate, len(rec.Candidates))
		for i, c := range rec.Candidates {
			if c.Probability != nil {
				p := *c.Probability
				c.Probability = &p
			}
			candidates[i] = c
		}
		rec.Candidates = candidates
	}
	return rec
}

type History []Record

func (history History) Clone() History {
	out := make([]Record, len(history))
	for i, rec := range history {
		out[i] = rec.Clone()
	}
	return out
}

// WithRecord compares only the latest scored prediction for this target.
// A new slice keeps published history immutable during a file commit.
func (history History) WithRecord(rec Record) History {
	rec = rec.Clone()
	if rec.Decision == "scored" && rec.Prediction != "" {
		for _, prev := range history {
			if prev.ModelID == rec.ModelID && prev.Decision == "scored" && prev.Prediction != "" {
				if prev.Prediction != rec.Prediction {
					rec.Drifted = true
					rec.PreviousPrediction = prev.Prediction
					rec.PreviousPredictionName = prev.PredictionName
				}
				break
			}
		}
	}
	n := min(len(history), MaxHistory-1)
	next := make(History, n+1)
	next[0] = rec
	copy(next[1:], history[:n])
	return next
}

// LastRunAt resumes older records that only included the start time.
func (history History) LastRunAt() time.Time {
	if len(history) == 0 {
		return time.Time{}
	}
	ms := history[0].FinishedAt
	if ms == 0 {
		ms = history[0].StartedAt
	}
	if ms <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms)
}

package fingerprint

import (
	"context"
	"errors"
	"log"
	"strings"
	"sync"
	"time"

	lmfpd "github.com/Ikaleio/dubias/sdk/go"

	"gpt-load-monitor/internal/detection"
)

const bankTTL = 24 * time.Hour

type Loader struct {
	mu        sync.Mutex
	detector  *lmfpd.Detector
	loadedAt  time.Time
	cacheFile string
	dataDir   string
}

func New(cacheFile, dataDir string) *Loader {
	return &Loader{cacheFile: cacheFile, dataDir: dataDir}
}

func (l *Loader) load(ctx context.Context) (*lmfpd.Detector, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.detector != nil && (l.dataDir != "" || time.Since(l.loadedAt) < bankTTL) {
		return l.detector, nil
	}
	opts := lmfpd.LoadOptions{TTL: bankTTL}
	if l.dataDir != "" {
		opts.Sources = []string{l.dataDir}
	} else {
		opts.Cache = l.cacheFile
	}
	det, err := lmfpd.Load(ctx, opts)
	if err != nil {
		if l.detector != nil {
			log.Printf("GPT-Load model detect bank refresh failed, reusing cached bank: %v", err)
			return l.detector, nil
		}
		return nil, err
	}
	l.detector = det
	l.loadedAt = time.Now()
	return det, nil
}

type Probe func(context.Context, detection.Request) (detection.Result, string, error)

// Prepare acquires the bank before the monitor enables an AccessKey.
// Bank locations and SDK diagnostics belong only in the server log.
func (l *Loader) Prepare(ctx context.Context) (Probe, error) {
	det, err := l.load(ctx)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		log.Printf("GPT-Load model detect bank load: %v", err)
		return nil, errors.New("加载模型指纹库失败，请检查指纹库配置和服务端日志。")
	}
	return func(ctx context.Context, req detection.Request) (detection.Result, string, error) {
		res, err := det.Detect(ctx, probeConfig(req))
		if err != nil {
			return detection.Result{}, det.BuiltAt(), err
		}
		return project(res), det.BuiltAt(), nil
	}, nil
}

func probeConfig(req detection.Request) lmfpd.DetectConfig {
	return lmfpd.DetectConfig{
		BaseURL: req.BaseURL, APIKey: req.APIKey, Model: req.Model, API: lmfpd.API(req.API),
		ServiceTier: "default", Count: 3, Parallel: 3, Timeout: 120 * time.Second,
	}
}

// Only project fields that are safe and useful to the monitor. Prompts and
// raw sample texts never enter persisted detection history.
func project(res *lmfpd.DetectResult) detection.Result {
	rec := detection.Result{Decision: "error"}
	if res == nil {
		rec.Error = "检测未返回结果。"
		return rec
	}
	rec.TotalSamples = len(res.Samples)
	if res.Analysis == nil {
		usable := 0
		for _, sample := range res.Samples {
			if sample.State == "complete" {
				usable++
			}
		}
		rec.UsableSamples = usable
		if res.Error != nil && strings.TrimSpace(*res.Error) != "" {
			rec.Error = strings.TrimSpace(*res.Error)
		} else {
			rec.Error = "检测未能生成有效指纹分析。"
		}
		return rec
	}

	analysis := res.Analysis
	rec.Decision = analysis.Decision
	rec.UsableSamples = analysis.UsedOutputs
	rec.Prediction = analysis.Prediction
	rec.PredictionName = analysis.PredictionName
	rec.FamilyName = analysis.FamilyPredictionName
	if analysis.Probability != nil {
		p := *analysis.Probability
		rec.Probability = &p
	}
	limit := min(len(analysis.Results), 3)
	if limit > 0 {
		candidates := make([]detection.Candidate, 0, limit)
		for _, item := range analysis.Results[:limit] {
			cand := detection.Candidate{
				Model:       item.Model,
				DisplayName: item.DisplayName,
				FamilyName:  item.FamilyName,
				Score:       item.Score,
			}
			if item.Probability != nil {
				p := *item.Probability
				cand.Probability = &p
			}
			candidates = append(candidates, cand)
		}
		rec.Candidates = candidates
	}
	if rec.Decision == "unscorable" || rec.Decision == "not_model" {
		switch {
		case res.Error != nil && strings.TrimSpace(*res.Error) != "":
			rec.Error = strings.TrimSpace(*res.Error)
		case strings.TrimSpace(analysis.Evidence.Reason) != "":
			rec.Error = strings.TrimSpace(analysis.Evidence.Reason)
		case rec.Decision == "not_model":
			rec.Error = "回复特征不符合模型随机序列，无法识别。"
		default:
			rec.Error = "样本不足或无法完成指纹打分。"
		}
	}
	return rec
}

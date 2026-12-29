package fastmode

import (
	"errors"
	"math"
	"strings"

	"gpt-load-monitor/internal/subscription"
)

const (
	defaultThresholdUSD = 100.0
	MaxThresholdUSD     = 1e9
	Auto                = "auto"
	ResetCredits        = "reset_credits"
	AlwaysOn            = "always_on"
	AlwaysOff           = "always_off"
	On                  = "on"
	Off                 = "off"
	Partial             = "partial"
	Unknown             = "unknown"
)

type Config struct {
	Mode                 string  `json:"mode"`
	ThresholdUSD         float64 `json:"threshold_usd"`
	ResetCreditThreshold int64   `json:"reset_credit_threshold"`
}

func DefaultConfig() Config {
	return Config{
		Mode:                 Auto,
		ThresholdUSD:         defaultThresholdUSD,
		ResetCreditThreshold: 1,
	}
}

func Validate(cfg Config) (Config, error) {
	mode := strings.TrimSpace(cfg.Mode)
	switch mode {
	case Auto, ResetCredits, AlwaysOn, AlwaysOff:
	default:
		//lint:ignore ST1005 Fast is the product feature's name in this public error.
		return Config{}, errors.New("Fast 模式策略仅支持安全额度自动、重置卡自动、始终开启或始终关闭。")
	}
	if cfg.ResetCreditThreshold < 1 {
		return Config{}, errors.New("重置卡数量临界值必须为正整数。")
	}
	scaled := cfg.ThresholdUSD * 100
	rounded := math.Round(scaled)
	if math.IsNaN(cfg.ThresholdUSD) || cfg.ThresholdUSD < 0 || cfg.ThresholdUSD > MaxThresholdUSD || math.Abs(scaled-rounded) > 1e-6 {
		return Config{}, errors.New("安全额度临界值必须为不小于 0 且最多两位小数的美元数值。")
	}
	// Canonicalize a negative zero before serializing the validated value.
	normalized := max(0.0, rounded/100)
	cfg.Mode = mode
	cfg.ThresholdUSD = normalized
	return cfg, nil
}

// Decide distinguishes an unknown or equal safety threshold (keep the
// current setting) from an explicit decision to turn acceleration off.
func (cfg Config) Decide(totals subscription.Totals) (enable, change bool) {
	switch cfg.Mode {
	case AlwaysOn:
		return true, true
	case AlwaysOff:
		return false, true
	case Auto:
		total := totals.TotalSafeUSD
		if total == nil || *total == cfg.ThresholdUSD {
			return false, false
		}
		return *total > cfg.ThresholdUSD, true
	case ResetCredits:
		count := totals.TotalResetCredits
		if count == nil {
			return false, false
		}
		return *count >= cfg.ResetCreditThreshold, true
	}
	return false, false
}

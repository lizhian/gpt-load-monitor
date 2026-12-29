package detection

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"gpt-load-monitor/internal/period"
)

const (
	DefaultIntervalMinutes = 30
	MinIntervalMinutes     = 1
	MaxIntervalMinutes     = 10080
	MaxModelIDLen          = 200
	MaxHistory             = 30
	windowStartHour        = 8
	windowEndHour          = 21
)

const (
	ProtocolAuto            = "auto"
	ProtocolResponses       = "responses"
	ProtocolChatCompletions = "chat_completions"
	ProtocolMessages        = "messages"
	ProtocolGemini          = "gemini"
)

type Config struct {
	Enabled         bool   `json:"enabled"`
	ModelID         string `json:"model_id"`
	IntervalMinutes int    `json:"interval_minutes"`
	Protocol        string `json:"protocol"`
}

func DefaultConfig() Config {
	return Config{
		Enabled:         false,
		ModelID:         "",
		IntervalMinutes: DefaultIntervalMinutes,
		Protocol:        ProtocolAuto,
	}
}

func Validate(cfg Config) (Config, error) {
	cfg.ModelID = strings.TrimSpace(cfg.ModelID)
	cfg.Protocol = strings.TrimSpace(cfg.Protocol)
	if utf8.RuneCountInString(cfg.ModelID) > MaxModelIDLen {
		return Config{}, fmt.Errorf("模型 ID 长度不能超过 %d 个字符。", MaxModelIDLen)
	}
	for _, r := range cfg.ModelID {
		if unicode.IsControl(r) {
			return Config{}, errors.New("模型 ID 不能包含控制字符。")
		}
	}
	if cfg.Enabled && cfg.ModelID == "" {
		return Config{}, errors.New("启用模型检测前请先输入需要检测的模型 ID。")
	}
	if cfg.IntervalMinutes < MinIntervalMinutes || cfg.IntervalMinutes > MaxIntervalMinutes {
		return Config{}, fmt.Errorf("检测间隔须为 %d 到 %d 分钟的整数。", MinIntervalMinutes, MaxIntervalMinutes)
	}
	switch cfg.Protocol {
	case ProtocolAuto, ProtocolResponses, ProtocolChatCompletions, ProtocolMessages, ProtocolGemini:
	default:
		return Config{}, errors.New("请选择有效的检测协议。")
	}
	return cfg, nil
}

func ResolveProtocol(protocol, modelID string) string {
	if protocol != ProtocolAuto {
		return protocol
	}
	lower := strings.ToLower(modelID)
	switch {
	case strings.Contains(lower, "claude"):
		return ProtocolMessages
	case strings.Contains(lower, "gemini"):
		return ProtocolGemini
	default:
		return ProtocolResponses
	}
}

func WindowText() string {
	return fmt.Sprintf("北京时间 %02d:00–%02d:00", windowStartHour, windowEndHour)
}

func InWindow(t time.Time) bool {
	hour := t.In(period.Beijing).Hour()
	return hour >= windowStartHour && hour < windowEndHour
}

func clampToWindow(t time.Time) time.Time {
	local := t.In(period.Beijing)
	if local.Hour() < windowStartHour {
		return time.Date(local.Year(), local.Month(), local.Day(), windowStartHour, 0, 0, 0, period.Beijing)
	}
	if local.Hour() >= windowEndHour {
		nextDay := local.AddDate(0, 0, 1)
		return time.Date(nextDay.Year(), nextDay.Month(), nextDay.Day(), windowStartHour, 0, 0, 0, period.Beijing)
	}
	return local
}

func NextTime(now, lastRunAt time.Time, interval time.Duration) time.Time {
	due := now
	if !lastRunAt.IsZero() {
		candidate := lastRunAt.Add(interval)
		if candidate.After(now) {
			due = candidate
		}
	}
	return clampToWindow(due)
}

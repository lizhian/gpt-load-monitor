package subscription

import (
	"errors"
	"fmt"
	"math"
	"time"
)

const (
	MaxCreditMinutes = int(math.MaxInt64 / time.Minute)
	MaxCreditPercent = 99
)

const (
	CreditManual = "manual"
	CreditQuota  = "quota"
	CreditExpiry = "expiry"
	CreditEither = "either"

	WeeklyWindow   = "weekly"
	FiveHourWindow = "five_hour"
	BothWindows    = "both"
)

type CreditPolicy struct {
	Mode                    string `json:"mode"`
	Percent                 int    `json:"percent"`
	Window                  string `json:"window"`
	Minutes                 int    `json:"minutes"`
	WeeklyResetGuardMinutes int    `json:"weekly_reset_guard_minutes"`
}

func DefaultCreditPolicy() CreditPolicy {
	return CreditPolicy{Mode: CreditManual, Percent: 1, Window: WeeklyWindow, Minutes: 10, WeeklyResetGuardMinutes: 180}
}

func (p CreditPolicy) Validate() error {
	switch p.Mode {
	case CreditManual, CreditQuota, CreditExpiry, CreditEither:
	default:
		return errors.New("请选择有效的重置卡使用策略。")
	}
	if p.Percent < 0 || p.Percent > MaxCreditPercent {
		return fmt.Errorf("窗口剩余百分比须为 0 到 %d 的整数。", MaxCreditPercent)
	}
	switch p.Window {
	case WeeklyWindow, FiveHourWindow, BothWindows:
	default:
		return errors.New("请选择周窗口、5 小时窗口或两者。")
	}
	if p.WeeklyResetGuardMinutes < 0 || p.WeeklyResetGuardMinutes > MaxCreditMinutes {
		return fmt.Errorf("周额度重置前停用时间须为 0 到 %d 分钟。", MaxCreditMinutes)
	}
	if p.Minutes < 1 || p.Minutes > MaxCreditMinutes {
		return fmt.Errorf("到期时间须为 1 到 %d 分钟。", MaxCreditMinutes)
	}
	return nil
}

func isResetCreditWeeklyWindow(w CredentialWindow) bool {
	return w.Seconds == WeekSeconds || (w.Seconds == 0 && w.LabelKey == "weekly")
}

// Trigger returns the stable operation identity. Expiry takes priority and
// is independent of the weekly quota guard. Only fresh observations can
// authorize a new redemption.
func (p CreditPolicy) Trigger(obs *CredentialObservation, now time.Time) string {
	if obs == nil || obs.State != "fresh" || obs.LastErrorCode != "" || obs.Snapshot == nil ||
		obs.Snapshot.ResetCreditsAvailable == nil || *obs.Snapshot.ResetCreditsAvailable <= 0 {
		return ""
	}
	if p.Mode == CreditExpiry || p.Mode == CreditEither {
		if expires := nearestExpiry(obs.Snapshot.ResetCredits, now.UnixMilli()); expires != 0 && expires <= now.Add(time.Duration(p.Minutes)*time.Minute).UnixMilli() {
			return fmt.Sprintf("expiry:%d", expires)
		}
	}
	if p.Mode != CreditQuota && p.Mode != CreditEither {
		return ""
	}
	windows := obs.Snapshot.Windows
	// Check all weekly resets before allowing a five-hour window to trigger.
	if p.weeklyResetNear(windows, now) {
		return ""
	}
	for _, w := range windows {
		if w.Scope != "account" || w.Remaining == nil || w.Unit != "percent" || *w.Remaining > float64(p.Percent) {
			continue
		}
		var period string
		switch {
		case isResetCreditWeeklyWindow(w):
			period = WeeklyWindow
		case w.Seconds == 5*3600 || (w.Seconds == 0 && w.LabelKey == "session"):
			period = FiveHourWindow
		default:
			continue
		}
		if p.Window != BothWindows && p.Window != period {
			continue
		}
		var reset int64
		if w.ResetAt != nil {
			reset = *w.ResetAt
			if reset <= now.UnixMilli() {
				continue
			}
		}
		return fmt.Sprintf("quota:%s:%d", period, reset)
	}
	return ""
}

func nearestExpiry(credits []ResetCredit, now int64) int64 {
	var nearest int64
	for _, credit := range credits {
		if at := credit.ExpiresAtMS; at != nil && *at > now && (nearest == 0 || *at < nearest) {
			nearest = *at
		}
	}
	return nearest
}

func (p CreditPolicy) weeklyResetNear(windows []CredentialWindow, now time.Time) bool {
	if p.WeeklyResetGuardMinutes == 0 {
		return false
	}
	cutoff := now.Add(time.Duration(p.WeeklyResetGuardMinutes) * time.Minute).UnixMilli()
	for _, w := range windows {
		if w.Scope == "account" && w.Unit == "percent" && isResetCreditWeeklyWindow(w) &&
			w.ResetAt != nil && *w.ResetAt > now.UnixMilli() && *w.ResetAt <= cutoff {
			return true
		}
	}
	return false
}

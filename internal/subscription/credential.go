package subscription

import (
	"cmp"
	"strings"
)

type AccountKey struct {
	channel      string
	email        string
	credentialID int64
}

type Group struct {
	ID             int64    `json:"id"`
	ChannelID      string   `json:"channel_id"`
	ChannelName    string   `json:"channel_name"`
	ConnectionType string   `json:"connection_type"`
	Enabled        bool     `json:"enabled"`
	ModelNames     []string `json:"model_names"`
}

func (g Group) IsSubscription() bool {
	return g.ID > 0 && strings.EqualFold(strings.TrimSpace(g.ConnectionType), "subscription")
}

// Reset credits require a real supported channel ID; a display name is not
// sufficient even though it can be used as a fallback for cost attribution.
func (g Group) CanUseResetCredits() bool {
	channel := strings.ToLower(strings.TrimSpace(g.ChannelID))
	return g.IsSubscription() && g.Enabled && (channel == "codex" || channel == "claude")
}

func (g Group) AccountKey(cred Credential) AccountKey {
	channel := cmp.Or(strings.TrimSpace(g.ChannelID), strings.TrimSpace(g.ChannelName))
	channelKey := strings.ToLower(channel)
	email := strings.ToLower(strings.TrimSpace(cred.Account.Email))
	if email == "" && cred.Observation != nil && cred.Observation.Snapshot != nil && cred.Observation.Snapshot.Account != nil {
		email = strings.ToLower(strings.TrimSpace(cred.Observation.Snapshot.Account.Email))
	}
	if email != "" {
		return AccountKey{channel: channelKey, email: email}
	}
	return AccountKey{channel: channelKey, credentialID: cred.ID}
}

func (c Credential) active() bool {
	status := cmp.Or(strings.TrimSpace(c.ConfiguredStatus), strings.TrimSpace(c.EffectiveStatus))
	return strings.ToLower(status) != "disabled"
}

func (c Credential) Ready() bool {
	return c.active() && strings.EqualFold(strings.TrimSpace(c.AuthState), "ready")
}

func (c Credential) currentWeight() *int {
	return copyValue(cmp.Or(c.WeightManual, c.Weight))
}

type Credential struct {
	ID               int64  `json:"credential_id"`
	Name             string `json:"name"`
	ConfiguredStatus string `json:"configured_status"`
	AuthState        string `json:"auth_state"`
	EffectiveStatus  string `json:"effective_status"`
	Weight           *int   `json:"weight"`
	WeightManual     *int   `json:"weight_manual"`
	Account          struct {
		Email     string `json:"email"`
		EmailMask string `json:"email_mask"`
	} `json:"account"`
	Observation *CredentialObservation `json:"observation"`
}

type ResetCredit struct {
	ExpiresAtMS *int64 `json:"expires_at_ms,omitempty"`
}

type PlanSummary struct {
	Name string `json:"name"`
}

// LabelKey is a legacy input hint for reset-credit eligibility. It does
// not belong to the public account snapshot.
type CredentialWindow struct {
	WindowReading
	LabelKey string `json:"label_key"`
}

type CredentialObservation struct {
	LastAttemptAt *int64              `json:"last_attempt_at_ms"`
	LastErrorCode string              `json:"last_error_code"`
	State         string              `json:"state"`
	ObservedAt    int64               `json:"observed_at_ms"`
	Snapshot      *CredentialSnapshot `json:"snapshot"`
}

type CredentialSnapshot struct {
	Plan    *PlanSummary `json:"plan_summary"`
	Account *struct {
		Email string `json:"email"`
	} `json:"account_summary"`
	Windows               []CredentialWindow `json:"quota_windows"`
	ResetCreditsAvailable *int64             `json:"reset_credits_available"`
	ResetCredits          []ResetCredit      `json:"reset_credits"`
}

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
	return strings.EqualFold(strings.TrimSpace(g.ConnectionType), "subscription")
}

// Reset credits require a real supported channel ID; a display name is not
// sufficient even though it can be used as a fallback for cost attribution.
func (g Group) CanUseResetCredits() bool {
	channel := strings.ToLower(strings.TrimSpace(g.ChannelID))
	return g.IsSubscription() && g.Enabled && (channel == "codex" || channel == "claude")
}

func (g Group) channelKey() string {
	return strings.ToLower(cmp.Or(strings.TrimSpace(g.ChannelID), strings.TrimSpace(g.ChannelName)))
}

func (g Group) emailKey(email string) (AccountKey, bool) {
	email = strings.TrimSpace(email)
	if email == "" {
		return AccountKey{}, false
	}
	return AccountKey{channel: g.channelKey(), email: strings.ToLower(email)}, true
}

func (g Group) AccountKey(cred Credential) AccountKey {
	if key, ok := g.emailKey(cred.Account.Email); ok {
		return key
	}
	if key, ok := g.ObservedAccount(cred.Observation); ok {
		return key
	}
	return AccountKey{channel: g.channelKey(), credentialID: cred.ID}
}

// A refresh can reveal a shared account. An observation without an email
// provides no evidence that two previously distinct accounts are the same.
func (g Group) ObservedAccount(obs *CredentialObservation) (AccountKey, bool) {
	if obs == nil || obs.Snapshot == nil || obs.Snapshot.Account == nil {
		return AccountKey{}, false
	}
	return g.emailKey(obs.Snapshot.Account.Email)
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

func (obs *CredentialObservation) Fresh() bool {
	return obs != nil && obs.State == "fresh" && obs.LastErrorCode == "" && obs.Snapshot != nil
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

// Package subscription aggregates credentials, prices account windows and plans group weights.
package subscription

import (
	"cmp"
	"slices"
	"strings"
)

// GroupCredentials contains one complete inventory with positive IDs unique
// within this group. The management adapter checks them across all pages.
type GroupCredentials struct {
	Group      Group
	ObservedAt int64
	Items      []Credential
}

// Snapshot exposes only safe dashboard fields. Account membership and IDs
// used for billing never enter JSON.
type Snapshot struct {
	ObservedAt int64     `json:"observed_at_ms"`
	Items      []Account `json:"items"`
}

type Account struct {
	credentialIDs       []int64
	members             []membership
	ChannelName         string            `json:"channel_name"`
	GroupCount          int               `json:"group_count"`
	AvailableGroupCount int               `json:"available_group_count"`
	Credential          DisplayCredential `json:"credential"`
}

type DisplayCredential struct {
	ID              int64        `json:"credential_id"`
	DisplayName     string       `json:"display_name,omitempty"`
	EffectiveStatus string       `json:"effective_status"`
	Weight          *int         `json:"weight,omitempty"`
	WeightMin       *int         `json:"weight_min,omitempty"`
	WeightMax       *int         `json:"weight_max,omitempty"`
	Observation     *Observation `json:"observation,omitempty"`
}

func maskSubscriptionName(name string) string {
	chars := []rune(strings.TrimSpace(name))
	switch len(chars) {
	case 0:
		return ""
	case 1:
		return "***"
	case 2:
		return string(chars[0]) + "***"
	default:
		return string(chars[0]) + "***" + string(chars[len(chars)-1])
	}
}

type activeMember struct {
	groupID       int64
	cred          Credential
	currentWeight *int
}

type accountBuilder struct {
	channelName   string
	allIDs        []int64
	seenAllIDs    map[int64]bool
	activeMembers []activeMember
}

type membership struct {
	GroupID       int64
	CredentialID  int64
	CurrentWeight *int
}

// Aggregate keeps all credential IDs for attribution, but only active
// credentials of enabled groups can supply a representative or a weight.
func Aggregate(observedAt int64, groups []GroupCredentials) Snapshot {
	accountsByKey := make(map[AccountKey]*accountBuilder)
	for _, g := range groups {
		observedAt = max(observedAt, g.ObservedAt)
		channelName := cmp.Or(strings.TrimSpace(g.Group.ChannelName), strings.TrimSpace(g.Group.ChannelID))
		for _, cred := range g.Items {
			key := g.Group.AccountKey(cred)
			acc := accountsByKey[key]
			if acc == nil {
				acc = &accountBuilder{channelName: channelName, seenAllIDs: make(map[int64]bool)}
				accountsByKey[key] = acc
			} else if acc.channelName == "" {
				acc.channelName = channelName
			}
			if !acc.seenAllIDs[cred.ID] {
				acc.seenAllIDs[cred.ID] = true
				acc.allIDs = append(acc.allIDs, cred.ID)
			}
			if g.Group.Enabled && cred.active() {
				acc.activeMembers = append(acc.activeMembers, activeMember{
					groupID: g.Group.ID, cred: cred, currentWeight: cred.currentWeight(),
				})
			}
		}
	}
	items := make([]Account, 0, len(accountsByKey))
	for _, acc := range accountsByKey {
		if len(acc.activeMembers) > 0 {
			items = append(items, acc.build())
		}
	}
	slices.SortFunc(items, func(a, b Account) int {
		return cmp.Or(
			cmp.Compare(a.ChannelName, b.ChannelName),
			cmp.Compare(a.Credential.DisplayName, b.Credential.DisplayName),
			cmp.Compare(a.Credential.ID, b.Credential.ID),
		)
	})
	return Snapshot{ObservedAt: observedAt, Items: items}
}

func isCredentialAvailable(effectiveStatus string) bool {
	return strings.EqualFold(strings.TrimSpace(effectiveStatus), "available")
}

func observationObservedAt(obs *CredentialObservation) int64 {
	if obs == nil {
		return 0
	}
	return obs.ObservedAt
}

func (acc *accountBuilder) build() Account {
	rep := acc.activeMembers[0]
	groups := make(map[int64]bool, len(acc.activeMembers))
	availableGroups := make(map[int64]bool, len(acc.activeMembers))
	links := make([]membership, 0, len(acc.activeMembers))

	var minW, maxW int
	hasWeight := false
	for _, m := range acc.activeMembers {
		groups[m.groupID] = true
		if isCredentialAvailable(m.cred.EffectiveStatus) {
			availableGroups[m.groupID] = true
		}
		if m.currentWeight != nil {
			w := *m.currentWeight
			if !hasWeight {
				minW, maxW, hasWeight = w, w, true
			} else {
				minW = min(minW, w)
				maxW = max(maxW, w)
			}
		}
		links = append(links, membership{
			GroupID:       m.groupID,
			CredentialID:  m.cred.ID,
			CurrentWeight: m.currentWeight,
		})
		if betterRepresentative(m, rep) {
			rep = m
		}
	}

	displayName := maskSubscriptionName(rep.cred.Name)
	if displayName == "" {
		displayName = strings.TrimSpace(rep.cred.Account.EmailMask)
	}
	var weightPtr, weightMinPtr, weightMaxPtr *int
	if hasWeight {
		repW := minW
		if rep.currentWeight != nil {
			repW = *rep.currentWeight
		}
		weightPtr = &repW
		if minW != maxW {
			weightMinPtr = &minW
			weightMaxPtr = &maxW
		}
	}

	return Account{
		credentialIDs:       acc.allIDs,
		members:             links,
		ChannelName:         acc.channelName,
		GroupCount:          len(groups),
		AvailableGroupCount: len(availableGroups),
		Credential: DisplayCredential{
			ID:              rep.cred.ID,
			DisplayName:     displayName,
			EffectiveStatus: rep.cred.EffectiveStatus,
			Weight:          weightPtr,
			WeightMin:       weightMinPtr,
			WeightMax:       weightMaxPtr,
			Observation:     sanitizeObservation(rep.cred.Observation),
		},
	}
}

func betterRepresentative(candidate, current activeMember) bool {
	cObs := observationObservedAt(candidate.cred.Observation)
	curObs := observationObservedAt(current.cred.Observation)
	if cObs != curObs {
		return cObs > curObs
	}
	cAvail := isCredentialAvailable(candidate.cred.EffectiveStatus)
	curAvail := isCredentialAvailable(current.cred.EffectiveStatus)
	if cAvail != curAvail {
		return cAvail
	}
	return candidate.cred.ID < current.cred.ID
}

func sanitizeObservation(src *CredentialObservation) *Observation {
	if src == nil {
		return nil
	}
	dst := &Observation{
		State:      src.State,
		ObservedAt: src.ObservedAt,
	}
	if src.Snapshot != nil {
		snap := &ObservedQuota{
			Plan:                  copyValue(src.Snapshot.Plan),
			ResetCreditsAvailable: copyValue(src.Snapshot.ResetCreditsAvailable),
		}
		for _, window := range src.Snapshot.Windows {
			reading := window.WindowReading
			reading.Used = copyValue(reading.Used)
			reading.Limit = copyValue(reading.Limit)
			reading.Remaining = copyValue(reading.Remaining)
			reading.Utilization = copyValue(reading.Utilization)
			reading.ResetAt = copyValue(reading.ResetAt)
			snap.Windows = append(snap.Windows, Window{WindowReading: reading})
		}
		dst.Snapshot = snap
	}
	return dst
}

func copyValue[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

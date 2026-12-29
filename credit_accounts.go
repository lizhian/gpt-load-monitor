package main

import (
	"cmp"
	"slices"
	"time"

	"gpt-load-monitor/internal/subscription"
)

// The upstream operation is bound to both IDs, even when the account's
// email or representative changes between observations.
type creditTarget struct {
	groupID, credentialID int64
}

type creditMember struct {
	group subscription.Group
	cred  subscription.Credential
}

func (m creditMember) target() creditTarget {
	return creditTarget{m.group.ID, m.cred.ID}
}

// Account keys group siblings. A stable target connects old and new keys
// for the lifetime of an unresolved operation or cooldown.
type creditIdentity struct {
	account subscription.AccountKey
	target  creditTarget
}

type creditAccount struct {
	identities []creditIdentity
	members    []creditMember // only enabled and ready members
	cooling    bool
	pending    bool
	submitted  bool
}

// A scan owns this index. Only identity evidence survives into a retry,
// never credentials, observations or actions from the previous scan.
type creditAccounts map[creditIdentity]*creditAccount

func (all creditAccounts) link(ids ...creditIdentity) *creditAccount {
	account := all[ids[0]]
	if account == nil {
		account = &creditAccount{identities: []creditIdentity{ids[0]}}
		all[ids[0]] = account
	}
	for _, id := range ids[1:] {
		other := all[id]
		switch {
		case other == account:
			continue
		case other == nil:
			all[id] = account
			account.identities = append(account.identities, id)
		default:
			// Reindex the smaller set so repeated merges stay bounded.
			if len(account.identities) < len(other.identities) {
				account, other = other, account
			}
			for _, alias := range other.identities {
				all[alias] = account
			}
			account.identities = append(account.identities, other.identities...)
			account.members = append(account.members, other.members...)
			account.pending = account.pending || other.pending
			account.cooling = account.cooling || other.cooling
			account.submitted = account.submitted || other.submitted
		}
	}
	return account
}

// Learn identity even when the target is not currently eligible for use.
func (all creditAccounts) add(member creditMember) {
	account := all.link(creditIdentity{target: member.target()}, creditIdentity{account: member.group.AccountKey(member.cred)})
	// Billing uses the primary email. For a possible spend, a fresh
	// observed email also connects the target to its other siblings.
	if member.cred.Observation.Fresh() {
		account = all.observe(member, member.cred.Observation)
	}
	if member.cred.Ready() {
		account.members = append(account.members, member)
	}
}

func (all creditAccounts) observe(member creditMember, fresh *subscription.CredentialObservation) *creditAccount {
	target := creditIdentity{target: member.target()}
	if key, ok := member.group.ObservedAccount(fresh); ok {
		return all.link(target, creditIdentity{account: key})
	}
	return all[target]
}

func compareMembers(a, b creditMember) int {
	return cmp.Or(cmp.Compare(a.group.ID, b.group.ID), cmp.Compare(a.cred.ID, b.cred.ID))
}

func (all creditAccounts) restore(retries map[creditTarget]resetCreditRetry, now time.Time) {
	// Merged attempts share the same immutable identities. Restore each
	// set only once, then apply every member's independent retry state.
	restored := make(map[creditIdentity]bool)
	for _, retry := range retries {
		if !retry.holdsIdentity(now) {
			continue
		}
		first := retry.identities[0]
		if !restored[first] {
			all.link(retry.identities...)
			restored[first] = true
		}
		account := all[first]
		account.cooling = account.cooling || now.Before(retry.cooldownUntil)
		account.pending = account.pending || retry.pendingKey != ""
	}
}

// A cooldown applies even to confirmations. An unresolved operation can
// only use its own target, never the current representative in its place.
func (account *creditAccount) candidate(retries map[creditTarget]resetCreditRetry) (creditMember, bool) {
	if !account.cooling {
		slices.SortFunc(account.members, compareMembers)
		for _, m := range account.members {
			if !account.pending || retries[m.target()].pendingKey != "" {
				return m, true
			}
		}
	}
	return creditMember{}, false
}

// One unfinished account gets one position, even if it splits before
// the next scan. Identity hints only restore order. They do not authorize
// a charge or merge accounts in the new inventory.
type creditBacklog [][]creditIdentity

func (all creditAccounts) unfinished(tail []creditMember) creditBacklog {
	var backlog creditBacklog
	seen := make(map[*creditAccount]bool)
	for _, member := range tail {
		account := all[creditIdentity{target: member.target()}]
		if seen[account] {
			continue
		}
		seen[account] = true
		// Prefer the same subscription after a split. A reassigned
		// credential is only a fallback if that account disappeared.
		aliases := slices.Clone(account.identities)
		key := creditIdentity{account: member.group.AccountKey(member.cred)}
		if i := slices.Index(aliases, key); i > 0 {
			aliases[0], aliases[i] = aliases[i], aliases[0]
		}
		backlog = append(backlog, aliases)
	}
	return backlog
}

func (all creditAccounts) plan(retries map[creditTarget]resetCreditRetry, now time.Time, unfinished creditBacklog) []creditMember {
	all.restore(retries, now)
	var resumed, pending, regular []creditMember
	queued := make(map[*creditAccount]bool)
	for _, aliases := range unfinished {
		for _, id := range aliases {
			account := all[id]
			if account == nil || queued[account] {
				continue
			}
			queued[account] = true
			if m, ok := account.candidate(retries); ok {
				resumed = append(resumed, m)
				break
			}
		}
	}
	for id, account := range all {
		if id != account.identities[0] || queued[account] {
			continue
		}
		m, ok := account.candidate(retries)
		if !ok {
			continue
		}
		if account.pending {
			pending = append(pending, m)
		} else {
			regular = append(regular, m)
		}
	}
	slices.SortFunc(pending, compareMembers)
	slices.SortFunc(regular, compareMembers)
	return slices.Concat(resumed, pending, regular)
}

// A different pending target may have been confirmed this round. Carry
// newly learned identities over to every unresolved sibling as well.
func (all creditAccounts) remember(retries map[creditTarget]resetCreditRetry, now time.Time) {
	for target, retry := range retries {
		if !retry.holdsIdentity(now) {
			// Keep the attempt number for a rejected operation, not its
			// old email addresses or sibling identities.
			retry.identities = nil
			retry.cooldownUntil = time.Time{}
		} else if account := all[creditIdentity{target: target}]; account != nil {
			retry.identities = account.identities
		}
		retries[target] = retry
	}
}

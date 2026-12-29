package gptload

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"gpt-load-monitor/internal/subscription"
)

const (
	credentialPageSize = 100
	maxCredentialPages = 1000
)

type Groups struct {
	ObservedAt int64                `json:"observed_at_ms"`
	Items      []subscription.Group `json:"items"`
}

type credentialsPage struct {
	ObservedAt int64                     `json:"observed_at_ms"`
	Items      []subscription.Credential `json:"items"`
	Pagination struct {
		Page       int `json:"page"`
		TotalItems int `json:"total_items"`
		TotalPages int `json:"total_pages"`
	} `json:"pagination"`
}

func (c *Client) Groups(ctx context.Context) (Groups, error) {
	list, err := get[Groups](ctx, c, "/api/modern/groups")
	if err != nil {
		return Groups{}, err
	}
	if list.Items == nil {
		return Groups{}, errors.New("missing group list")
	}
	ids := make(inventoryIDs, len(list.Items))
	for _, group := range list.Items {
		if !ids.add(group.ID) {
			return Groups{}, errors.New("invalid or duplicate group ID")
		}
	}
	return list, nil
}

// A partial group could change weights and spending decisions. Honor the
// pagination advertised on earlier pages even if a later response omits it.
// Older single-page responses need no pagination metadata.
func (c *Client) GroupCredentials(ctx context.Context, groupID int64) ([]subscription.Credential, int64, error) {
	var all []subscription.Credential
	var observedAtMS int64
	pages, total := 1, 0
	ids := make(inventoryIDs)
	for page := 1; page <= pages; page++ {
		path := fmt.Sprintf("/api/modern/groups/%d/credentials?page=%d&page_size=%d", groupID, page, credentialPageSize)
		resp, err := get[credentialsPage](ctx, c, path)
		if err != nil {
			return nil, 0, err
		}
		if resp.Items == nil {
			return nil, 0, errors.New("missing credential list")
		}
		p := resp.Pagination
		if p.TotalPages > maxCredentialPages {
			return nil, 0, errors.New("credential list exceeds pagination limit")
		}
		pages = max(pages, p.TotalPages)
		total = max(total, p.TotalItems)
		if (p.Page != 0 && p.Page != page) || (pages > 1 && len(resp.Items) == 0) {
			return nil, 0, errors.New("inconsistent credential pagination")
		}
		for _, cred := range resp.Items {
			if !ids.add(cred.ID) {
				return nil, 0, errors.New("invalid or duplicate credential ID in group")
			}
		}
		observedAtMS = max(observedAtMS, resp.ObservedAt)
		all = append(all, resp.Items...)
	}
	if len(all) < total {
		return nil, 0, errors.New("incomplete credential list")
	}
	return all, observedAtMS, nil
}

func (c *Client) UpdateWeight(ctx context.Context, groupID, credentialID int64, weight int) error {
	path := fmt.Sprintf("/api/groups/%d/credentials/%d", groupID, credentialID)
	payload := struct {
		WeightManual int `json:"weight_manual"`
	}{WeightManual: weight}
	return c.put(ctx, path, writeOptions{body: payload})
}

type groupSettings struct {
	Overrides map[string]json.RawMessage `json:"overrides"`
}

func (c *Client) GroupOverrides(ctx context.Context, groupID int64) (map[string]json.RawMessage, error) {
	path := fmt.Sprintf("/api/groups/%d/settings", groupID)
	resp, err := get[groupSettings](ctx, c, path)
	if err != nil {
		return nil, err
	}
	if resp.Overrides == nil {
		return map[string]json.RawMessage{}, nil
	}
	return resp.Overrides, nil
}

// UpdateOverrides skips the write if the initiating policy is replaced
// before a transport slot opens.
func (c *Client) UpdateOverrides(ctx context.Context, groupID int64, overrides map[string]json.RawMessage, superseded <-chan struct{}) error {
	path := fmt.Sprintf("/api/groups/%d/settings", groupID)
	err := c.put(ctx, path, writeOptions{body: groupSettings{Overrides: overrides}, superseded: superseded})
	if err == errSuperseded {
		return nil
	}
	return err
}

func (c *Client) RefreshObservation(ctx context.Context, groupID, credentialID int64) (subscription.CredentialObservation, error) {
	path := fmt.Sprintf("/api/groups/%d/credentials/%d/observation-refresh", groupID, credentialID)
	obs, err := request[*subscription.CredentialObservation](ctx, c, http.MethodPost, path, writeOptions{body: struct{}{}})
	if err != nil {
		return subscription.CredentialObservation{}, err
	}
	if obs == nil {
		return subscription.CredentialObservation{}, errors.New("management API did not return observation data")
	}
	return *obs, nil
}

// CreditKey must stay stable across uncertain responses and restarts.
// Only an explicit rejection changes the attempt for an unchanged trigger.
func CreditKey(groupID, credentialID int64, trigger string, available int64, attempt int) string {
	b := sha256.Sum256([]byte(fmt.Sprintf("%d:%d:%s:%d:%d", groupID, credentialID, trigger, available, attempt)))
	return formatIdempotencyKey([16]byte(b[:16]))
}

func (c *Client) ConsumeResetCredit(ctx context.Context, groupID, credentialID int64, key string) error {
	path := fmt.Sprintf("/api/groups/%d/credentials/%d/reset-credits/consume", groupID, credentialID)
	_, err := request[json.RawMessage](ctx, c, http.MethodPost, path, writeOptions{body: struct{}{}, idempotencyKey: key})
	return err
}

type CreditFailure int

const (
	CreditUncertain CreditFailure = iota
	CreditRejected
	CreditUnauthorized
	CreditNotSent
)

// Legacy deployments can put a business code in any of three fields.
// An uncertain outcome always wins over a conflicting rejection.
func creditFailureSignal(fields ...string) (CreditFailure, bool) {
	rejected := false
	for _, code := range fields {
		code = strings.ToLower(strings.TrimSpace(code))
		// Proxies may add a status or explanatory prose. Preserve an
		// uncertainty marker even there, but require an exact rejection.
		if strings.Contains(code, "reset_credit_outcome_unknown") || strings.Contains(code, "reset_credit_preparation_failed") {
			return CreditUncertain, true
		}
		switch code {
		case "reset_credit_rejected", "reset_credit_unavailable", "credential_reauthorization_required":
			rejected = true
		}
	}
	if rejected {
		return CreditRejected, true
	}
	return CreditUncertain, false
}

// A business code takes precedence over HTTP status: a rejection can be a
// 502, while a 409 can mean that the credential needs reauthorization.
func ClassifyCreditFailure(err error) CreditFailure {
	// In-flight cancellation is wrapped by http.Client and remains uncertain.
	if err == context.Canceled || err == context.DeadlineExceeded {
		return CreditNotSent
	}
	var apiErr *apiError
	if !errors.As(err, &apiErr) {
		return CreditUncertain
	}
	// A string zero is not the protocol's integer success marker, but
	// it is not proof of rejection either.
	for _, field := range []string{apiErr.code, apiErr.errorCode} {
		if n, err := strconv.ParseFloat(strings.TrimSpace(field), 64); err == nil && n == 0 {
			return CreditUncertain
		}
	}
	if outcome, ok := creditFailureSignal(apiErr.errorCode, apiErr.code, apiErr.message); ok {
		return outcome
	}
	switch apiErr.status {
	case http.StatusTooManyRequests, http.StatusConflict:
		return CreditRejected
	case http.StatusUnauthorized, http.StatusForbidden:
		return CreditUnauthorized
	default:
		return CreditUncertain
	}
}

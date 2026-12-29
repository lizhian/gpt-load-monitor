package gptload

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

type AccessKey struct {
	ID      int64  `json:"id"`
	Name    string `json:"name"`
	Status  string `json:"status"`
	Deleted bool   `json:"deleted,omitempty"`
}

func (c *Client) AccessKeys(ctx context.Context) ([]AccessKey, error) {
	keys, err := get[[]AccessKey](ctx, c, "/api/access-keys/options")
	if err != nil {
		return nil, err
	}
	ids := make(inventoryIDs, len(keys))
	for _, key := range keys {
		if !ids.add(key.ID) {
			return nil, errors.New("invalid or duplicate access key ID")
		}
	}
	return keys, nil
}

type modelFilters struct {
	Groups       []int64  `json:"groups"`
	Protocols    []string `json:"protocols"`
	Models       []string `json:"models"`
	AllowedCIDRs []string `json:"allowed_cidrs"`
}

type accessKeyUpdate struct {
	Name    string        `json:"name,omitempty"`
	Status  string        `json:"status"`
	Filters *modelFilters `json:"filters,omitempty"`
}

func restrictTo(modelID string) *modelFilters {
	return &modelFilters{Groups: []int64{}, Protocols: []string{}, Models: []string{modelID}, AllowedCIDRs: []string{}}
}

func (c *Client) CreateDisabledKey(ctx context.Context, name, modelID string) (int64, error) {
	var key [16]byte
	rand.Read(key[:])
	payload := accessKeyUpdate{Name: name, Status: "disabled", Filters: restrictTo(modelID)}
	resp, err := request[struct {
		ID int64 `json:"id"`
	}](ctx, c, http.MethodPost, "/api/access-keys", writeOptions{body: payload, idempotencyKey: formatIdempotencyKey(key)})
	if err != nil {
		return 0, err
	}
	if resp.ID <= 0 {
		return 0, errors.New("management API did not return created access key ID")
	}
	return resp.ID, nil
}

func (c *Client) EnableKeyForModel(ctx context.Context, id int64, modelID string) error {
	return c.put(ctx, fmt.Sprintf("/api/access-keys/%d", id), writeOptions{body: accessKeyUpdate{Status: "active", Filters: restrictTo(modelID)}})
}

func (c *Client) DisableKey(ctx context.Context, id int64) error {
	return c.put(ctx, fmt.Sprintf("/api/access-keys/%d", id), writeOptions{body: accessKeyUpdate{Status: "disabled"}})
}

func (c *Client) RevealKey(ctx context.Context, id int64) (string, error) {
	path := fmt.Sprintf("/api/access-keys/%d/reveal", id)
	resp, err := request[struct {
		ID  int64  `json:"id"`
		Key string `json:"key"`
	}](ctx, c, http.MethodPost, path, writeOptions{})
	if err != nil {
		return "", err
	}
	if resp.ID != id || strings.TrimSpace(resp.Key) == "" {
		return "", errors.New("management API did not return access key plaintext")
	}
	return resp.Key, nil
}

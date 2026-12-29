package gptload

import (
	"context"
)

// These response types select the dashboard's fields from upstream JSON.
type Health struct {
	Version    string           `json:"version"`
	Uptime     int64            `json:"uptime_seconds"`
	ObservedAt int64            `json:"observed_at_ms"`
	Counts     credentialCounts `json:"counts"`
	Groups     []groupHealth    `json:"groups"`
}

type credentialCounts struct {
	Credentials int `json:"credentials"`
	Available   int `json:"available"`
	Cooldown    int `json:"cooldown"`
	Blacklisted int `json:"blacklisted"`
}

type groupHealth struct {
	ID      int64  `json:"id"`
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
	Counts  struct {
		credentialCounts
		ModelCooldown int `json:"model_cooldown"`
	} `json:"counts"`
}

type homeData struct {
	Concurrency Concurrency `json:"concurrency"`
}

type Concurrency struct {
	Current int `json:"current"`
	Limit   int `json:"limit"`
}

func (c *Client) Health(ctx context.Context) (Health, error) {
	return get[Health](ctx, c, "/api/health")
}

func (c *Client) Concurrency(ctx context.Context) (Concurrency, error) {
	data, err := get[homeData](ctx, c, "/api/home")
	return data.Concurrency, err
}

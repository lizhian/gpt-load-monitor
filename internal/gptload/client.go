// Package gptload is the only client for the GPT-Load management API.
package gptload

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

// MaxConcurrentRequests applies across requests from all components of a monitor.
const MaxConcurrentRequests = 8

type Client struct {
	baseURL string
	key     string
	client  *http.Client
	slots   chan struct{}
}

// New shares a single request budget across dashboard reads and background
// writes. A nil transport uses Go's default HTTP transport.
func New(baseURL, key string, transport http.RoundTripper) *Client {
	return &Client{
		baseURL: baseURL,
		key:     key,
		slots:   make(chan struct{}, MaxConcurrentRequests),
		client: &http.Client{
			Transport:     transport,
			Timeout:       8 * time.Second,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

func get[T any](ctx context.Context, c *Client, path string) (T, error) {
	return request[T](ctx, c, http.MethodGet, path, nil, "")
}

func (c *Client) put(ctx context.Context, path string, payload any) error {
	_, err := request[json.RawMessage](ctx, c, http.MethodPut, path, payload, "")
	return err
}

type apiError struct {
	status                   int
	code, errorCode, message string
}

func (e *apiError) Error() string {
	if e.status != http.StatusOK {
		return fmt.Sprintf("HTTP %d", e.status)
	}
	return "management API did not return success"
}

func request[T any](ctx context.Context, c *Client, method, path string, payload any, key string) (T, error) {
	var zero T
	select {
	case c.slots <- struct{}{}:
		defer func() { <-c.slots }()
	case <-ctx.Done():
		return zero, ctx.Err()
	}
	var body io.Reader
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return zero, err
		}
		body = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		return zero, err
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	// A free slot and ctx.Done may become ready together. Return the
	// context error directly only when the operation has not been sent.
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	response, err := c.client.Do(req)
	if err != nil {
		return zero, err
	}
	defer response.Body.Close()
	var envelope struct {
		Code      any    `json:"code"`
		ErrorCode string `json:"error_code"`
		Message   string `json:"message"`
		Data      *T     `json:"data"`
	}
	decoder := json.NewDecoder(io.LimitReader(response.Body, 4<<20))
	decoder.UseNumber()
	err = decoder.Decode(&envelope)
	if err != nil && response.StatusCode == http.StatusOK {
		return zero, errors.New("invalid management API response")
	}
	if response.StatusCode != http.StatusOK || envelope.Code != json.Number("0") || envelope.ErrorCode != "" {
		code, _ := envelope.Code.(string)
		return zero, &apiError{
			status: response.StatusCode, code: code, errorCode: envelope.ErrorCode, message: envelope.Message,
		}
	}
	if envelope.Data != nil {
		return *envelope.Data, nil
	}
	if method == http.MethodGet {
		return zero, errors.New("management API did not return data")
	}
	return zero, nil
}

// Both management operations require UUIDv4 formatting. The caller decides
// whether an operation needs a new random key or a stable retry identity.
func formatIdempotencyKey(b [16]byte) string {
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

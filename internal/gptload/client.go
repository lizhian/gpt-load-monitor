// Package gptload is the only client for the GPT-Load management API.
package gptload

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"gpt-load-monitor/internal/jsondoc"
)

// MaxConcurrentRequests applies across requests from all components of a monitor.
const MaxConcurrentRequests = 8

// A management list may drive writes. All IDs must identify exactly
// one item within the inventory, including across pagination boundaries.
type inventoryIDs map[int64]bool

func (ids inventoryIDs) add(id int64) bool {
	if id <= 0 || ids[id] {
		return false
	}
	ids[id] = true
	return true
}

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

// A superseded write is dropped only before dispatch. Once sent, even an
// obsolete write must finish before the next read/modify/write cycle.
type writeOptions struct {
	body           any
	idempotencyKey string
	superseded     <-chan struct{}
}

var errSuperseded = errors.New("write superseded before dispatch")

func get[T any](ctx context.Context, c *Client, path string) (T, error) {
	return request[T](ctx, c, http.MethodGet, path, writeOptions{})
}

func (c *Client) put(ctx context.Context, path string, write writeOptions) error {
	_, err := request[json.RawMessage](ctx, c, http.MethodPut, path, write)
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

func request[T any](ctx context.Context, c *Client, method, path string, write writeOptions) (T, error) {
	var zero T
	select {
	case c.slots <- struct{}{}:
		defer func() { <-c.slots }()
	case <-ctx.Done():
		return zero, ctx.Err()
	case <-write.superseded:
		return zero, errSuperseded
	}
	var body io.Reader
	if write.body != nil {
		encoded, err := json.Marshal(write.body)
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
	if write.body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if write.idempotencyKey != "" {
		req.Header.Set("Idempotency-Key", write.idempotencyKey)
	}
	// A free slot and ctx.Done may become ready together. Return the
	// context error directly only when the operation has not been sent.
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	select {
	case <-write.superseded:
		return zero, errSuperseded
	default:
	}
	response, err := c.client.Do(req)
	if err != nil {
		return zero, err
	}
	defer response.Body.Close()
	return decodeResponse[T](response, method)
}

var errInvalidResponse = errors.New("invalid management API response")

// Only absent and plain text declarations permit an HTTP-only proxy
// error. Validate the representation even for HTTP 200: business errors
// also arrive in successful HTTP responses.
func declaresJSON(header http.Header, raw []byte) (bool, error) {
	types := header.Values("Content-Type")
	if len(types) == 0 {
		return false, nil
	}
	if len(types) != 1 {
		return false, errInvalidResponse
	}
	// ParseMediaType silently combines extended and ordinary parameters.
	// A charset must be one unambiguous label.
	if strings.Contains(strings.ToLower(types[0]), "charset*") {
		return false, errInvalidResponse
	}
	mediaType, params, err := mime.ParseMediaType(types[0])
	if err != nil {
		return false, errInvalidResponse
	}
	if charset, declared := params["charset"]; declared {
		switch strings.ToLower(charset) {
		case "utf-8", "utf8":
		case "us-ascii", "ascii", "iso-8859-1", "latin1":
			// Legacy proxies label plain ASCII this way. Other bytes
			// cannot safely be reinterpreted as the same UTF-8 message.
			if utf8.RuneCount(raw) != len(raw) {
				return false, errInvalidResponse
			}
		default:
			return false, errInvalidResponse
		}
	}
	if mediaType == "text/plain" {
		return false, nil
	}
	// ParseMediaType also accepts a disposition token without a slash.
	major, sub, _ := strings.Cut(mediaType, "/")
	name, hasSuffix := strings.CutSuffix(sub, "+json")
	if major != "" && !strings.Contains(mediaType, "*") && (sub == "json" || hasSuffix && name != "") {
		return true, nil
	}
	return false, errInvalidResponse
}

// A proxy sentence may begin with a quoted request. A JSON scalar or a
// damaged object member (e.g. "code": ...) must not fall back to status.
func plainProxyMessage(raw []byte) bool {
	if bytes.IndexFunc(raw, func(r rune) bool {
		return unicode.IsControl(r) && r != '\t' && r != '\n' && r != '\r'
	}) >= 0 {
		return false
	}
	body := bytes.TrimSpace(raw)
	if len(body) == 0 {
		return true
	}
	if bytes.HasPrefix(body, []byte("\uFEFF")) {
		return false
	}
	// Inspect the first complete token. A numeric HTTP prefix or
	// quoted request may be followed by prose, but never a second
	// JSON value or a dangling structural delimiter.
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	token, err := dec.Token()
	if err != nil {
		return body[0] != '"'
	}
	if _, structured := token.(json.Delim); structured {
		return false
	}
	tail := bytes.TrimSpace(body[dec.InputOffset():])
	if len(tail) > 0 && tail[0] == ':' {
		prefix, _ := token.(string)
		switch strings.ToLower(prefix) {
		case "code", "error_code", "message", "data":
			return false
		}
		tail = bytes.TrimSpace(tail[1:])
	}
	return len(tail) > 0 && !bytes.ContainsAny(tail[:1], `{}[],":`) && !json.Valid(tail)
}

// The only success marker is the integer literal 0. Legacy string codes
// describe failures. An invalid type or alternate zero representation
// cannot turn a conflicting HTTP status into a conclusive rejection.
type managementCode struct {
	success bool
	name    string
}

func (c *managementCode) UnmarshalJSON(raw []byte) error {
	if raw[0] == '"' {
		return json.Unmarshal(raw, &c.name)
	}
	var n int64
	if err := json.Unmarshal(raw, &n); err != nil {
		return errInvalidResponse
	}
	if n == 0 && string(raw) != "0" {
		return errInvalidResponse
	}
	c.success = n == 0
	return nil
}

func decodeResponse[T any](response *http.Response, method string) (T, error) {
	const maxBytes = 4 << 20
	var zero T
	raw, err := io.ReadAll(io.LimitReader(response.Body, maxBytes+1))
	if err != nil || len(raw) > maxBytes || !utf8.Valid(raw) {
		return zero, errInvalidResponse
	}
	if response.StatusCode != http.StatusOK && len(raw) == 0 {
		return zero, &apiError{status: response.StatusCode}
	}
	structured, err := declaresJSON(response.Header, raw)
	if err != nil {
		return zero, err
	}
	body := bytes.Trim(raw, " \t\r\n")
	if len(body) == 0 || body[0] != '{' {
		if response.StatusCode == http.StatusOK || structured || !plainProxyMessage(raw) {
			return zero, errInvalidResponse
		}
		if signal, ok := creditFailureSignal(string(body)); ok && signal == CreditUncertain {
			return zero, errInvalidResponse
		}
		return zero, &apiError{status: response.StatusCode}
	}
	var envelope struct {
		Code      managementCode  `json:"code"`
		ErrorCode json.RawMessage `json:"error_code"`
		Message   string          `json:"message"`
		Data      *T              `json:"data"`
	}
	if err := jsondoc.Unmarshal(raw, &envelope); err != nil {
		return zero, errInvalidResponse
	}
	var errorCode string
	if code := envelope.ErrorCode; code != nil {
		// An optional null on a successful reply conveys no error. It
		// cannot establish a business rejection on a failed reply.
		if err := json.Unmarshal(code, &errorCode); err != nil || (!envelope.Code.success && string(code) == "null") {
			return zero, errInvalidResponse
		}
	}
	if !envelope.Code.success {
		return zero, &apiError{
			status: response.StatusCode, code: envelope.Code.name, errorCode: errorCode, message: envelope.Message,
		}
	}
	// A numeric success code cannot coexist with an HTTP failure or a
	// recognized business failure, even in a legacy message field.
	if _, failure := creditFailureSignal(envelope.Message); response.StatusCode != http.StatusOK || errorCode != "" || failure {
		return zero, errInvalidResponse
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

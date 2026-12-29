package gptload

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"gpt-load-monitor/internal/jsondoc"
)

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

var errInvalidResponse = errors.New("invalid management API response")

// ParseMediaType has already checked the syntax, but may silently drop
// bad RFC 2231 segments. Split on semicolons outside quoted values so we
// can verify that it used one complete charset declaration.
var mediaPart = regexp.MustCompile(`(?:[^";]|"(?:[^"\\]|\\.)*")+`)

func unambiguousCharset(header string, declared bool) bool {
	if !strings.Contains(header, "*") {
		return true
	}
	singles := 0
	segments := make(map[string]bool)
	for _, part := range mediaPart.FindAllString(header, -1) {
		name, value, _ := strings.Cut(part, "=")
		name = strings.ToLower(strings.TrimSpace(name))
		if name == "charset" || name == "charset*" {
			singles++
			continue
		}
		suffix, ok := strings.CutPrefix(name, "charset*")
		if !ok {
			continue
		}
		index, encoded := strings.CutSuffix(suffix, "*")
		if segments[index] {
			return false
		}
		segments[index] = true
		if encoded {
			if index == "0" {
				// Only the first encoded part carries a charset and language.
				_, params, err := mime.ParseMediaType("x; charset*=" + value)
				if _, ok := params["charset"]; err != nil || !ok {
					return false
				}
			} else if _, err := url.PathUnescape(value); err != nil {
				return false
			}
		}
	}
	if len(segments) == 0 {
		return singles == 0 && !declared || singles == 1 && declared
	}
	for i := range len(segments) {
		if !segments[strconv.Itoa(i)] {
			return false
		}
	}
	return declared && singles == 0
}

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
	mediaType, params, err := mime.ParseMediaType(types[0])
	if err != nil {
		return false, errInvalidResponse
	}
	charset, declared := params["charset"]
	if !unambiguousCharset(types[0], declared) {
		return false, errInvalidResponse
	}
	if declared {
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

// A path such as /groups/{id} may occur in an ordinary rate limit.
// Other braces can delimit an escaped or truncated upstream receipt.
var pathParameter = regexp.MustCompile(`/\{[a-zA-Z_][\w.-]*\}`)

// Status prefixes and quoted request paths are both common in proxy
// messages. Strip those decorations, then require evidence of prose.
// A structured fragment must never fall back to an HTTP rejection.
func plainProxyMessage(raw []byte, status int) bool {
	if bytes.IndexFunc(raw, func(r rune) bool {
		return unicode.IsControl(r) && r != '\t' && r != '\n' && r != '\r'
	}) >= 0 {
		return false
	}
	body := bytes.TrimSpace(raw)
	if len(body) == 0 {
		return true
	}
	if bytes.Contains(body, []byte("\uFEFF")) {
		return false
	}
	if bytes.ContainsAny(body, "{}") && bytes.ContainsAny(pathParameter.ReplaceAll(body, nil), "{}") {
		return false
	}
	const separators = " \t\r\n,:"
	rest, matched := bytes.CutPrefix(body, []byte(strconv.Itoa(status)))
	hasStatus := matched && len(rest) > 0 && bytes.ContainsAny(rest[:1], separators)
	if hasStatus {
		body = bytes.TrimLeft(rest, separators)
		body = bytes.TrimSpace(bytes.TrimPrefix(body, []byte("- ")))
	}

	if len(body) > 0 && body[0] == '"' {
		dec := json.NewDecoder(bytes.NewReader(body))
		var label string
		if dec.Decode(&label) != nil {
			return false
		}
		body = bytes.TrimSpace(body[dec.InputOffset():])
		if len(body) == 0 {
			// 429: "Too many requests" is prose, a quoted business
			// code or an isolated JSON string is not.
			return hasStatus && strings.IndexFunc(label, func(r rune) bool {
				return unicode.IsSpace(r) || r >= utf8.RuneSelf && unicode.IsLetter(r)
			}) >= 0
		}
		if body[0] == ':' {
			// A field name followed by a colon can be a broken object,
			// even when the value was truncated before its first token.
			body = bytes.TrimSpace(body[1:])
			// A short label like "gateway" must introduce a sentence,
			// not the value of a field or a list of further fields.
			sentence := bytes.ContainsAny(body, " \t\r\n") && !bytes.ContainsRune(body, '"')
			if !strings.ContainsAny(label, " /") && !sentence {
				return false
			}
		}
	}
	if len(body) == 0 || bytes.ContainsAny(body[:1], `{}[],":`) {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	token, err := dec.Token()
	if err != nil {
		// A malformed number still looks like structured data.
		return !bytes.ContainsAny(body[:1], "-0123456789")
	}
	if _, numeric := token.(json.Number); !numeric {
		return false
	}
	// A delay can include a compact unit ("60s until retry" or
	// "60/minute limit"). A bare or spliced scalar isn't prose.
	tail := body[dec.InputOffset():]
	if !bytes.ContainsAny(tail, separators) {
		return false
	}
	words := bytes.TrimLeft(tail, separators+"/")
	first, _ := utf8.DecodeRune(words)
	return unicode.IsLetter(first) && !json.Valid(words)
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

// The transport owns dispatch, cancellation and the response lifetime.
// This boundary must classify the entire reply before any action can
// interpret its business code or use its data.
func readManagementBody(response *http.Response) ([]byte, error) {
	const maxBytes = 4 << 20
	raw, err := io.ReadAll(io.LimitReader(response.Body, maxBytes+1))
	if err != nil || len(raw) > maxBytes || !utf8.Valid(raw) {
		return nil, errInvalidResponse
	}
	if response.StatusCode != http.StatusOK && len(raw) == 0 {
		return nil, &apiError{status: response.StatusCode}
	}
	structured, err := declaresJSON(response.Header, raw)
	if err != nil {
		return nil, err
	}
	body := bytes.Trim(raw, " \t\r\n")
	if len(body) == 0 || body[0] != '{' {
		if response.StatusCode == http.StatusOK || structured || !plainProxyMessage(raw, response.StatusCode) {
			return nil, errInvalidResponse
		}
		if signal, ok := creditFailureSignal(string(body)); ok && signal == CreditUncertain {
			return nil, errInvalidResponse
		}
		return nil, &apiError{status: response.StatusCode}
	}
	return raw, nil
}

func decodeResponse[T any](response *http.Response, method string) (T, error) {
	var zero T
	raw, err := readManagementBody(response)
	if err != nil {
		return zero, err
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
		if err := json.Unmarshal(code, &errorCode); err != nil {
			return zero, errInvalidResponse
		}
		// Null has no business meaning by itself. An independent code or
		// message can still provide a conclusive result.
		if !envelope.Code.success && string(code) == "null" {
			if _, ok := creditFailureSignal(envelope.Code.name, envelope.Message); !ok {
				return zero, errInvalidResponse
			}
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

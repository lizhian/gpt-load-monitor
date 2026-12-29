package gptload

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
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

// ParseMediaType merges RFC 2231 extended parameters, ignoring extensions
// it cannot decode. Count actual charset attributes before that merge.
// The first alternative consumes quoted values, including semicolons.
var charsetAttribute = regexp.MustCompile(`(?i)"(?:[^"\\]|\\.)*"|;\s*charset(?:\*\d*\*?)?\s*=`)

func unambiguousCharset(header string, declared bool) bool {
	if !strings.Contains(header, "*") {
		return true
	}
	count := 0
	for _, match := range charsetAttribute.FindAllString(header, -1) {
		if match[0] == ';' {
			count++
		}
	}
	if declared {
		return count == 1
	}
	return count == 0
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

// A proxy sentence may begin with a quoted request. A JSON scalar or a
// damaged object member (e.g. "code": ...) must not fall back to status.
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
	if bytes.HasPrefix(body, []byte("\uFEFF")) {
		return false
	}
	// Recognize a leading HTTP status in prose before inspecting other
	// JSON tokens. A bare number or a structured suffix is not prose.
	const separators = " \t\r\n,:"
	rest, hasStatus := bytes.CutPrefix(body, []byte(strconv.Itoa(status)))
	if hasStatus && len(rest) > 0 && bytes.ContainsAny(rest[:1], separators) {
		text := bytes.TrimLeft(rest, separators)
		return len(text) > 0 && !bytes.ContainsAny(text, "{}") && text[0] != '['
	}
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
	tail = bytes.TrimSpace(bytes.TrimPrefix(tail, []byte(":")))
	if len(tail) == 0 || bytes.ContainsAny(tail[:1], `{}[],":`) {
		return false
	}
	// A second JSON token, even a number followed by more fields, is
	// evidence of a damaged document. The field name is immaterial.
	next := json.NewDecoder(bytes.NewReader(tail))
	next.UseNumber()
	_, err = next.Token()
	return err != nil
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

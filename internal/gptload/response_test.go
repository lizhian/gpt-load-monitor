package gptload

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestDamagedCreditAcknowledgementIsUncertain(t *testing.T) {
	const body = `{"code":0}{"error_code":"reset_credit_rejected"}`
	c := New("https://upstream.test", "admin", transportFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	}))
	err := c.ConsumeResetCredit(t.Context(), 1, 2, "pending")
	if err == nil || ClassifyCreditFailure(err) != CreditUncertain {
		t.Fatalf("damaged acknowledgement cannot confirm success or allow a new attempt: %v", err)
	}
}

type brokenResponse struct{ io.Reader }

func (b brokenResponse) Read(p []byte) (int, error) {
	n, err := b.Reader.Read(p)
	if err == io.EOF {
		return n, io.ErrUnexpectedEOF
	}
	return n, err
}

func TestUnreliableRejectionCannotAuthorizeFreshCreditAttempt(t *testing.T) {
	for name, body := range map[string]io.Reader{
		"interrupted": brokenResponse{strings.NewReader(`{"code":"reset_credit_rejected"}`)},
		"oversized":   strings.NewReader(`{"code":"reset_credit_rejected"}` + strings.Repeat(" ", 4<<20)),
	} {
		t.Run(name, func(t *testing.T) {
			c := New("https://upstream.test", "admin", transportFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusConflict, Body: io.NopCloser(body)}, nil
			}))
			err := c.ConsumeResetCredit(t.Context(), 1, 2, "pending")
			if err == nil || ClassifyCreditFailure(err) != CreditUncertain {
				t.Fatalf("failure=%v, want uncertain", err)
			}
		})
	}
}

func TestPlainAndDeclaredJSONErrorResponses(t *testing.T) {
	for _, tc := range []struct {
		contentType, body string
		want              CreditFailure
	}{
		{"application/json; charset=utf-8", "damaged response", CreditUncertain},
		{"text/json", "damaged", CreditUncertain},
		{"application/json", "\n\t ", CreditUncertain},
		{"application/problem+json", "not an object", CreditUncertain},
		{"APPLICATION/JSON", "null", CreditUncertain},
		{"application/json", "", CreditRejected},
		{"text/plain", "too many requests", CreditRejected},
		{"text/plain", "429 Too Many Requests", CreditRejected},
		{"text/plain", "429 - Too Many Requests", CreditRejected},
		{"text/plain", "429: 60s until retry", CreditRejected},
		{"text/plain", "429: 60/minute limit reached", CreditRejected},
		{"text/plain", `429: "请求过多，请稍后重试"`, CreditRejected},
		{"text/plain", `"gateway": Too many requests`, CreditRejected},
		{"text/plain", `429 upstream replied: "code":0}`, CreditUncertain},
		{"text/plain", `429 upstream replied: {`, CreditUncertain},
		{"text/plain", `429 Too Many Requests for /groups/{id}/credentials/{id}/reset-credits/consume`, CreditRejected},
		{"text/plain", `"POST /reset-credits/consume": 429 Too Many Requests`, CreditRejected},
		{"text/plain", `"POST /reset-credits/consume": 60 requests per minute exceeded`, CreditRejected},
		{"text/plain", `429,"error_code":"reset_credit_outcome_unknown"`, CreditUncertain},
		{"text/plain", `429 "reset_credit_outcome_unknown"`, CreditUncertain},
		{"text/plain", `429 0`, CreditUncertain},
		{"text/plain", `"error_code":nu`, CreditUncertain},
		{"text/plain", `"message":nul`, CreditUncertain},
		{"text/plain", `"code":1e`, CreditUncertain},
		{"text/plain", `"trace":NaN, "code":0`, CreditUncertain},
		{"text/plain", `"code":NaN,"error_code":"reset_credit_outcome_unknown"}`, CreditUncertain},
		{"text/plain; charset*0=UTF-; charset*1=8", "too many requests", CreditRejected},
		{"text/plain; charset*1*=%31; charset*0*=utf-8''ISO-8859-", "too many requests", CreditRejected},
		{`text/plain; note="ignore; charset*1=oops"; charset*1="8"; charset*0="UTF-"`, "too many requests", CreditRejected},
		{"text/plain; charset*1=UTF-16", "too many requests", CreditUncertain},
		{"application/json; charset=utf-16;\u00a0charset*=UTF-8''utf-8", `{"error_code":"reset_credit_rejected"}`, CreditUncertain},
		{"text/plain", `429 "/reset-credits/consume" has exceeded the rate limit`, CreditRejected},
		{"text/plain", `429: "Too many requests"`, CreditRejected},
		{"text/plain", `429, too many requests`, CreditRejected},
		{`text/plain; note="charset*"; charset=UTF-8`, "Too many requests", CreditRejected},
		{`text/plain; charset*=UTF-8''utf-8`, "Too many requests", CreditRejected},
		{`text/plain; x-charset*=UTF-8''utf-8`, "Too many requests", CreditRejected},
		{"text/plain", `"timestamp":1700000000,"error_code":"reset_credit_outcome_unknown"}`, CreditUncertain},
		{"text/plain", `"success":true,"code":0}`, CreditUncertain},
		{"text/plain", `"trace":null,"code":0}`, CreditUncertain},
		{"text/plain", `"ok" 0{"code":0}`, CreditUncertain},
		{"text/plain", `0{"error_code":"reset_credit_outcome_unknown"}`, CreditUncertain},
		{"text/plain", `true{"code":0}`, CreditUncertain},
		{"text/plain", `"POST /reset-credits/consume": too many requests`, CreditRejected},
		{"text/plain; charset=ISO-8859-1", "too many requests", CreditRejected},
		{"text/plain; charset=us-ascii", "中文", CreditUncertain},
		{"text/plain", "\u00a0" + `{"error_code":"reset_credit_outcome_unknown"}`, CreditUncertain},
		{"text/plain", "\u3000" + `{"code":0}`, CreditUncertain},
		{"text/plain", "\u00a0\uFEFF" + `{"code":0}`, CreditUncertain},
		{"text/plain", `"reset_credit_outcome_unknown"}`, CreditUncertain},
		{"text/plain", `"reset_credit_outcome_unknown"{"code":1}`, CreditUncertain},
		{"text/plain", `"reset_credit_outcome_unknown", "code":1}`, CreditUncertain},
		{"application/json", `{"error_code":null}`, CreditUncertain},
		{"text/plain", `"account" is over the hourly limit`, CreditRejected},
		{"text/plain", `"error_code":"reset_credit_outcome_unknown"}`, CreditUncertain},
		{"text/plain", `"reset_credit_outcome_unknown"`, CreditUncertain},
		{"text/plain", `reset_credit_outcome_unknown`, CreditUncertain},
		{"text/plain", `429 reset_credit_outcome_unknown`, CreditUncertain},
		{"text/plain", `429: "reset_credit_preparation_failed" during refresh`, CreditUncertain},
		{"text/plain; charset=utf-16", "damaged", CreditUncertain},
		{"binary+json", `{"code":"reset_credit_rejected"}`, CreditUncertain},
		{"text/plain; charset=utf-8", "请稍后重试\r\n", CreditRejected},
		{"application/octet-stream", "plain-looking bytes", CreditUncertain},
		{"application/octet-stream", `{"error_code":"reset_credit_rejected"}`, CreditUncertain},
		{"application/problem+json", `{"error_code":"reset_credit_rejected"}`, CreditRejected},
		{"application/x-protobuf", "\x0a\x1creset_credit_outcome_unknown", CreditUncertain},
		{"text/plain", "\x1e" + `{"code":"reset_credit_outcome_unknown"}`, CreditUncertain},
		{"application/json; charset=utf-8; charset=utf-16", "damaged", CreditUncertain},
		{"", "\x08\x01\x10\x02", CreditUncertain},
		{"text/plain", "\uFEFF" + `{"code":"reset_credit_outcome_unknown"}`, CreditUncertain},
		{"text/plain", `{"code":"reset_credit_outcome_unknown"}`, CreditUncertain},
	} {
		res := &http.Response{StatusCode: 429, Header: http.Header{"Content-Type": {tc.contentType}}, Body: io.NopCloser(strings.NewReader(tc.body))}
		_, err := decodeResponse[any](res, http.MethodPost)
		if err == nil || ClassifyCreditFailure(err) != tc.want {
			t.Errorf("content type %q body %q: err=%v outcome=%v, want %v", tc.contentType, tc.body, err, ClassifyCreditFailure(err), tc.want)
		}
	}
}

func TestAmbiguousReceiptCannotAuthorizeAnotherPurchase(t *testing.T) {
	const rejected = `{"code":1,"message":"reset_credit_rejected"}`
	for _, status := range []int{http.StatusOK, http.StatusConflict} {
		for _, types := range [][]string{
			{"text/plain", "application/json"},
			{"application/json", "text/plain"},
			{"application/json; charset=utf-8; charset=utf-16"},
			{"application/octet-stream"},
			{"arbitrary+json"},
			{`application/json; charset=""`},
			{"application/json; charset=utf-16; charset*=UTF-8''utf-8"},
			{"application/json; charset*=INVALID''utf-16"},
			{"application/json; charset*1=UTF-16"},
			{"application/json; charset*0=UTF-8; charset*2=UTF-16"},
			{"application/json; charset*0=UTF-; charset*1=8; charset*1*=16"},
			{"application/json; charset*0=UTF-8; charset*1*=%XX"},
			{"application/json; charset*0*=bogus''ignored; charset*1=UTF-8"},
			{"application/json; charset*0=UTF-8; charset*=UTF-8''utf-8"},
		} {
			res := &http.Response{StatusCode: status, Header: http.Header{"Content-Type": types}, Body: io.NopCloser(strings.NewReader(rejected))}
			_, err := decodeResponse[any](res, http.MethodPost)
			if err == nil || ClassifyCreditFailure(err) != CreditUncertain {
				t.Errorf("status=%d types=%v err=%v", status, types, err)
			}
		}
	}
}

func TestASCIIManagementRepliesRemainReadable(t *testing.T) {
	for _, ct := range []string{"application/json; charset=iso-8859-1", "text/plain; charset=ISO-8859-1", "application/json; charset=us-ascii", `application/json; note="charset*"; charset=UTF-8`, `application/json; charset*=UTF-8''utf-8`, `application/json; x-charset*=UTF-8''utf-8`} {
		body := `{"code":0,"error_code":null,"data":{"items":[{"id":1}]}}`
		res := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {ct}}, Body: io.NopCloser(strings.NewReader(body))}
		groups, err := decodeResponse[Groups](res, http.MethodGet)
		if err != nil || len(groups.Items) != 1 || groups.Items[0].ID != 1 {
			t.Errorf("content type %q: groups=%+v err=%v", ct, groups, err)
		}
	}
}

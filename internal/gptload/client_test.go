package gptload

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
)

func TestManagementContract(t *testing.T) {
	const success = `{"code":0,"data":{"version":"v1","extra":1}}`
	atLimit := success + strings.Repeat(" ", 4<<20-len(success))
	for _, tc := range []struct {
		name      string
		status    int
		body      string
		wantError string
	}{
		{"duplicate envelope", 200, `{"code":1,"code":0,"data":{}}`, "invalid management API response"},
		{"duplicate content", 200, `{"code":0,"data":{"version":"v1","ver\u0073ion":"v2"}}`, "invalid management API response"},
		{"forward compatible", 200, `{"code":0,"data":{"version":"v1","more":{"A":1,"a":2},"X":true,"x":false}}`, ""},
		{"ok", 200, success + "\r\n", ""},
		{"at limit", 200, atLimit, ""},
		{"oversized suffix", 200, atLimit + " ", "invalid management API response"},
		{"second object", 200, success + `{"code":1}`, "invalid management API response"},
		{"invalid suffix", 200, success + "private", "invalid management API response"},
		{"nonzero", 200, `{"code":1,"message":"private"}`, "management API did not return success"},
		{"string", 200, `{"code":"0","data":{}}`, "management API did not return success"},
		{"no data", 200, `{"code":0}`, "management API did not return data"},
		{"invalid", 200, "malformed private", "invalid management API response"},
		{"http", 502, `{"code":"private","message":"private"}`, "HTTP 502"},
		{"redirect", 302, "", "HTTP 302"},
		{"limit", 200, `{"code":0,"data":{"version":"` + strings.Repeat("x", 4<<20) + `"}}`, "invalid management API response"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.URL.Path != "/prefix/api/health" || r.Header.Get("Authorization") != "Bearer private" || r.Header.Get("Accept") != "application/json" || r.Header.Get("Idempotency-Key") != "" {
					t.Errorf("unexpected management request to %s", r.URL.Path)
				}
				if tc.status == 302 {
					w.Header().Set("Location", "/unexpected")
				}
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			defer server.Close()
			client := New(server.URL+"/prefix", "private", nil)
			data, err := client.Health(t.Context())
			if tc.wantError == "" {
				if err != nil || data.Version != "v1" {
					t.Fatalf("result=%+v err=%v", data, err)
				}
			} else if err == nil || err.Error() != tc.wantError {
				t.Fatalf("error=%v, want %q", err, tc.wantError)
			}
			if calls.Load() != 1 {
				t.Fatal("client retried or followed a redirect")
			}
		})
	}
}

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestCanceledRequestDoesNotWrite(t *testing.T) {
	calls := 0
	c := New("https://upstream.test", "admin", transportFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		return nil, req.Context().Err()
	}))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for range 64 {
		if err := c.ConsumeResetCredit(ctx, 1, 2, "pending"); err != context.Canceled {
			t.Errorf("preflight cancellation must remain distinct from an in-flight outcome: %v", err)
			break
		}
	}
	if calls != 0 {
		t.Fatalf("canceled write reached transport %d times", calls)
	}
}

func TestInFlightCancellationRemainsUncertain(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c := New("https://upstream.test", "admin", transportFunc(func(req *http.Request) (*http.Response, error) {
		cancel()
		return nil, req.Context().Err()
	}))
	err := c.ConsumeResetCredit(ctx, 1, 2, "pending")
	if err == nil || ClassifyCreditFailure(err) != CreditUncertain {
		t.Fatalf("in-flight cancellation: %v", err)
	}
	if err := c.ConsumeResetCredit(ctx, 1, 2, "pending"); ClassifyCreditFailure(err) != CreditNotSent {
		t.Fatalf("preflight cancellation: %v", err)
	}
}

func TestManagementBudgetSharedAcrossMethods(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var calls atomic.Int32
		c := New("https://upstream.test", "admin", transportFunc(func(req *http.Request) (*http.Response, error) {
			calls.Add(1)
			<-release
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"code":0,"data":{}}`))}, nil
		}))
		for range 8 {
			go func() {
				if _, err := c.Health(t.Context()); err != nil {
					t.Error(err)
				}
			}()
		}
		synctest.Wait()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		result := make(chan error, 1)
		go func() { result <- c.ConsumeResetCredit(ctx, 1, 2, "pending") }()
		synctest.Wait()
		cancel()
		synctest.Wait()
		if calls.Load() != 8 {
			t.Errorf("in flight=%d, want 8", calls.Load())
		}
		close(release)
		if err := <-result; ClassifyCreditFailure(err) != CreditNotSent {
			t.Fatalf("canceled queued consume: %v", err)
		}
		if calls.Load() != 8 {
			t.Errorf("waiter sent a write after cancellation")
		}
	})
}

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

func TestConcurrencyRequiresBothReadings(t *testing.T) {
	for _, tc := range []struct {
		name, home string
		want       *Concurrency
	}{
		{"no readings", `{}`, nil},
		{"missing limit", `{"concurrency":{"current":5}}`, nil},
		{"null limit", `{"concurrency":{"current":5,"limit":null}}`, nil},
		{"missing current", `{"concurrency":{"limit":3}}`, nil},
		{"null current", `{"concurrency":{"current":null,"limit":0}}`, nil},
		{"unlimited", `{"concurrency":{"current":5,"limit":0}}`, &Concurrency{Current: 5}},
		{"idle", `{"concurrency":{"current":0,"limit":5}}`, &Concurrency{Limit: 5}},
		{"negative sentinel", `{"concurrency":{"current":5,"limit":-1}}`, &Concurrency{Current: 5, Limit: -1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := New("https://upstream.test", "admin", transportFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"code":0,"data":` + tc.home + `}`))}, nil
			}))
			got, err := c.Concurrency(t.Context())
			if tc.want == nil {
				if err == nil {
					t.Errorf("accepted incomplete reading %+v", got)
				}
			} else if err != nil || got != *tc.want {
				t.Fatalf("got %+v %v want %+v", got, err, tc.want)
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
	for _, ct := range []string{"application/json; charset=iso-8859-1", "text/plain; charset=ISO-8859-1", "application/json; charset=us-ascii"} {
		body := `{"code":0,"error_code":null,"data":{"items":[{"id":1}]}}`
		res := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {ct}}, Body: io.NopCloser(strings.NewReader(body))}
		groups, err := decodeResponse[Groups](res, http.MethodGet)
		if err != nil || len(groups.Items) != 1 || groups.Items[0].ID != 1 {
			t.Errorf("content type %q: groups=%+v err=%v", ct, groups, err)
		}
	}
}

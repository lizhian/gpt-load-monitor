package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func ptr[T any](value T) *T { return &value }

func testApp(t *testing.T, cfg config, now func() time.Time) *app {
	t.Helper()
	a, err := newApp(cfg, now, nil)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func loginCookie(t *testing.T, h http.Handler, password string) *http.Cookie {
	t.Helper()
	form := url.Values{"password": {password}}
	r := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusSeeOther || len(w.Result().Cookies()) != 1 {
		t.Fatalf("login failed: %d", w.Code)
	}
	return w.Result().Cookies()[0]
}

func testStores(t *testing.T) policyStores {
	t.Helper()
	stores, err := openStores(config{})
	if err != nil {
		t.Fatal(err)
	}
	return stores
}

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func upstreamResponse(status int, body string) (*http.Response, error) {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func upstreamData(data string) (*http.Response, error) {
	return upstreamResponse(200, `{"code":0,"data":`+data+`}`)
}

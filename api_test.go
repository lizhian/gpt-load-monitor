package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"gpt-load-monitor/internal/period"
	"gpt-load-monitor/internal/subscription"
)

func TestAPIAccess(t *testing.T) {
	cfg := config{baseURL: "https://upstream.test", password: "viewer", sessionKey: strings.Repeat("k", 32)}
	app := testApp(t, cfg, time.Now)
	readOnly := app.handler(t.Context())
	cfg.autoWeightEnabled = true
	writable := testApp(t, cfg, time.Now).handler(t.Context())
	cookie := loginCookie(t, readOnly, cfg.password)
	check := func(t *testing.T, h http.Handler, method, path string, auth, crossSite bool, body string, want int) {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if auth {
			req.AddCookie(cookie)
		}
		if crossSite {
			req.Header.Set("Sec-Fetch-Site", "cross-site")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != want || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Content-Security-Policy") == "" {
			t.Fatalf("status=%d, want %d, headers=%v", w.Code, want, w.Header())
		}
		if !crossSite {
			var problem struct {
				Error string `json:"error"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &problem); err != nil || problem.Error == "" {
				t.Fatalf("invalid error response: %s", w.Body)
			}
		}
	}

	for pattern := range app.apiRoutes(t.Context()) {
		method, path, _ := strings.Cut(pattern, " ")
		methods := []string{method}
		if method == "GET" {
			methods = append(methods, "HEAD")
		}
		for _, method := range methods {
			t.Run(method+path, func(t *testing.T) {
				check(t, readOnly, method, path, false, false, "", 401)
				check(t, writable, method, path, false, false, "", 401)
				if method == "GET" || method == "HEAD" {
					return
				}
				check(t, readOnly, method, path, true, false, "invalid", 403)
				check(t, writable, method, path, true, true, "", 403)
				if method == "PUT" {
					for _, body := range []string{`null`, `{"unexpected":1}`, `{} {}`, `{}` + strings.Repeat(" ", 4096)} {
						check(t, writable, method, path, true, false, body, 400)
					}
				}
			})
		}
	}
}

func TestSessionExpiryAndLoginLimits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfg := config{password: "viewer", sessionKey: strings.Repeat("k", 32), secureCookie: true}
		h := testApp(t, cfg, time.Now).handler(t.Context())
		cookie := loginCookie(t, h, "viewer")
		if cookie.Name != "__Host-gpt_load_viewer" || cookie.Path != "/" || cookie.MaxAge != 7*24*3600 || !cookie.HttpOnly || !cookie.Secure || cookie.SameSite != http.SameSiteStrictMode {
			t.Fatalf("unexpected cookie attributes: %+v", cookie)
		}
		check := func(h http.Handler, c *http.Cookie, want int) {
			t.Helper()
			req := httptest.NewRequest("GET", "/api/model-detect", nil)
			req.AddCookie(c)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != want {
				t.Errorf("session status=%d, want %d", w.Code, want)
			}
		}
		check(h, cookie, 200)
		head := httptest.NewRequest(http.MethodHead, "/api/model-detect", nil)
		head.AddCookie(cookie)
		headResponse := httptest.NewRecorder()
		h.ServeHTTP(headResponse, head)
		if headResponse.Code != http.StatusOK {
			t.Fatalf("read-only HEAD returned %d", headResponse.Code)
		}
		other := cfg
		other.password = "changed"
		check(testApp(t, other, time.Now).handler(t.Context()), cookie, 401)
		for _, value := range []string{"", "bad", strings.Repeat("A", len(cookie.Value))} {
			invalid := *cookie
			invalid.Value = value
			check(h, &invalid, 401)
		}
		for i := 1; i <= 20; i++ {
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest("POST", "/login", nil))
			if i < 20 && w.Code != 401 || i == 20 && (w.Code != 429 || w.Header().Get("Retry-After") != "60") {
				t.Fatalf("attempt %d: status %d", i+1, w.Code)
			}
		}
		time.Sleep(time.Minute)
		_ = loginCookie(t, h, "viewer")
		time.Sleep(7*24*time.Hour - time.Minute)
		check(h, cookie, 401)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("POST", "/logout", nil))
		if got := w.Result().Cookies(); w.Code != 303 || len(got) != 1 || got[0].MaxAge >= 0 || got[0].Name != cookie.Name {
			t.Fatal("logout did not expire the viewer cookie")
		}
	})
}

func TestPolicySaveFailuresArePrivate(t *testing.T) {
	cfg := config{
		autoWeightEnabled: true,
		baseURL:           "https://upstream.test",
		password:          "viewer",
		configFile:        filepath.Join(t.TempDir(), "private-name.json"),
	}
	a := testApp(t, cfg, time.Now)
	h := a.handler(t.Context())
	cookie := loginCookie(t, h, cfg.password)
	if err := os.Mkdir(cfg.configFile, 0700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		path, body string
		want       error
	}{
		{"/api/fast-mode", `{"mode":"always_on"}`, errFastModeSave},
		{"/api/reset-credit-policy", `{"mode":"quota"}`, errResetCreditSave},
		{"/api/model-detect/config", `{"model_id":"new"}`, errModelDetectSave},
	} {
		req := httptest.NewRequest("PUT", tc.path, strings.NewReader(tc.body))
		req.AddCookie(cookie)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		var result struct {
			Error string `json:"error"`
		}
		if w.Code != 500 || json.Unmarshal(w.Body.Bytes(), &result) != nil || result.Error != tc.want.Error() || strings.Contains(w.Body.String(), "private-name") {
			t.Errorf("%s: %d %s", tc.path, w.Code, w.Body)
		}
	}
}

func TestUsageRangeControls(t *testing.T) {
	h := testApp(t, config{password: "viewer"}, time.Now).handler(t.Context())
	r := httptest.NewRequest("GET", "/", nil)
	r.AddCookie(loginCookie(t, h, "viewer"))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatalf("status: %d", w.Code)
	}
	html := w.Body.String()
	for _, key := range []string{"6h", "12h", "24h", "today", "yesterday", "7d", "30d"} {
		if strings.Count(html, `data-range="`+key+`"`) != 1 || strings.Count(html, `<option value="`+key+`"`) != 1 {
			t.Errorf("missing range controls for %q", key)
		}
	}
	for _, option := range []string{
		`<option value="today" data-days-ago="0">`, `<option value="yesterday" data-days-ago="1">`,
		`<option value="7d" data-hours="168">`, `<option value="30d" data-hours="720">`,
	} {
		if !strings.Contains(html, option) {
			t.Errorf("missing period bounds %s", option)
		}
	}
	if !strings.Contains(html, `<option value="24h" selected data-hours="24">`) || strings.Count(html, `data-range="`) != 7 {
		t.Fatal("default or number of ranges changed")
	}
}

func TestInvalidPolicyRequestsHaveNoSideEffects(t *testing.T) {
	now := time.Date(2026, 12, 1, 2, 0, 0, 0, time.UTC)
	cfg := config{autoWeightEnabled: true, password: "viewer", configFile: filepath.Join(t.TempDir(), "monitor.json")}
	a := testApp(t, cfg, func() time.Time { return now })
	status, err := a.modelDetect.SaveConfig(modelDetectConfigInput{Enabled: ptr(true), ModelID: ptr("alias")})
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(29 * time.Minute)
	// Count writes instead of comparing bytes. A no-op write can still
	// postpone the first due run or cancel a pending credit scan.
	writes := 0
	a.modelDetect.store.persist = func(modelDetectPersisted) error { writes++; return os.ErrPermission }
	a.resetCredits.store.persist = func(subscription.CreditPolicy) error { writes++; return os.ErrPermission }
	h := a.handler(t.Context())
	cookie := loginCookie(t, h, cfg.password)
	for _, tc := range []struct{ path, body string }{
		{"/api/model-detect/config", `{"enabled":false,"enabled":true}`},
		{"/api/reset-credit-policy", `{"mode":"manual","MODE":"quota"}`},
		{"/api/model-detect/config", "null"},
		{"/api/reset-credit-policy", `{"mode":"quota","mode":null}`},
	} {
		req := httptest.NewRequest(http.MethodPut, tc.path, strings.NewReader(tc.body))
		req.AddCookie(cookie)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: status=%d", tc.path, w.Code)
		}
	}
	if writes != 0 || status.NextRunAt != a.modelDetect.Status().NextRunAt || a.resetCredits.Status().Mode != "manual" {
		t.Fatalf("invalid requests attempted %d writes or changed state", writes)
	}
}

func TestEmptyDetectionPatchKeepsCurrentSchedule(t *testing.T) {
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, period.Beijing)
	a := testApp(t, config{autoWeightEnabled: true, password: "viewer"}, func() time.Time { return now })
	saved, err := a.modelDetect.SaveConfig(modelDetectConfigInput{Enabled: ptr(true), ModelID: ptr("alias")})
	if err != nil || saved.NextRunAt == 0 {
		t.Fatalf("could not schedule: %v", err)
	}
	writes := 0
	a.modelDetect.store.persist = func(modelDetectPersisted) error { writes++; return nil }
	h := a.handler(t.Context())
	cookie := loginCookie(t, h, "viewer")
	now = now.Add(29 * time.Minute)
	for _, patch := range []string{`{}`, `{"enabled":null,"model_id":null,"protocol":null,"interval_minutes":null}`} {
		r := httptest.NewRequest(http.MethodPut, "/api/model-detect/config", strings.NewReader(patch))
		r.AddCookie(cookie)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		var body modelDetectResponse
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &body) != nil || body.ModelDetect.Config != saved.Config || body.ModelDetect.NextRunAt != saved.NextRunAt || writes != 0 {
			t.Errorf("empty patch affected the next run: status=%d writes=%d next=%d want=%d", w.Code, writes, body.ModelDetect.NextRunAt, saved.NextRunAt)
		}
	}
}

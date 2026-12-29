package main

import (
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"gpt-load-monitor/internal/period"
)

func TestDashboardWaitsOnlyForRequiredInputs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		health := make(chan struct{})
		startedLogs, startedHistorical := false, false
		a, err := newApp(config{baseURL: "https://upstream.test"}, time.Now, transportFunc(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/api/health":
				<-health
				return upstreamData(`{"groups":[{"id":5,"name":"production"}]}`)
			case "/api/home", "/api/modern/groups":
				return upstreamData(`{}`)
			case "/api/access-keys/options":
				return upstreamData(`[]`)
			case "/api/usage":
				if r.URL.Query().Get("access_key_id") == "7" {
					startedHistorical = true
					return upstreamData(`{"summary":{"request_count":1}}`)
				}
				return upstreamData(`{"distributions":{"access_key":{"requests":{"items":[{"access_key_id":7}]}},"group":{"requests":{"items":[{"group_id":5}]}}}}`)
			case "/api/logs":
				startedLogs = true
				return upstreamData(`{"items":[]}`)
			default:
				t.Errorf("unexpected request %s", r.URL)
				return upstreamResponse(404, "")
			}
		}))
		if err != nil {
			t.Fatal(err)
		}
		preset, _ := period.Parse("24h")
		done := make(chan dashboardResponse, 1)
		go func() { done <- a.dashboardData(t.Context(), preset) }()
		synctest.Wait()
		if !startedLogs || !startedHistorical {
			t.Errorf("blocked by health: started logs=%t, historical key=%t", startedLogs, startedHistorical)
		}
		close(health)
		resp := <-done
		data := resp.Usage.Data
		if data == nil || data.ModelRoutes == nil || len(data.Rankings.Groups) != 1 || data.Rankings.Groups[0].Group.Name != "production" {
			t.Errorf("usage lost a delayed name or empty sample: %+v", resp.Usage)
		}
		if keys := resp.AccessKeys.Data; keys == nil || len(keys.Items) != 1 || !keys.Items[0].Deleted || keys.Items[0].ID != 7 {
			t.Errorf("missing historical key: %+v", resp.AccessKeys)
		}
	})
}

func TestDashboardSectionFailures(t *testing.T) {
	for _, tc := range []struct {
		name     string
		failPath string
		keyError string
	}{
		{"list", "/api/access-keys/options", "AccessKey 列表暂时无法更新。"},
		{"usage", "/api/usage", ""},
		{"all keys", "keys", "AccessKey 用量暂时无法更新。"},
		{"single key", "key", ""},
		{"health", "/api/health", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, err := newApp(config{baseURL: "https://upstream.test"}, time.Now, transportFunc(func(r *http.Request) (*http.Response, error) {
				key := r.URL.Query().Get("access_key_id")
				if key != "" {
					if tc.failPath == "keys" || tc.failPath == "key" && key == "1" {
						return upstreamResponse(502, "private")
					}
					return upstreamData(`{}`)
				}
				if tc.failPath == r.URL.Path {
					return upstreamResponse(502, "private")
				}
				switch r.URL.Path {
				case "/api/access-keys/options":
					return upstreamData(`[{"id":1},{"id":2}]`)
				case "/api/usage":
					return upstreamData(`{"distributions":{"group":{"requests":{"items":[{"group_id":5}]}}}}`)
				case "/api/logs":
					if tc.failPath == "/api/usage" {
						t.Error("sampled without a report")
					}
				}
				return upstreamData(`{}`)
			}))
			if err != nil {
				t.Fatal(err)
			}
			preset, _ := period.Parse("24h")
			resp := a.dashboardData(t.Context(), preset)
			if resp.Concurrency.Data != nil || resp.Concurrency.Error != "并发数据暂时无法更新。" || resp.Concurrency.UpdatedAt != 0 {
				t.Errorf("missing concurrency became a reading: %+v", resp.Concurrency)
			}
			keys := resp.AccessKeys
			if keys.Error != tc.keyError || (keys.Data == nil) != (keys.Error != "") || (keys.UpdatedAt == 0) != (keys.Error != "") {
				t.Fatalf("key section=%+v", keys)
			}
			if keys.Data != nil {
				rows := keys.Data.Items
				if len(rows) != 2 || rows[0].Error != "" || (rows[1].Error != "") != (tc.failPath == "key") {
					t.Errorf("key rows=%+v", rows)
				}
			}
			if tc.failPath == "/api/usage" {
				if resp.Usage.Error != "用量统计暂时无法更新。" || resp.Usage.Data != nil || resp.Usage.UpdatedAt != 0 {
					t.Errorf("usage section=%+v", resp.Usage)
				}
			} else if u := resp.Usage.Data; u == nil || len(u.Rankings.Groups) != 1 || u.Rankings.Groups[0].Group.Name != "分组 #5" {
				t.Errorf("usage lost group fallback: %+v", resp.Usage)
			}
		})
	}
}

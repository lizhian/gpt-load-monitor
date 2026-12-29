package gptload

import (
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
)

func TestCredentialPaginationMustComplete(t *testing.T) {
	for _, tc := range []struct {
		name  string
		pages []string
		want  []int64
	}{
		{"legacy", []string{`{"items":[{"credential_id":5}]}`}, []int64{5}},
		{"no credentials", []string{`{"items":[]}`}, []int64{}},
		{"no inventory", []string{`{}`}, nil},
		{"null inventory", []string{`{"items":null}`}, nil},
		{"null row", []string{`{"items":[{"credential_id":1},null]}`}, nil},
		{"missing ID", []string{`{"items":[{}]}`}, nil},
		{"zero ID", []string{`{"items":[{"credential_id":0}]}`}, nil},
		{"negative ID", []string{`{"items":[{"credential_id":-1}]}`}, nil},
		{"last page omits metadata", []string{`{"pagination":{"total_pages":2},"items":[{"credential_id":1}]}`, `{"items":[{"credential_id":2}]}`}, []int64{1, 2}},
		{"middle page omits metadata", []string{`{"pagination":{"total_pages":3},"items":[{"credential_id":1}]}`, `{"items":[{"credential_id":2}]}`, `{"items":[{"credential_id":3}]}`}, []int64{1, 2, 3}},
		{"above page budget", []string{fmt.Sprintf(`{"pagination":{"total_pages":%d},"items":[{"credential_id":1}]}`, maxCredentialPages+1)}, nil},
		{"early empty page", []string{`{"pagination":{"total_pages":3},"items":[{"credential_id":1}]}`, `{"pagination":{"page":2,"total_pages":3},"items":[]}`}, nil},
		{"repeated page", []string{`{"pagination":{"page":1,"total_pages":2},"items":[{"credential_id":1}]}`, `{"pagination":{"page":1,"total_pages":2},"items":[{"credential_id":1}]}`}, nil},
		{"overlapping credentials", []string{`{"pagination":{"page":1,"total_pages":2},"items":[{"credential_id":1}]}`, `{"pagination":{"page":2,"total_pages":2},"items":[{"credential_id":1}]}`}, nil},
		{"declared rows missing", []string{`{"pagination":{"total_items":2,"total_pages":1},"items":[{"credential_id":1}]}`}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			client := New("https://upstream.test", "key", transportFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.URL.Query().Get("page") != strconv.Itoa(calls) || r.URL.Query().Get("page_size") != "100" {
					t.Errorf("unexpected query %q", r.URL.RawQuery)
				}
				if calls > len(tc.pages) {
					return nil, fmt.Errorf("read past last page")
				}
				body := `{"code":0,"data":` + tc.pages[calls-1] + `}`
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
			}))
			rows, _, err := client.GroupCredentials(t.Context(), 1)
			if calls != len(tc.pages) {
				t.Errorf("read %d pages, want %d", calls, len(tc.pages))
			}
			if tc.want == nil {
				if err == nil || rows != nil {
					t.Errorf("partial inventory accepted: rows=%d err=%v", len(rows), err)
				}
				return
			}
			if err != nil || len(rows) != len(tc.want) {
				t.Fatalf("rows=%d want=%d err=%v", len(rows), len(tc.want), err)
			}
			for i, id := range tc.want {
				if rows[i].ID != id {
					t.Errorf("row %d: got %d want %d", i, rows[i].ID, id)
				}
			}
		})
	}
}

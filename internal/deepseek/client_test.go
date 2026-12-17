package deepseek

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

func ptr[T any](v T) *T { return &v }

func newTestClient(t *testing.T, baseURL string, configure func(*Config)) *Client {
	t.Helper()
	cfg := Config{
		APIKey:         "sk-test-secret",
		BaseURL:        baseURL,
		MaxRetries:     0,
		RetryBaseDelay: time.Millisecond,
		UserAgent:      "deepseek-mcp/test",
	}
	if configure != nil {
		configure(&cfg)
	}
	client, err := NewClient(cfg)
	if err != nil {
		t.Fatalf("NewClient() error = %v", err)
	}
	return client
}

func decodeJSONBody(t *testing.T, r io.Reader) map[string]any {
	t.Helper()
	body, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("read request body: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("request body is not JSON: %v (body %q)", err, body)
	}
	return got
}

func TestSearchSuccess(t *testing.T) {
	var gotQuery map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method = %s, want POST", r.Method)
		}
		if r.URL.Path != "/proxy/v1/tools/search" {
			t.Errorf("path = %s, want /proxy/v1/tools/search", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer sk-test-secret" {
			t.Errorf("Authorization = %q", got)
		}
		if got := r.Header.Get("Content-Type"); got != "application/json" {
			t.Errorf("Content-Type = %q", got)
		}
		if got := r.Header.Get("Accept"); got != "application/json" {
			t.Errorf("Accept = %q", got)
		}
		if got := r.Header.Get("User-Agent"); got != "deepseek-mcp/test" {
			t.Errorf("User-Agent = %q", got)
		}
		gotQuery = decodeJSONBody(t, r.Body)

		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{
			"results": [
				{
					"rerank_score": 2.4,
					"title": "DeepSeek V4 模型发布",
					"url": "https://example.com/deepseek-v4",
					"snippet": "DeepSeek V4 已上线，支持工具调用与长上下文。",
					"summary": "DeepSeek 发布了 V4 模型。此次发布改进了工具调用与长上下文能力，适合 Agent 工作流。",
					"content": "DeepSeek V4 现已正式上线……",
					"site_name": "Example News",
					"site_icon": "https://example.com/favicon.ico",
					"date": "2026-06-01T00:00:00+00:00",
					"authority": 3
				},
				{
					"rerank_score": 0.5,
					"title": "No metadata",
					"url": "https://example.org/no-metadata",
					"snippet": "short",
					"summary": "long",
					"content": "",
					"site_name": null,
					"site_icon": null,
					"date": null,
					"authority": -1
				}
			]
		}`)
	}))
	defer server.Close()

	client := newTestClient(t, server.URL+"/proxy", nil)
	resp, err := client.Search(context.Background(), SearchRequest{
		Query:        "DeepSeek V4 模型 发布",
		Count:        ptr(5),
		OriQuestion:  ptr("DeepSeek 最近发布了什么模型？"),
		Localization: ptr("203.0.113.10"),
		NeedContent:  ptr(true),
	})
	if err != nil {
		t.Fatalf("Search() error = %v", err)
	}

	wantQuery := map[string]any{
		"query":        "DeepSeek V4 模型 发布",
		"count":        float64(5),
		"ori_question": "DeepSeek 最近发布了什么模型？",
		"localization": "203.0.113.10",
		"need_content": true,
	}
	if len(gotQuery) != len(wantQuery) {
		t.Errorf("request body = %#v, want %#v", gotQuery, wantQuery)
	}
	for key, want := range wantQuery {
		if got := gotQuery[key]; got != want {
			t.Errorf("request body[%q] = %#v, want %#v", key, got, want)
		}
	}

	if len(resp.Results) != 2 {
		t.Fatalf("len(Results) = %d, want 2", len(resp.Results))
	}
	first := resp.Results[0]
	if first.RerankScore != 2.4 || first.Title != "DeepSeek V4 模型发布" || first.URL != "https://example.com/deepseek-v4" {
		t.Errorf("first result basic fields = %+v", first)
	}
	if first.Snippet == "" || first.Summary == "" || first.Content == "" {
		t.Errorf("first result text fields are empty: %+v", first)
	}
	if first.SiteName == nil || *first.SiteName != "Example News" {
		t.Errorf("SiteName = %v, want Example News", first.SiteName)
	}
	if first.SiteIcon == nil || *first.SiteIcon != "https://example.com/favicon.ico" {
		t.Errorf("SiteIcon = %v", first.SiteIcon)
	}
	if first.Date == nil || *first.Date != "2026-06-01T00:00:00+00:00" {
		t.Errorf("Date = %v", first.Date)
	}
	if first.Authority != 3 {
		t.Errorf("Authority = %d, want 3", first.Authority)
	}

	second := resp.Results[1]
	if second.SiteName != nil || second.SiteIcon != nil || second.Date != nil {
		t.Errorf("null metadata was not preserved: %+v", second)
	}
	if second.Authority != -1 || second.Content != "" {
		t.Errorf("second result = %+v", second)
	}
}

func TestSearchMinimalRequestOmitsOptionalFields(t *testing.T) {
	var rawBody []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawBody, _ = io.ReadAll(r.Body)
		io.WriteString(w, `{"results":[]}`)
	}))
	defer server.Close()

	client := newTestClient(t, server.URL, nil)
	resp, err := client.Search(context.Background(), SearchRequest{Query: "golang"})
	if err != nil {
		t.Fatalf("Search() error = %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(rawBody, &got); err != nil {
		t.Fatalf("unmarshal request body: %v", err)
	}
	if len(got) != 1 || got["query"] != "golang" {
		t.Errorf("request body = %s, want only query", rawBody)
	}
	if resp.Results == nil {
		t.Error("Results is nil, want an empty non-nil slice")
	}
	if len(resp.Results) != 0 {
		t.Errorf("len(Results) = %d, want 0", len(resp.Results))
	}
}

func TestSearchNormalizesNullResults(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"results":null}`)
	}))
	defer server.Close()

	client := newTestClient(t, server.URL, nil)
	resp, err := client.Search(context.Background(), SearchRequest{Query: "golang"})
	if err != nil {
		t.Fatalf("Search() error = %v", err)
	}
	if resp.Results == nil || len(resp.Results) != 0 {
		t.Errorf("Results = %#v, want empty non-nil slice", resp.Results)
	}
}

func TestFetchSuccess(t *testing.T) {
	var gotBody map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method = %s, want POST", r.Method)
		}
		if r.URL.Path != "/v1/tools/fetch" {
			t.Errorf("path = %s, want /v1/tools/fetch", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer sk-test-secret" {
			t.Errorf("Authorization = %q", got)
		}
		if got := r.Header.Get("Content-Type"); got != "application/json" {
			t.Errorf("Content-Type = %q", got)
		}
		gotBody = decodeJSONBody(t, r.Body)
		io.WriteString(w, `{"title":"Example article","content":"# Example article\n\nArticle content.","ignored":"value"}`)
	}))
	defer server.Close()

	client := newTestClient(t, server.URL+"/v1/", nil)
	resp, err := client.Fetch(context.Background(), FetchRequest{URL: "https://example.com/article"})
	if err != nil {
		t.Fatalf("Fetch() error = %v", err)
	}
	if len(gotBody) != 1 || gotBody["url"] != "https://example.com/article" {
		t.Errorf("request body = %#v, want only url", gotBody)
	}
	if resp.Title != "Example article" {
		t.Errorf("Title = %q", resp.Title)
	}
	if resp.Content != "# Example article\n\nArticle content." {
		t.Errorf("Content = %q", resp.Content)
	}
}

func TestToolEndpoints(t *testing.T) {
	tests := []struct {
		name       string
		base       string
		wantSearch string
		wantFetch  string
	}{
		{
			name:       "root",
			base:       "https://api.deepseek.com",
			wantSearch: "https://api.deepseek.com/v1/tools/search",
			wantFetch:  "https://api.deepseek.com/v1/tools/fetch",
		},
		{
			name:       "root trailing slash",
			base:       "https://api.deepseek.com/",
			wantSearch: "https://api.deepseek.com/v1/tools/search",
			wantFetch:  "https://api.deepseek.com/v1/tools/fetch",
		},
		{
			name:       "v1",
			base:       "https://api.deepseek.com/v1",
			wantSearch: "https://api.deepseek.com/v1/tools/search",
			wantFetch:  "https://api.deepseek.com/v1/tools/fetch",
		},
		{
			name:       "v1 trailing slash",
			base:       "https://api.deepseek.com/v1/",
			wantSearch: "https://api.deepseek.com/v1/tools/search",
			wantFetch:  "https://api.deepseek.com/v1/tools/fetch",
		},
		{
			name:       "path prefix",
			base:       "https://proxy.example.com/deepseek",
			wantSearch: "https://proxy.example.com/deepseek/v1/tools/search",
			wantFetch:  "https://proxy.example.com/deepseek/v1/tools/fetch",
		},
		{
			name:       "path prefix with v1",
			base:       "https://proxy.example.com/deepseek/v1/",
			wantSearch: "https://proxy.example.com/deepseek/v1/tools/search",
			wantFetch:  "https://proxy.example.com/deepseek/v1/tools/fetch",
		},
		{
			name:       "http and port",
			base:       "http://127.0.0.1:8080",
			wantSearch: "http://127.0.0.1:8080/v1/tools/search",
			wantFetch:  "http://127.0.0.1:8080/v1/tools/fetch",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			search, fetch, err := toolEndpoints(tt.base)
			if err != nil {
				t.Fatalf("toolEndpoints(%q) error = %v", tt.base, err)
			}
			if search != tt.wantSearch {
				t.Errorf("search = %q, want %q", search, tt.wantSearch)
			}
			if fetch != tt.wantFetch {
				t.Errorf("fetch = %q, want %q", fetch, tt.wantFetch)
			}
		})
	}

	for _, base := range []string{
		"",
		"ftp://example.com",
		"api.deepseek.com",
		"https://",
		"http://:8080",
		"https://user:pass@example.com",
		"https://example.com?x=1",
		"https://example.com#frag",
		"://bad",
	} {
		t.Run("invalid "+base, func(t *testing.T) {
			if _, _, err := toolEndpoints(base); err == nil {
				t.Errorf("toolEndpoints(%q) succeeded, want error", base)
			}
		})
	}
}

func TestNewClientConfig(t *testing.T) {
	client, err := NewClient(Config{APIKey: "  sk-test-secret  "})
	if err != nil {
		t.Fatalf("NewClient() error = %v", err)
	}
	if client.searchURL != "https://api.deepseek.com/v1/tools/search" {
		t.Errorf("searchURL = %q", client.searchURL)
	}
	if client.fetchURL != "https://api.deepseek.com/v1/tools/fetch" {
		t.Errorf("fetchURL = %q", client.fetchURL)
	}
	if client.userAgent != "deepseek-mcp" {
		t.Errorf("userAgent = %q", client.userAgent)
	}
	if client.maxRetries != 0 {
		t.Errorf("maxRetries = %d, want 0", client.maxRetries)
	}
	if client.retryBaseDelay != DefaultRetryBaseDelay {
		t.Errorf("retryBaseDelay = %v, want %v", client.retryBaseDelay, DefaultRetryBaseDelay)
	}
	if client.httpClient.Timeout != DefaultTimeout {
		t.Errorf("Timeout = %v, want %v", client.httpClient.Timeout, DefaultTimeout)
	}

	tests := []struct {
		name string
		cfg  Config
	}{
		{name: "missing key", cfg: Config{}},
		{name: "blank key", cfg: Config{APIKey: "   "}},
		{name: "key with space", cfg: Config{APIKey: "sk test"}},
		{name: "key with newline", cfg: Config{APIKey: "sk-test\nX-Injected: yes"}},
		{name: "invalid base scheme", cfg: Config{APIKey: "sk-test", BaseURL: "ftp://example.com"}},
		{name: "base with credentials", cfg: Config{APIKey: "sk-test", BaseURL: "https://user:pass@example.com"}},
		{name: "negative timeout", cfg: Config{APIKey: "sk-test", Timeout: -time.Second}},
		{name: "negative retries", cfg: Config{APIKey: "sk-test", MaxRetries: -1}},
		{name: "too many retries", cfg: Config{APIKey: "sk-test", MaxRetries: maxRetriesLimit + 1}},
		{name: "negative retry delay", cfg: Config{APIKey: "sk-test", RetryBaseDelay: -time.Second}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := NewClient(tt.cfg); err == nil {
				t.Error("NewClient() succeeded, want error")
			}
		})
	}
}

func TestValidateSearchRequest(t *testing.T) {
	valid := []SearchRequest{
		{Query: "golang"},
		{Query: " golang "},
		{Query: strings.Repeat("中", MaxQueryRunes)},
		{Query: "golang", Count: ptr(MinCount)},
		{Query: "golang", Count: ptr(MaxCount)},
		{Query: "golang", OriQuestion: ptr("x")},
		{Query: "golang", OriQuestion: ptr(strings.Repeat("问", MaxOriQuestionRunes))},
		{Query: "golang", Localization: ptr("")},
	}
	for i, req := range valid {
		if err := ValidateSearchRequest(req); err != nil {
			t.Errorf("valid[%d] returned error: %v", i, err)
		}
	}

	invalid := []SearchRequest{
		{Query: ""},
		{Query: " \t\n "},
		{Query: strings.Repeat("中", MaxQueryRunes+1)},
		{Query: "golang", Count: ptr(MinCount - 1)},
		{Query: "golang", Count: ptr(MaxCount + 1)},
		{Query: "golang", OriQuestion: ptr("")},
		{Query: "golang", OriQuestion: ptr(strings.Repeat("问", MaxOriQuestionRunes+1))},
	}
	for i, req := range invalid {
		if err := ValidateSearchRequest(req); err == nil {
			t.Errorf("invalid[%d] (%+v) returned nil error", i, req)
		}
	}
}

func TestValidateFetchURL(t *testing.T) {
	longestValid := "https://example.com/" + strings.Repeat("a", MaxURLBytes-len("https://example.com/"))
	if len(longestValid) != MaxURLBytes {
		t.Fatalf("test setup: longestValid length = %d", len(longestValid))
	}
	valid := []string{
		"https://example.com",
		"http://example.com/path?q=1#frag",
		"https://example.com:8443/a%20b",
		"HTTPS://EXAMPLE.COM/Path",
		"https://[2001:db8::1]/x",
		"https://例子.测试/路径",
		longestValid,
	}
	for _, raw := range valid {
		if err := ValidateFetchURL(raw); err != nil {
			t.Errorf("ValidateFetchURL(%q) returned error: %v", raw, err)
		}
	}

	invalid := []string{
		"",
		" https://example.com",
		"https://example.com ",
		"https://example.com/a b",
		"ftp://example.com",
		"example.com",
		"//example.com",
		"/relative",
		"https://",
		"http:///path",
		"https://user:pass@example.com",
		"https://user@example.com",
		"https://@example.com",
		"file:///etc/passwd",
		"javascript:alert(1)",
		"https://example.com:badport",
		"https://exa mple.com",
		"https://example.com/\n",
		longestValid + "a",
	}
	for _, raw := range invalid {
		if err := ValidateFetchURL(raw); err == nil {
			t.Errorf("ValidateFetchURL(%q) returned nil error", raw)
		}
	}
}

func TestInvalidRequestsNeverReachServer(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		io.WriteString(w, `{"results":[]}`)
	}))
	defer server.Close()

	client := newTestClient(t, server.URL, nil)
	if _, err := client.Search(context.Background(), SearchRequest{Query: "x", Count: ptr(0)}); err == nil {
		t.Error("Search() with count 0 succeeded, want error")
	}
	if _, err := client.Fetch(context.Background(), FetchRequest{URL: "ftp://example.com"}); err == nil {
		t.Error("Fetch() with ftp URL succeeded, want error")
	}
	if got := calls.Load(); got != 0 {
		t.Errorf("server calls = %d, want 0", got)
	}
}

func TestRetriesTransientStatuses(t *testing.T) {
	tests := []struct {
		name         string
		statuses     []int
		wantAttempts int32
		wantErr      bool
		wantStatus   int
	}{
		{name: "408 then success", statuses: []int{408, 200}, wantAttempts: 2},
		{name: "429 then success", statuses: []int{429, 200}, wantAttempts: 2},
		{name: "429 500 then success", statuses: []int{429, 500, 200}, wantAttempts: 3},
		{name: "500 then success", statuses: []int{500, 200}, wantAttempts: 2},
		{name: "501 then success", statuses: []int{501, 200}, wantAttempts: 2},
		{name: "504 then success", statuses: []int{504, 200}, wantAttempts: 2},
		{name: "retries exhausted", statuses: []int{500, 500, 500}, wantAttempts: 3, wantErr: true, wantStatus: 500},
		{name: "retry then non-retryable", statuses: []int{503, 400}, wantAttempts: 2, wantErr: true, wantStatus: 400},
		{name: "400 is not retried", statuses: []int{400}, wantAttempts: 1, wantErr: true, wantStatus: 400},
		{name: "401 is not retried", statuses: []int{401}, wantAttempts: 1, wantErr: true, wantStatus: 401},
		{name: "402 is not retried", statuses: []int{402}, wantAttempts: 1, wantErr: true, wantStatus: 402},
		{name: "403 is not retried", statuses: []int{403}, wantAttempts: 1, wantErr: true, wantStatus: 403},
		{name: "404 is not retried", statuses: []int{404}, wantAttempts: 1, wantErr: true, wantStatus: 404},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := int(calls.Add(1)) - 1
				if n >= len(tt.statuses) {
					n = len(tt.statuses) - 1
				}
				status := tt.statuses[n]
				w.Header().Set("Content-Type", "application/json")
				if status == http.StatusOK {
					io.WriteString(w, `{"results":[]}`)
					return
				}
				w.Header().Set("Retry-After", "0")
				w.WriteHeader(status)
				fmt.Fprintf(w, `{"error":{"message":"status %d","type":"test_error","param":null,"code":"test_error"}}`, status)
			}))
			defer server.Close()

			client := newTestClient(t, server.URL, func(cfg *Config) {
				cfg.MaxRetries = 2
				cfg.RetryBaseDelay = time.Millisecond
			})
			resp, err := client.Search(context.Background(), SearchRequest{Query: "golang"})

			if got := calls.Load(); got != tt.wantAttempts {
				t.Errorf("attempts = %d, want %d", got, tt.wantAttempts)
			}
			if tt.wantErr {
				if err == nil {
					t.Fatalf("Search() succeeded, want error (resp %+v)", resp)
				}
				var apiErr *APIError
				if !errors.As(err, &apiErr) {
					t.Fatalf("error type = %T, want *APIError (%v)", err, err)
				}
				if apiErr.StatusCode != tt.wantStatus {
					t.Errorf("StatusCode = %d, want %d", apiErr.StatusCode, tt.wantStatus)
				}
				return
			}
			if err != nil {
				t.Fatalf("Search() error = %v", err)
			}
			if resp == nil || len(resp.Results) != 0 {
				t.Errorf("resp = %+v, want empty results", resp)
			}
		})
	}
}

func TestRetryBackoffAndSleep(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) < 3 {
			w.WriteHeader(http.StatusInternalServerError)
			io.WriteString(w, `{"error":{"message":"boom","type":"server_error","code":"server_error"}}`)
			return
		}
		io.WriteString(w, `{"results":[]}`)
	}))
	defer server.Close()

	client := newTestClient(t, server.URL, func(cfg *Config) {
		cfg.MaxRetries = 2
		cfg.RetryBaseDelay = 5 * time.Millisecond
	})
	var delays []time.Duration
	client.sleep = func(ctx context.Context, d time.Duration) error {
		delays = append(delays, d)
		return nil
	}

	if _, err := client.Search(context.Background(), SearchRequest{Query: "golang"}); err != nil {
		t.Fatalf("Search() error = %v", err)
	}
	if len(delays) != 2 || delays[0] != 5*time.Millisecond || delays[1] != 10*time.Millisecond {
		t.Errorf("sleep delays = %v, want [5ms 10ms]", delays)
	}
}

func TestRetryWaitHonorsContextCancellation(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Retry-After", "30")
		w.WriteHeader(http.StatusTooManyRequests)
		io.WriteString(w, `{"error":{"message":"slow down","type":"rate_limit_error","code":"rate_limit_error"}}`)
	}))
	defer server.Close()

	client := newTestClient(t, server.URL, func(cfg *Config) {
		cfg.MaxRetries = 2
	})
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, err := client.Search(ctx, SearchRequest{Query: "golang"})
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("Search() succeeded, want error")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("error = %v, want context.DeadlineExceeded", err)
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("attempts = %d, want 1", got)
	}
	if elapsed > 2*time.Second {
		t.Errorf("Search() took %v, want prompt cancellation", elapsed)
	}
}

func TestRetryDelay(t *testing.T) {
	base := 500 * time.Millisecond
	tests := []struct {
		name       string
		retryAfter string
		attempt    int
		want       time.Duration
	}{
		{name: "no header first retry", retryAfter: "", attempt: 0, want: 500 * time.Millisecond},
		{name: "no header second retry", retryAfter: "", attempt: 1, want: time.Second},
		{name: "no header third retry", retryAfter: "", attempt: 2, want: 2 * time.Second},
		{name: "seconds", retryAfter: "2", attempt: 0, want: 2 * time.Second},
		{name: "surrounding spaces", retryAfter: " 3 ", attempt: 0, want: 3 * time.Second},
		{name: "zero", retryAfter: "0", attempt: 0, want: 0},
		{name: "negative", retryAfter: "-5", attempt: 0, want: 0},
		{name: "capped", retryAfter: "999", attempt: 0, want: maxRetryAfter},
		{name: "huge number", retryAfter: "999999999999999999999", attempt: 1, want: time.Second},
		{name: "invalid falls back", retryAfter: "soon", attempt: 1, want: time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := retryDelay(tt.retryAfter, tt.attempt, base); got != tt.want {
				t.Errorf("retryDelay(%q, %d) = %v, want %v", tt.retryAfter, tt.attempt, got, tt.want)
			}
		})
	}

	future := time.Now().Add(5 * time.Second).UTC().Format(http.TimeFormat)
	if got := retryDelay(future, 0, base); got < 3*time.Second || got > 6*time.Second {
		t.Errorf("retryDelay(HTTP-date +5s) = %v, want about 5s", got)
	}
	past := time.Now().Add(-5 * time.Second).UTC().Format(http.TimeFormat)
	if got := retryDelay(past, 0, base); got != 0 {
		t.Errorf("retryDelay(past HTTP-date) = %v, want 0", got)
	}
}

func TestAPIErrorFromResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		io.WriteString(w, `{"error":{"message":"Authentication Fails, Your api key is invalid","type":"authentication_error","param":null,"code":"invalid_request_error"}}`)
	}))
	defer server.Close()

	client := newTestClient(t, server.URL, nil)
	_, err := client.Search(context.Background(), SearchRequest{Query: "golang"})
	if err == nil {
		t.Fatal("Search() succeeded, want error")
	}

	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("error type = %T, want *APIError", err)
	}
	if apiErr.StatusCode != http.StatusUnauthorized {
		t.Errorf("StatusCode = %d, want 401", apiErr.StatusCode)
	}
	if apiErr.Code != "invalid_request_error" || apiErr.Type != "authentication_error" {
		t.Errorf("Code = %q, Type = %q", apiErr.Code, apiErr.Type)
	}
	if apiErr.Message != "Authentication Fails, Your api key is invalid" {
		t.Errorf("Message = %q", apiErr.Message)
	}

	want := "DeepSeek API returned HTTP 401 Unauthorized (invalid_request_error): Authentication Fails, Your api key is invalid"
	if err.Error() != want {
		t.Errorf("error = %q, want %q", err.Error(), want)
	}
	if strings.Contains(err.Error(), "sk-test-secret") {
		t.Errorf("error leaks API key: %q", err.Error())
	}
}

func TestNewAPIErrorParsing(t *testing.T) {
	tests := []struct {
		name       string
		status     int
		body       string
		wantCode   string
		wantType   string
		wantMsg    string
		wantErrStr string
	}{
		{
			name:       "documented error body",
			status:     http.StatusBadRequest,
			body:       `{"error":{"message":"'count' must be between 1 and 50","type":"invalid_request_error","param":null,"code":"invalid_request_error"}}`,
			wantCode:   "invalid_request_error",
			wantType:   "invalid_request_error",
			wantMsg:    "'count' must be between 1 and 50",
			wantErrStr: "DeepSeek API returned HTTP 400 Bad Request (invalid_request_error): 'count' must be between 1 and 50",
		},
		{
			name:       "numeric code",
			status:     http.StatusTooManyRequests,
			body:       `{"error":{"message":"slow down","code":429}}`,
			wantCode:   "429",
			wantMsg:    "slow down",
			wantErrStr: "DeepSeek API returned HTTP 429 Too Many Requests (429): slow down",
		},
		{
			name:       "type as fallback code",
			status:     http.StatusForbidden,
			body:       `{"error":{"message":"blocked","type":"policy_error","code":null}}`,
			wantType:   "policy_error",
			wantMsg:    "blocked",
			wantErrStr: "DeepSeek API returned HTTP 403 Forbidden (policy_error): blocked",
		},
		{
			name:       "non-json body",
			status:     http.StatusBadGateway,
			body:       "<html>\n  <body>Bad gateway from proxy</body>\n</html>",
			wantMsg:    "<html> <body>Bad gateway from proxy</body> </html>",
			wantErrStr: "DeepSeek API returned HTTP 502 Bad Gateway: <html> <body>Bad gateway from proxy</body> </html>",
		},
		{
			name:       "empty body",
			status:     http.StatusInternalServerError,
			body:       "",
			wantErrStr: "DeepSeek API returned HTTP 500 Internal Server Error",
		},
		{
			name:       "truncated html body",
			status:     http.StatusGatewayTimeout,
			body:       strings.Repeat("x", maxErrorBodyRunes+50),
			wantMsg:    strings.Repeat("x", maxErrorBodyRunes) + "...",
			wantErrStr: "DeepSeek API returned HTTP 504 Gateway Timeout: " + strings.Repeat("x", maxErrorBodyRunes) + "...",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			apiErr := newAPIError(tt.status, []byte(tt.body))
			if apiErr.StatusCode != tt.status {
				t.Errorf("StatusCode = %d, want %d", apiErr.StatusCode, tt.status)
			}
			if apiErr.Code != tt.wantCode {
				t.Errorf("Code = %q, want %q", apiErr.Code, tt.wantCode)
			}
			if apiErr.Type != tt.wantType {
				t.Errorf("Type = %q, want %q", apiErr.Type, tt.wantType)
			}
			if apiErr.Message != tt.wantMsg {
				t.Errorf("Message = %q, want %q", apiErr.Message, tt.wantMsg)
			}
			if got := apiErr.Error(); got != tt.wantErrStr {
				t.Errorf("Error() = %q, want %q", got, tt.wantErrStr)
			}
		})
	}
}

func TestMalformedSuccessResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `<html>not json</html>`)
	}))
	defer server.Close()

	client := newTestClient(t, server.URL, nil)
	if _, err := client.Search(context.Background(), SearchRequest{Query: "golang"}); err == nil || !strings.Contains(err.Error(), "decode DeepSeek search response") {
		t.Errorf("Search() error = %v, want decode error", err)
	}
	if _, err := client.Fetch(context.Background(), FetchRequest{URL: "https://example.com"}); err == nil || !strings.Contains(err.Error(), "decode DeepSeek fetch response") {
		t.Errorf("Fetch() error = %v, want decode error", err)
	}
}

func TestResponseSizeLimit(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		io.WriteString(w, `{"results":[`+strings.Repeat(" ", 100)+`]}`)
	}))
	defer server.Close()

	client := newTestClient(t, server.URL, func(cfg *Config) {
		cfg.MaxRetries = 2
	})
	client.maxResponseBytes = 32

	_, err := client.Search(context.Background(), SearchRequest{Query: "golang"})
	if err == nil || !strings.Contains(err.Error(), "exceeds the 32-byte limit") {
		t.Fatalf("Search() error = %v, want size limit error", err)
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("attempts = %d, want 1 (200 responses are not retried)", got)
	}
}

func TestClientTimeout(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	}))
	defer server.Close()
	defer close(release)

	client := newTestClient(t, server.URL, func(cfg *Config) {
		cfg.Timeout = 40 * time.Millisecond
		cfg.MaxRetries = 2
	})

	start := time.Now()
	_, err := client.Search(context.Background(), SearchRequest{Query: "golang"})
	if err == nil {
		t.Fatal("Search() succeeded, want timeout error")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("error = %v, want context.DeadlineExceeded", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("Search() took %v, want about the configured timeout", elapsed)
	}
}

func TestCanceledContext(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("server was called for a canceled context")
	}))
	defer server.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	client := newTestClient(t, server.URL, nil)
	_, err := client.Search(ctx, SearchRequest{Query: "golang"})
	if err == nil || !errors.Is(err, context.Canceled) {
		t.Errorf("Search() error = %v, want context.Canceled", err)
	}
}

func TestCompactSnippetDoesNotSplitRunes(t *testing.T) {
	got := compactSnippet([]byte("中 文\n测 试"), 3)
	if !utf8.ValidString(got) {
		t.Fatalf("compactSnippet returned invalid UTF-8: %q", got)
	}
	if got != "中 文..." {
		t.Errorf("compactSnippet() = %q, want %q", got, "中 文...")
	}
}

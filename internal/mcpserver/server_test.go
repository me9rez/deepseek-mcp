package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/me9rez/deepseek-mcp/internal/deepseek"
)

func ptr[T any](v T) *T { return &v }

type fakeToolClient struct {
	mu          sync.Mutex
	searchFn    func(context.Context, deepseek.SearchRequest) (*deepseek.SearchResponse, error)
	fetchFn     func(context.Context, deepseek.FetchRequest) (*deepseek.FetchResponse, error)
	searchCalls []deepseek.SearchRequest
	fetchCalls  []deepseek.FetchRequest
}

func (f *fakeToolClient) Search(ctx context.Context, req deepseek.SearchRequest) (*deepseek.SearchResponse, error) {
	f.mu.Lock()
	f.searchCalls = append(f.searchCalls, req)
	fn := f.searchFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, req)
	}
	return &deepseek.SearchResponse{Results: []deepseek.SearchResult{}}, nil
}

func (f *fakeToolClient) Fetch(ctx context.Context, req deepseek.FetchRequest) (*deepseek.FetchResponse, error) {
	f.mu.Lock()
	f.fetchCalls = append(f.fetchCalls, req)
	fn := f.fetchFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, req)
	}
	return &deepseek.FetchResponse{}, nil
}

func (f *fakeToolClient) searchRequests() []deepseek.SearchRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.searchCalls)
}

func (f *fakeToolClient) fetchRequests() []deepseek.FetchRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.fetchCalls)
}

func newTestSession(t *testing.T, client ToolClient) *mcp.ClientSession {
	t.Helper()
	ctx := context.Background()
	srv := New(client, "test-version")
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	serverSession, err := srv.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatalf("server.Connect() error = %v", err)
	}
	clientSession, err := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1.0.0"}, nil).Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatalf("client.Connect() error = %v", err)
	}
	t.Cleanup(func() {
		_ = clientSession.Close()
		_ = serverSession.Wait()
	})
	return clientSession
}

func callTool(t *testing.T, session *mcp.ClientSession, name string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("CallTool(%s) protocol error = %v", name, err)
	}
	if res == nil {
		t.Fatalf("CallTool(%s) returned nil result", name)
	}
	return res
}

func resultText(res *mcp.CallToolResult) string {
	var b strings.Builder
	for _, content := range res.Content {
		if text, ok := content.(*mcp.TextContent); ok {
			b.WriteString(text.Text)
		}
	}
	return b.String()
}

func structured[T any](t *testing.T, res *mcp.CallToolResult) T {
	t.Helper()
	var out T
	if res.StructuredContent == nil {
		t.Fatalf("StructuredContent is nil; content = %q", resultText(res))
	}
	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatalf("marshal StructuredContent: %v", err)
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal StructuredContent %s: %v", raw, err)
	}
	return out
}

type schemaView struct {
	Type                 any                   `json:"type"`
	Description          string                `json:"description"`
	Properties           map[string]schemaView `json:"properties"`
	Required             []string              `json:"required"`
	AdditionalProperties *bool                 `json:"additionalProperties"`
	Items                *schemaView           `json:"items"`
	Minimum              *float64              `json:"minimum"`
	Maximum              *float64              `json:"maximum"`
	MinLength            *int                  `json:"minLength"`
	MaxLength            *int                  `json:"maxLength"`
}

func parseSchema(t *testing.T, raw any) schemaView {
	t.Helper()
	data, err := json.Marshal(raw)
	if err != nil {
		t.Fatalf("marshal schema: %v", err)
	}
	var view schemaView
	if err := json.Unmarshal(data, &view); err != nil {
		t.Fatalf("unmarshal schema %s: %v", data, err)
	}
	return view
}

func TestInitializeAndListTools(t *testing.T) {
	session := newTestSession(t, &fakeToolClient{})

	init := session.InitializeResult()
	if init == nil {
		t.Fatal("InitializeResult() is nil")
	}
	if init.ServerInfo == nil || init.ServerInfo.Name != ServerName || init.ServerInfo.Version != "test-version" {
		t.Errorf("ServerInfo = %+v", init.ServerInfo)
	}
	if init.Instructions != serverInstructions {
		t.Errorf("Instructions = %q, want serverInstructions", init.Instructions)
	}
	if init.Capabilities == nil || init.Capabilities.Tools == nil {
		t.Fatalf("Capabilities = %+v, want tools capability", init.Capabilities)
	}
	if init.Capabilities.Logging != nil {
		t.Errorf("Capabilities.Logging = %+v, want nil", init.Capabilities.Logging)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	list, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools() error = %v", err)
	}
	if len(list.Tools) != 2 {
		t.Fatalf("len(Tools) = %d, want 2", len(list.Tools))
	}

	tools := make(map[string]*mcp.Tool, len(list.Tools))
	names := make([]string, 0, len(list.Tools))
	for _, tool := range list.Tools {
		tools[tool.Name] = tool
		names = append(names, tool.Name)
	}
	// Tools are exposed without a server prefix: MCP clients add the server
	// (MCP) name themselves, e.g. mcp__deepseek__web_search.
	slices.Sort(names)
	if want := []string{"web_fetch", "web_search"}; !slices.Equal(names, want) {
		t.Fatalf("tool names = %v, want %v", names, want)
	}

	search := tools[SearchToolName]
	if search == nil {
		t.Fatalf("tool %q not listed", SearchToolName)
	}
	if search.Title != "DeepSeek Web Search" {
		t.Errorf("search.Title = %q", search.Title)
	}
	if search.Description != searchToolDescription {
		t.Errorf("search.Description differs from searchToolDescription")
	}
	if search.Annotations == nil {
		t.Fatal("search.Annotations is nil")
	}
	if !search.Annotations.ReadOnlyHint || search.Annotations.OpenWorldHint == nil || !*search.Annotations.OpenWorldHint || search.Annotations.IdempotentHint {
		t.Errorf("search annotations = %+v", search.Annotations)
	}
	if search.Annotations.DestructiveHint == nil || *search.Annotations.DestructiveHint {
		t.Errorf("search destructive hint = %v, want false", search.Annotations.DestructiveHint)
	}

	searchInput := parseSchema(t, search.InputSchema)
	if searchInput.Type != "object" {
		t.Errorf("search input type = %v, want object", searchInput.Type)
	}
	if searchInput.AdditionalProperties == nil || *searchInput.AdditionalProperties {
		t.Errorf("search input additionalProperties = %v, want false", searchInput.AdditionalProperties)
	}
	if !slices.Equal(searchInput.Required, []string{"query"}) {
		t.Errorf("search required = %v, want [query]", searchInput.Required)
	}
	wantSearchProps := []string{"query", "count", "ori_question", "localization", "need_content"}
	if len(searchInput.Properties) != len(wantSearchProps) {
		t.Errorf("search properties = %v, want %v", reflect.ValueOf(searchInput.Properties).MapKeys(), wantSearchProps)
	}
	for _, name := range wantSearchProps {
		prop, ok := searchInput.Properties[name]
		if !ok {
			t.Errorf("search input missing property %q", name)
			continue
		}
		if prop.Description == "" {
			t.Errorf("search property %q has no description", name)
		}
	}
	query := searchInput.Properties["query"]
	if query.Type != "string" || query.MinLength == nil || *query.MinLength != 1 || query.MaxLength == nil || *query.MaxLength != deepseek.MaxQueryRunes {
		t.Errorf("query schema = %+v", query)
	}
	count := searchInput.Properties["count"]
	if count.Type != "integer" || count.Minimum == nil || *count.Minimum != 1 || count.Maximum == nil || *count.Maximum != 50 {
		t.Errorf("count schema = %+v", count)
	}
	ori := searchInput.Properties["ori_question"]
	if ori.Type != "string" || ori.MinLength == nil || *ori.MinLength != 1 || ori.MaxLength == nil || *ori.MaxLength != 128 {
		t.Errorf("ori_question schema = %+v", ori)
	}
	if loc := searchInput.Properties["localization"]; loc.Type != "string" {
		t.Errorf("localization schema = %+v", loc)
	}
	if need := searchInput.Properties["need_content"]; need.Type != "boolean" {
		t.Errorf("need_content schema = %+v", need)
	}

	searchOutput := parseSchema(t, search.OutputSchema)
	if !slices.Equal(searchOutput.Required, []string{"results"}) {
		t.Errorf("search output required = %v, want [results]", searchOutput.Required)
	}
	results := searchOutput.Properties["results"]
	if results.Type != "array" || results.Items == nil {
		t.Fatalf("search output results schema = %+v", results)
	}
	if results.Items.Type != "object" {
		t.Errorf("search result item type = %v, want object", results.Items.Type)
	}
	wantResultProps := []string{"rerank_score", "title", "url", "snippet", "summary", "content", "site_name", "site_icon", "date", "authority"}
	for _, name := range wantResultProps {
		if _, ok := results.Items.Properties[name]; !ok {
			t.Errorf("search result schema missing property %q", name)
		}
		if !slices.Contains(results.Items.Required, name) {
			t.Errorf("search result required = %v, missing %q", results.Items.Required, name)
		}
	}

	fetch := tools[FetchToolName]
	if fetch == nil {
		t.Fatalf("tool %q not listed", FetchToolName)
	}
	if fetch.Title != "DeepSeek Web Fetch" {
		t.Errorf("fetch.Title = %q", fetch.Title)
	}
	if fetch.Description != fetchToolDescription {
		t.Errorf("fetch.Description differs from fetchToolDescription")
	}
	if fetch.Annotations == nil {
		t.Fatal("fetch.Annotations is nil")
	}
	if !fetch.Annotations.ReadOnlyHint || fetch.Annotations.OpenWorldHint == nil || !*fetch.Annotations.OpenWorldHint || !fetch.Annotations.IdempotentHint {
		t.Errorf("fetch annotations = %+v", fetch.Annotations)
	}
	if fetch.Annotations.DestructiveHint == nil || *fetch.Annotations.DestructiveHint {
		t.Errorf("fetch destructive hint = %v, want false", fetch.Annotations.DestructiveHint)
	}

	fetchInput := parseSchema(t, fetch.InputSchema)
	if !slices.Equal(fetchInput.Required, []string{"url"}) {
		t.Errorf("fetch required = %v, want [url]", fetchInput.Required)
	}
	if len(fetchInput.Properties) != 1 {
		t.Errorf("fetch properties = %v, want only url", fetchInput.Properties)
	}
	urlProp := fetchInput.Properties["url"]
	if urlProp.Type != "string" || urlProp.MaxLength == nil || *urlProp.MaxLength != deepseek.MaxURLBytes || urlProp.Description == "" {
		t.Errorf("url schema = %+v", urlProp)
	}

	fetchOutput := parseSchema(t, fetch.OutputSchema)
	if !slices.Equal(fetchOutput.Required, []string{"title", "content"}) {
		t.Errorf("fetch output required = %v, want [title content]", fetchOutput.Required)
	}
	if len(fetchOutput.Properties) != 2 {
		t.Errorf("fetch output properties = %v, want title and content", fetchOutput.Properties)
	}
}

func TestSearchToolSuccess(t *testing.T) {
	fake := &fakeToolClient{
		searchFn: func(_ context.Context, req deepseek.SearchRequest) (*deepseek.SearchResponse, error) {
			return &deepseek.SearchResponse{Results: []deepseek.SearchResult{
				{
					RerankScore: 2.65,
					Title:       "DeepSeek V4 发布",
					URL:         "https://example.com/deepseek-v4",
					Snippet:     "短摘要",
					Summary:     "长摘要，适合给模型阅读。",
					Content:     "# Page\n\n正文内容。",
					SiteName:    ptr("DeepSeek"),
					SiteIcon:    ptr("https://example.com/favicon.ico"),
					Date:        ptr("2026-06-01T00:00:00+00:00"),
					Authority:   3,
				},
				{
					RerankScore: 0.5,
					Title:       "Second result",
					URL:         "https://example.org/second",
					Snippet:     "only snippet",
					Summary:     "",
					Content:     "",
					Authority:   -1,
				},
			}}, nil
		},
	}
	session := newTestSession(t, fake)

	res := callTool(t, session, SearchToolName, map[string]any{
		"query":        "DeepSeek V4 发布",
		"count":        5,
		"ori_question": "DeepSeek 最近发布了什么？",
		"localization": "203.0.113.10",
		"need_content": true,
	})
	if res.IsError {
		t.Fatalf("search returned IsError: %s", resultText(res))
	}

	requests := fake.searchRequests()
	if len(requests) != 1 {
		t.Fatalf("search calls = %d, want 1", len(requests))
	}
	gotReq := requests[0]
	wantReq := deepseek.SearchRequest{
		Query:        "DeepSeek V4 发布",
		Count:        ptr(5),
		OriQuestion:  ptr("DeepSeek 最近发布了什么？"),
		Localization: ptr("203.0.113.10"),
		NeedContent:  ptr(true),
	}
	if !reflect.DeepEqual(gotReq, wantReq) {
		t.Errorf("Search request = %+v, want %+v", gotReq, wantReq)
	}

	out := structured[SearchOutput](t, res)
	if len(out.Results) != 2 {
		t.Fatalf("structured results = %d, want 2", len(out.Results))
	}
	if out.Results[0].Title != "DeepSeek V4 发布" || out.Results[0].URL != "https://example.com/deepseek-v4" {
		t.Errorf("first structured result = %+v", out.Results[0])
	}
	if out.Results[0].RerankScore != 2.65 || out.Results[0].Authority != 3 {
		t.Errorf("first structured scores = %+v", out.Results[0])
	}
	if out.Results[0].SiteName == nil || *out.Results[0].SiteName != "DeepSeek" {
		t.Errorf("SiteName = %v, want DeepSeek", out.Results[0].SiteName)
	}
	if out.Results[0].SiteIcon == nil || *out.Results[0].SiteIcon != "https://example.com/favicon.ico" {
		t.Errorf("SiteIcon = %v", out.Results[0].SiteIcon)
	}
	if out.Results[0].Date == nil || *out.Results[0].Date != "2026-06-01T00:00:00+00:00" {
		t.Errorf("Date = %v", out.Results[0].Date)
	}
	if out.Results[1].SiteName != nil || out.Results[1].SiteIcon != nil || out.Results[1].Date != nil {
		t.Errorf("null metadata was not preserved: %+v", out.Results[1])
	}

	text := resultText(res)
	for _, want := range []string{
		"## 1. DeepSeek V4 发布",
		"- URL: https://example.com/deepseek-v4",
		"- Site: DeepSeek",
		"- Published: 2026-06-01T00:00:00+00:00",
		"- Rerank score: 2.65/3; authority: 3/4",
		"长摘要，适合给模型阅读。",
		"#### Page content\n\n# Page\n\n正文内容。",
		"## 2. Second result",
		"- Rerank score: 0.50/3",
		"only snippet",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("search text missing %q\n--- text ---\n%s", want, text)
		}
	}
	if strings.Contains(text, "短摘要") {
		t.Errorf("search text used snippet even though summary was present\n--- text ---\n%s", text)
	}
	if strings.Contains(text, "0.50/3; authority") {
		t.Errorf("search text showed authority for unknown (-1) value\n--- text ---\n%s", text)
	}
	if got := strings.Count(text, "#### Page content"); got != 1 {
		t.Errorf("page content sections = %d, want 1\n--- text ---\n%s", got, text)
	}
}

func TestSearchToolOmitsOptionalDefaults(t *testing.T) {
	fake := &fakeToolClient{
		searchFn: func(_ context.Context, req deepseek.SearchRequest) (*deepseek.SearchResponse, error) {
			return &deepseek.SearchResponse{}, nil
		},
	}
	session := newTestSession(t, fake)

	res := callTool(t, session, SearchToolName, map[string]any{"query": "golang"})
	if res.IsError {
		t.Fatalf("search returned IsError: %s", resultText(res))
	}
	requests := fake.searchRequests()
	if len(requests) != 1 {
		t.Fatalf("search calls = %d, want 1", len(requests))
	}
	want := deepseek.SearchRequest{Query: "golang"}
	if !reflect.DeepEqual(requests[0], want) {
		t.Errorf("Search request = %+v, want %+v", requests[0], want)
	}

	if got := resultText(res); got != "No results found." {
		t.Errorf("text = %q, want %q", got, "No results found.")
	}
	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatalf("marshal StructuredContent: %v", err)
	}
	if got := string(raw); got != `{"results":[]}` {
		t.Errorf("StructuredContent = %s, want {\"results\":[]}", got)
	}
}

func TestSearchToolSchemaBoundaries(t *testing.T) {
	fake := &fakeToolClient{}
	session := newTestSession(t, fake)

	maxQuery := strings.Repeat("中", deepseek.MaxQueryRunes)
	maxOri := strings.Repeat("问", deepseek.MaxOriQuestionRunes)
	res := callTool(t, session, SearchToolName, map[string]any{
		"query":        maxQuery,
		"ori_question": maxOri,
		"count":        50,
	})
	if res.IsError {
		t.Fatalf("boundary values were rejected: %s", resultText(res))
	}
	res = callTool(t, session, SearchToolName, map[string]any{"query": "golang", "count": 1})
	if res.IsError {
		t.Fatalf("count=1 was rejected: %s", resultText(res))
	}
	if got := len(fake.searchRequests()); got != 2 {
		t.Errorf("search calls = %d, want 2", got)
	}
}

func TestSearchToolRejectsInvalidArguments(t *testing.T) {
	tests := []struct {
		name      string
		args      map[string]any
		wantError string
	}{
		{name: "missing query", args: map[string]any{}},
		{name: "empty query", args: map[string]any{"query": ""}},
		{name: "whitespace query", args: map[string]any{"query": " \t\n "}, wantError: "query must not be empty or whitespace-only"},
		{name: "query too long", args: map[string]any{"query": strings.Repeat("中", deepseek.MaxQueryRunes+1)}},
		{name: "count zero", args: map[string]any{"query": "golang", "count": 0}},
		{name: "count too large", args: map[string]any{"query": "golang", "count": 51}},
		{name: "count not integer", args: map[string]any{"query": "golang", "count": 2.5}},
		{name: "count as string", args: map[string]any{"query": "golang", "count": "5"}},
		{name: "ori_question empty", args: map[string]any{"query": "golang", "ori_question": ""}},
		{name: "ori_question too long", args: map[string]any{"query": "golang", "ori_question": strings.Repeat("问", deepseek.MaxOriQuestionRunes+1)}},
		{name: "unknown argument", args: map[string]any{"query": "golang", "unknown": true}},
		{name: "wrong query type", args: map[string]any{"query": 123}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := &fakeToolClient{}
			session := newTestSession(t, fake)
			res := callTool(t, session, SearchToolName, tt.args)
			if !res.IsError {
				t.Fatalf("result IsError = false, want true (text %q)", resultText(res))
			}
			text := resultText(res)
			if tt.wantError != "" && !strings.Contains(text, tt.wantError) {
				t.Errorf("error text = %q, want it to contain %q", text, tt.wantError)
			}
			if got := len(fake.searchRequests()); got != 0 {
				t.Errorf("client was called %d times, want 0", got)
			}
			if res.StructuredContent != nil {
				t.Errorf("StructuredContent = %#v on error result, want nil", res.StructuredContent)
			}
		})
	}
}

func TestSearchToolClientErrors(t *testing.T) {
	tests := []struct {
		name      string
		searchFn  func(context.Context, deepseek.SearchRequest) (*deepseek.SearchResponse, error)
		wantError string
	}{
		{
			name: "api error",
			searchFn: func(context.Context, deepseek.SearchRequest) (*deepseek.SearchResponse, error) {
				return nil, errors.New("DeepSeek API returned HTTP 402 Payment Required: insufficient balance")
			},
			wantError: "DeepSeek web search failed: DeepSeek API returned HTTP 402 Payment Required: insufficient balance",
		},
		{
			name: "nil response",
			searchFn: func(context.Context, deepseek.SearchRequest) (*deepseek.SearchResponse, error) {
				return nil, nil
			},
			wantError: "DeepSeek web search returned an empty response",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := &fakeToolClient{searchFn: tt.searchFn}
			session := newTestSession(t, fake)
			res := callTool(t, session, SearchToolName, map[string]any{"query": "golang"})
			if !res.IsError {
				t.Fatalf("result IsError = false, want true (text %q)", resultText(res))
			}
			if got := resultText(res); got != tt.wantError {
				t.Errorf("error text = %q, want %q", got, tt.wantError)
			}
			if res.StructuredContent != nil {
				t.Errorf("StructuredContent = %#v on error result, want nil", res.StructuredContent)
			}
		})
	}
}

func TestFetchToolSuccess(t *testing.T) {
	fake := &fakeToolClient{
		fetchFn: func(_ context.Context, req deepseek.FetchRequest) (*deepseek.FetchResponse, error) {
			return &deepseek.FetchResponse{
				Title:   "Example article",
				Content: "# Example article\n\nArticle content.",
			}, nil
		},
	}
	session := newTestSession(t, fake)

	const target = "https://example.com/article?ref=test#section"
	res := callTool(t, session, FetchToolName, map[string]any{"url": target})
	if res.IsError {
		t.Fatalf("fetch returned IsError: %s", resultText(res))
	}

	requests := fake.fetchRequests()
	if len(requests) != 1 || requests[0].URL != target {
		t.Errorf("Fetch requests = %+v, want one request for %q", requests, target)
	}

	out := structured[FetchOutput](t, res)
	if out.Title != "Example article" || out.Content != "# Example article\n\nArticle content." {
		t.Errorf("structured output = %+v", out)
	}
	if got := resultText(res); got != "# Example article\n\nArticle content." {
		t.Errorf("text = %q, want the Markdown content without a duplicated title", got)
	}
}

func TestFetchToolRejectsInvalidURLs(t *testing.T) {
	tests := []struct {
		name      string
		args      map[string]any
		wantError string
	}{
		{name: "missing url", args: map[string]any{}},
		{name: "empty url", args: map[string]any{"url": ""}},
		{name: "ftp scheme", args: map[string]any{"url": "ftp://example.com/file"}, wantError: "http or https"},
		{name: "relative url", args: map[string]any{"url": "/article"}, wantError: "http or https"},
		{name: "scheme relative url", args: map[string]any{"url": "//example.com/article"}, wantError: "http or https"},
		{name: "missing host", args: map[string]any{"url": "https:///article"}, wantError: "host"},
		{name: "userinfo", args: map[string]any{"url": "https://user:pass@example.com/article"}, wantError: "username or password"},
		{name: "username only", args: map[string]any{"url": "https://user@example.com/article"}, wantError: "username or password"},
		{name: "space in url", args: map[string]any{"url": "https://example.com/a b"}, wantError: "whitespace"},
		{name: "leading whitespace", args: map[string]any{"url": " https://example.com"}, wantError: "whitespace"},
		{name: "url too long", args: map[string]any{"url": "https://example.com/" + strings.Repeat("a", deepseek.MaxURLBytes)}},
		{name: "wrong type", args: map[string]any{"url": []string{"https://example.com"}}},
		{name: "unknown argument", args: map[string]any{"url": "https://example.com", "extra": 1}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := &fakeToolClient{}
			session := newTestSession(t, fake)
			res := callTool(t, session, FetchToolName, tt.args)
			if !res.IsError {
				t.Fatalf("result IsError = false, want true (text %q)", resultText(res))
			}
			if tt.wantError != "" {
				if got := resultText(res); !strings.Contains(got, tt.wantError) {
					t.Errorf("error text = %q, want it to contain %q", got, tt.wantError)
				}
			}
			if got := len(fake.fetchRequests()); got != 0 {
				t.Errorf("client was called %d times, want 0", got)
			}
		})
	}
}

func TestFetchToolClientErrors(t *testing.T) {
	tests := []struct {
		name      string
		fetchFn   func(context.Context, deepseek.FetchRequest) (*deepseek.FetchResponse, error)
		wantError string
	}{
		{
			name: "api error",
			fetchFn: func(context.Context, deepseek.FetchRequest) (*deepseek.FetchResponse, error) {
				return nil, errors.New("DeepSeek API returned HTTP 404 Not Found: page not available")
			},
			wantError: "DeepSeek web fetch failed: DeepSeek API returned HTTP 404 Not Found: page not available",
		},
		{
			name: "nil response",
			fetchFn: func(context.Context, deepseek.FetchRequest) (*deepseek.FetchResponse, error) {
				return nil, nil
			},
			wantError: "DeepSeek web fetch returned an empty response",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := &fakeToolClient{fetchFn: tt.fetchFn}
			session := newTestSession(t, fake)
			res := callTool(t, session, FetchToolName, map[string]any{"url": "https://example.com"})
			if !res.IsError {
				t.Fatalf("result IsError = false, want true (text %q)", resultText(res))
			}
			if got := resultText(res); got != tt.wantError {
				t.Errorf("error text = %q, want %q", got, tt.wantError)
			}
			if res.StructuredContent != nil {
				t.Errorf("StructuredContent = %#v on error result, want nil", res.StructuredContent)
			}
		})
	}
}

func TestFormatSearchResults(t *testing.T) {
	if got := formatSearchResults(nil); got != "No results found." {
		t.Errorf("formatSearchResults(nil) = %q", got)
	}

	got := formatSearchResults([]deepseek.SearchResult{
		{
			Title:       "  Multi\nline\ttitle  ",
			URL:         "https://example.com/1",
			Snippet:     "snippet text",
			Summary:     "  summary text  ",
			Content:     "\n# Body\n",
			SiteName:    ptr("  Site\nName "),
			Date:        ptr(" 2026-06-01 "),
			RerankScore: 1.5,
			Authority:   2,
		},
		{
			Title:       "",
			URL:         "",
			Snippet:     "  fallback snippet  ",
			Summary:     "   ",
			Content:     "   ",
			RerankScore: 0,
			Authority:   -1,
		},
	})
	want := "## 1. Multi line title\n\n" +
		"- URL: https://example.com/1\n" +
		"- Site: Site Name\n" +
		"- Published: 2026-06-01\n" +
		"- Rerank score: 1.50/3; authority: 2/4\n\n" +
		"summary text\n\n" +
		"#### Page content\n\n# Body\n\n" +
		"## 2. Untitled\n\n" +
		"- Rerank score: 0.00/3\n\n" +
		"fallback snippet"
	if got != want {
		t.Errorf("formatSearchResults() mismatch\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}
}

func TestFormatFetchText(t *testing.T) {
	tests := []struct {
		name    string
		title   string
		content string
		want    string
	}{
		{name: "both empty", title: "", content: "", want: "The fetched page had no title or content."},
		{name: "whitespace only", title: " \n ", content: " \t ", want: "The fetched page had no title or content."},
		{name: "title only", title: "Example", content: "  ", want: "# Example"},
		{name: "content only", title: "", content: "  Body text.  ", want: "Body text."},
		{name: "prepends title", title: "Example\nPage", content: "Body text.", want: "# Example Page\n\nBody text."},
		{name: "keeps existing h1", title: "Example", content: "# Example\n\nBody text.", want: "# Example\n\nBody text."},
		{name: "keeps different existing h1", title: "Site title", content: "# Article heading\n\nBody text.", want: "# Article heading\n\nBody text."},
		{name: "indented h1", title: "Example", content: "\n  # Example\n\nBody text.", want: "# Example\n\nBody text."},
		{name: "h2 still gets title", title: "Example", content: "## Section\n\nBody text.", want: "# Example\n\n## Section\n\nBody text."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := formatFetchText(tt.title, tt.content); got != tt.want {
				t.Errorf("formatFetchText(%q, %q) = %q, want %q", tt.title, tt.content, got, tt.want)
			}
		})
	}
}

func TestNewPanicsOnNilClient(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("New(nil, ...) did not panic")
		}
	}()
	New(nil, "test")
}

func TestNewDefaultsVersion(t *testing.T) {
	// A blank version must still produce a usable server.
	session := newTestSessionWithServer(t, New(&fakeToolClient{}, "   "))
	if got := session.InitializeResult().ServerInfo.Version; got != "dev" {
		t.Errorf("Version = %q, want dev", got)
	}
}

func newTestSessionWithServer(t *testing.T, srv *mcp.Server) *mcp.ClientSession {
	t.Helper()
	ctx := context.Background()
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	serverSession, err := srv.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatalf("server.Connect() error = %v", err)
	}
	clientSession, err := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1.0.0"}, nil).Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatalf("client.Connect() error = %v", err)
	}
	t.Cleanup(func() {
		_ = clientSession.Close()
		_ = serverSession.Wait()
	})
	return clientSession
}

func Example_formatFetchText() {
	fmt.Println(formatFetchText("Example Domain", "This domain is for use in examples."))
	// Output:
	// # Example Domain
	//
	// This domain is for use in examples.
}

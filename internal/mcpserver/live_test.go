package mcpserver

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/me9rez/deepseek-mcp/internal/deepseek"
)

// TestLiveDeepSeekSearchAndFetch calls the real DeepSeek API through the MCP
// layer. It is opt-in because each successful search or fetch is billed
// (currently 5 CNY per 1,000 successful requests).
//
//	DEEPSEEK_LIVE_TEST=1 DEEPSEEK_API_KEY=sk-... go test ./internal/mcpserver -run TestLive -v
func TestLiveDeepSeekSearchAndFetch(t *testing.T) {
	if os.Getenv("DEEPSEEK_LIVE_TEST") != "1" {
		t.Skip("set DEEPSEEK_LIVE_TEST=1 to call the real DeepSeek API (billed per successful request)")
	}
	apiKey := strings.TrimSpace(os.Getenv("DEEPSEEK_API_KEY"))
	if apiKey == "" {
		t.Fatal("DEEPSEEK_API_KEY is required when DEEPSEEK_LIVE_TEST=1")
	}

	client, err := deepseek.NewClient(deepseek.Config{
		APIKey:     apiKey,
		MaxRetries: 2,
		UserAgent:  "deepseek-mcp/live-test",
	})
	if err != nil {
		t.Fatalf("NewClient() error = %v", err)
	}
	session := newTestSession(t, client)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	t.Run("search", func(t *testing.T) {
		res, err := session.CallTool(ctx, &mcp.CallToolParams{
			Name: SearchToolName,
			Arguments: map[string]any{
				"query":        "DeepSeek V4 模型 发布",
				"count":        2,
				"need_content": false,
			},
		})
		if err != nil {
			t.Fatalf("CallTool() protocol error = %v", err)
		}
		if res.IsError {
			t.Fatalf("search tool error: %s", resultText(res))
		}

		out := structured[SearchOutput](t, res)
		if len(out.Results) == 0 {
			t.Fatal("live search returned no results for a query taken from the DeepSeek documentation")
		}
		if len(out.Results) > 2 {
			t.Errorf("live search returned %d results, want at most 2", len(out.Results))
		}
		for i, result := range out.Results {
			if strings.TrimSpace(result.Title) == "" {
				t.Errorf("result[%d] has an empty title", i)
			}
			if !strings.HasPrefix(result.URL, "https://") && !strings.HasPrefix(result.URL, "http://") {
				t.Errorf("result[%d] URL = %q, want an http(s) URL", i, result.URL)
			}
			if strings.TrimSpace(result.Summary) == "" && strings.TrimSpace(result.Snippet) == "" {
				t.Errorf("result[%d] has neither summary nor snippet", i)
			}
			if result.Content != "" {
				t.Errorf("result[%d] content is non-empty even though need_content was false", i)
			}
			if result.RerankScore < 0 || result.RerankScore > 3 {
				t.Errorf("result[%d] rerank_score = %v, want 0..3", i, result.RerankScore)
			}
			if result.Authority < -1 || result.Authority > 4 {
				t.Errorf("result[%d] authority = %d, want -1..4", i, result.Authority)
			}
		}

		text := resultText(res)
		if !strings.Contains(text, out.Results[0].URL) {
			t.Errorf("text output does not contain the first result URL %q", out.Results[0].URL)
		}
		payload, err := json.Marshal(res.StructuredContent)
		if err != nil {
			t.Fatalf("marshal StructuredContent: %v", err)
		}
		t.Logf("search returned %d result(s), %d bytes of structured content; first: %q <%s>",
			len(out.Results), len(payload), out.Results[0].Title, out.Results[0].URL)
	})

	t.Run("fetch", func(t *testing.T) {
		res, err := session.CallTool(ctx, &mcp.CallToolParams{
			Name:      FetchToolName,
			Arguments: map[string]any{"url": "https://example.com"},
		})
		if err != nil {
			t.Fatalf("CallTool() protocol error = %v", err)
		}
		if res.IsError {
			t.Fatalf("fetch tool error: %s", resultText(res))
		}

		out := structured[FetchOutput](t, res)
		if strings.TrimSpace(out.Title) == "" {
			t.Error("live fetch returned an empty title")
		}
		if strings.TrimSpace(out.Content) == "" {
			t.Error("live fetch returned empty content")
		}
		if text := resultText(res); !strings.Contains(text, strings.TrimSpace(out.Content)) {
			t.Errorf("text output does not contain the fetched Markdown content; text = %q", text)
		}
		t.Logf("fetch returned title %q and %d runes of Markdown", out.Title, len([]rune(out.Content)))
	})
}

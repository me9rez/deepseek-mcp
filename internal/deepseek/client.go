// Package deepseek is a small client for the DeepSeek Search and Fetch tool
// APIs. Both endpoints are read-only, bill per successful request, and use the
// same Bearer authentication as the rest of the DeepSeek API.
package deepseek

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// DefaultBaseURL is the root of the DeepSeek API.
	DefaultBaseURL = "https://api.deepseek.com"
	// DefaultTimeout bounds one complete HTTP request, including reading the
	// response body.
	DefaultTimeout = 60 * time.Second
	// DefaultMaxRetries is the number of retries after the first attempt used
	// by the command line server, for three attempts in total.
	DefaultMaxRetries = 2
	// DefaultRetryBaseDelay is the first backoff used when the API asks us to
	// retry without a Retry-After header.
	DefaultRetryBaseDelay = 500 * time.Millisecond

	maxRetriesLimit   = 10
	maxRetryAfter     = 30 * time.Second
	maxResponseBytes  = 32 << 20
	maxErrorBodyRunes = 300
)

// Limits enforced by the DeepSeek Search and Fetch APIs and mirrored in the
// MCP tool schemas.
const (
	MaxQueryRunes       = 10000
	MinCount            = 1
	MaxCount            = 50
	MaxOriQuestionRunes = 128
	MaxURLBytes         = 8192
)

// Config configures a Client. The zero value for BaseURL, Timeout,
// RetryBaseDelay, and UserAgent selects the corresponding Default constant.
// MaxRetries is the number of retries after the first attempt: 0 disables
// retries, so callers that want the default three attempts set it to 2.
type Config struct {
	APIKey         string
	BaseURL        string
	Timeout        time.Duration
	MaxRetries     int
	RetryBaseDelay time.Duration
	UserAgent      string
}

// Client calls the DeepSeek Search and Fetch APIs. It is safe for concurrent
// use.
type Client struct {
	apiKey           string
	userAgent        string
	searchURL        string
	fetchURL         string
	httpClient       *http.Client
	maxRetries       int
	retryBaseDelay   time.Duration
	maxResponseBytes int64
	sleep            func(context.Context, time.Duration) error
}

// SearchRequest is the request body for POST /v1/tools/search.
type SearchRequest struct {
	Query        string  `json:"query" jsonschema:"Search query, 1-10000 Unicode characters and not all whitespace. Supports operators such as site:, -site:, quoted exact phrases, -term, -\"exact phrase\", lang:, after:, and before:."`
	Count        *int    `json:"count,omitempty" jsonschema:"Number of results to return, from 1 to 50. Defaults to 10."`
	OriQuestion  *string `json:"ori_question,omitempty" jsonschema:"The user's original question that triggered this search, 1-128 Unicode characters. Helps the search engine understand intent."`
	Localization *string `json:"localization,omitempty" jsonschema:"IP address used to prioritize localized search results."`
	NeedContent  *bool   `json:"need_content,omitempty" jsonschema:"Whether to return full page content in each result's content field. Defaults to false; enabling it makes responses much larger."`
}

// SearchResult is one item in SearchResponse.Results.
type SearchResult struct {
	RerankScore float64 `json:"rerank_score" jsonschema:"Ranking score from 0 to 3, combining relevance, authority, and freshness. Scores of 1.5 or higher are high quality."`
	Title       string  `json:"title" jsonschema:"Page title."`
	URL         string  `json:"url" jsonschema:"Page URL."`
	Snippet     string  `json:"snippet" jsonschema:"Short query-relevant snippet, usually 100-200 characters, suitable for display."`
	Summary     string  `json:"summary" jsonschema:"Longer query-relevant summary, suitable for a model to read."`
	Content     string  `json:"content" jsonschema:"Full page content. Empty unless need_content was true or no content was extracted."`
	SiteName    *string `json:"site_name" jsonschema:"Site name, or null when unknown."`
	SiteIcon    *string `json:"site_icon" jsonschema:"Site icon URL, or null when unknown."`
	Date        *string `json:"date" jsonschema:"Publication time as a UTC RFC 3339 timestamp, or null when unknown."`
	Authority   int     `json:"authority" jsonschema:"Page authority from 0 to 4; -1 means unknown. Values of 3 or higher are highly authoritative."`
}

// SearchResponse is the response body from POST /v1/tools/search.
type SearchResponse struct {
	Results []SearchResult `json:"results" jsonschema:"Search results ordered by relevance. Empty when nothing matched."`
}

// FetchRequest is the request body for POST /v1/tools/fetch.
type FetchRequest struct {
	URL string `json:"url" jsonschema:"Absolute HTTP or HTTPS URL of the page to fetch, at most 8192 characters. It must include a host and must not contain a username or password."`
}

// FetchResponse is the response body from POST /v1/tools/fetch.
type FetchResponse struct {
	Title   string `json:"title" jsonschema:"Page title, or an empty string when missing."`
	Content string `json:"content" jsonschema:"Extracted main content of the page as Markdown."`
}

// APIError is a non-200 response from the DeepSeek API.
type APIError struct {
	StatusCode int
	Code       string
	Type       string
	Message    string
}

func (e *APIError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "DeepSeek API returned HTTP %d", e.StatusCode)
	if status := http.StatusText(e.StatusCode); status != "" {
		b.WriteString(" ")
		b.WriteString(status)
	}
	code := e.Code
	if code == "" {
		code = e.Type
	}
	if code != "" {
		fmt.Fprintf(&b, " (%s)", code)
	}
	if e.Message != "" {
		b.WriteString(": ")
		b.WriteString(e.Message)
	}
	return b.String()
}

// NewClient validates cfg and builds a client. Callers must set APIKey.
func NewClient(cfg Config) (*Client, error) {
	apiKey := strings.TrimSpace(cfg.APIKey)
	if apiKey == "" {
		return nil, errors.New("DeepSeek API key is required")
	}
	for _, r := range apiKey {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return nil, errors.New("DeepSeek API key contains whitespace or control characters")
		}
	}

	baseURL := strings.TrimSpace(cfg.BaseURL)
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	searchURL, fetchURL, err := toolEndpoints(baseURL)
	if err != nil {
		return nil, err
	}

	timeout := cfg.Timeout
	if timeout == 0 {
		timeout = DefaultTimeout
	} else if timeout < 0 {
		return nil, errors.New("timeout must not be negative")
	}

	if cfg.MaxRetries < 0 || cfg.MaxRetries > maxRetriesLimit {
		return nil, fmt.Errorf("max retries must be between 0 and %d", maxRetriesLimit)
	}

	retryBaseDelay := cfg.RetryBaseDelay
	if retryBaseDelay == 0 {
		retryBaseDelay = DefaultRetryBaseDelay
	} else if retryBaseDelay < 0 {
		return nil, errors.New("retry base delay must not be negative")
	}

	userAgent := strings.TrimSpace(cfg.UserAgent)
	if userAgent == "" {
		userAgent = "deepseek-mcp"
	}

	return &Client{
		apiKey:           apiKey,
		userAgent:        userAgent,
		searchURL:        searchURL,
		fetchURL:         fetchURL,
		httpClient:       &http.Client{Timeout: timeout},
		maxRetries:       cfg.MaxRetries,
		retryBaseDelay:   retryBaseDelay,
		maxResponseBytes: maxResponseBytes,
		sleep:            sleepContext,
	}, nil
}

// Search runs a DeepSeek web search.
func (c *Client) Search(ctx context.Context, req SearchRequest) (*SearchResponse, error) {
	if err := ValidateSearchRequest(req); err != nil {
		return nil, fmt.Errorf("invalid search request: %w", err)
	}
	body, err := c.post(ctx, c.searchURL, req)
	if err != nil {
		return nil, err
	}
	var out SearchResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("decode DeepSeek search response: %w", err)
	}
	if out.Results == nil {
		out.Results = []SearchResult{}
	}
	return &out, nil
}

// Fetch asks DeepSeek to retrieve a single web page as Markdown.
func (c *Client) Fetch(ctx context.Context, req FetchRequest) (*FetchResponse, error) {
	if err := ValidateFetchURL(req.URL); err != nil {
		return nil, fmt.Errorf("invalid fetch request: %w", err)
	}
	body, err := c.post(ctx, c.fetchURL, req)
	if err != nil {
		return nil, err
	}
	var out FetchResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("decode DeepSeek fetch response: %w", err)
	}
	return &out, nil
}

// ValidateSearchRequest checks the limits documented for the Search API.
func ValidateSearchRequest(req SearchRequest) error {
	if strings.TrimSpace(req.Query) == "" {
		return errors.New("query must not be empty or whitespace-only")
	}
	if n := utf8.RuneCountInString(req.Query); n > MaxQueryRunes {
		return fmt.Errorf("query must be at most %d Unicode characters (got %d)", MaxQueryRunes, n)
	}
	if req.Count != nil && (*req.Count < MinCount || *req.Count > MaxCount) {
		return fmt.Errorf("count must be between %d and %d", MinCount, MaxCount)
	}
	if req.OriQuestion != nil {
		n := utf8.RuneCountInString(*req.OriQuestion)
		if n < 1 || n > MaxOriQuestionRunes {
			return fmt.Errorf("ori_question must be between 1 and %d Unicode characters (got %d)", MaxOriQuestionRunes, n)
		}
	}
	return nil
}

// ValidateFetchURL checks the URL rules documented for the Fetch API.
func ValidateFetchURL(raw string) error {
	if raw == "" {
		return errors.New("url is required")
	}
	if len(raw) > MaxURLBytes {
		return fmt.Errorf("url must be at most %d bytes", MaxURLBytes)
	}
	if strings.IndexFunc(raw, unicode.IsSpace) >= 0 {
		return errors.New("url must not contain whitespace; percent-encode spaces and other special characters")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("url is not valid: %v", err)
	}
	if !strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https") {
		return errors.New("url must use the http or https scheme")
	}
	if u.Host == "" || u.Hostname() == "" {
		return errors.New("url must be an absolute URL with a host")
	}
	if u.User != nil {
		return errors.New("url must not include a username or password")
	}
	return nil
}

func (c *Client) post(ctx context.Context, endpoint string, payload any) ([]byte, error) {
	requestBody, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("encode DeepSeek request: %w", err)
	}

	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(requestBody))
		if err != nil {
			return nil, fmt.Errorf("build DeepSeek request: %w", err)
		}
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", c.userAgent)

		resp, err := c.httpClient.Do(req)
		if err != nil {
			return nil, fmt.Errorf("request to DeepSeek failed: %w", err)
		}
		body, readErr := readLimited(resp.Body, c.maxResponseBytes)
		_ = resp.Body.Close()
		if readErr != nil {
			return nil, fmt.Errorf("read DeepSeek response: %w", readErr)
		}

		if resp.StatusCode == http.StatusOK {
			return body, nil
		}

		apiErr := newAPIError(resp.StatusCode, body)
		if !retryableStatus(resp.StatusCode) || attempt >= c.maxRetries {
			return nil, apiErr
		}

		delay := retryDelay(resp.Header.Get("Retry-After"), attempt, c.retryBaseDelay)
		if err := c.sleep(ctx, delay); err != nil {
			return nil, fmt.Errorf("wait to retry DeepSeek request: %w", err)
		}
	}
}

// toolEndpoints accepts either the API root (https://host) or a root ending in
// /v1 and returns the two tools endpoints below it.
func toolEndpoints(base string) (search, fetch string, err error) {
	u, err := url.Parse(base)
	if err != nil {
		return "", "", fmt.Errorf("invalid DeepSeek base URL: %w", err)
	}
	if !strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https") {
		return "", "", errors.New("DeepSeek base URL must use the http or https scheme")
	}
	if u.Host == "" || u.Hostname() == "" {
		return "", "", errors.New("DeepSeek base URL must include a host")
	}
	if u.User != nil {
		return "", "", errors.New("DeepSeek base URL must not contain credentials")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", "", errors.New("DeepSeek base URL must not contain a query or fragment")
	}

	path := strings.TrimRight(u.Path, "/")
	if !strings.HasSuffix(path, "/v1") {
		path += "/v1"
	}
	u.Path = path + "/tools/search"
	u.RawPath = ""
	search = u.String()
	u.Path = path + "/tools/fetch"
	fetch = u.String()
	return search, fetch, nil
}

func readLimited(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("response exceeds the %d-byte limit", limit)
	}
	return data, nil
}

func newAPIError(status int, body []byte) *APIError {
	apiErr := &APIError{StatusCode: status}

	var envelope struct {
		Error *struct {
			Message string `json:"message"`
			Type    string `json:"type"`
			Code    any    `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &envelope) == nil && envelope.Error != nil {
		apiErr.Message = strings.TrimSpace(envelope.Error.Message)
		apiErr.Type = strings.TrimSpace(envelope.Error.Type)
		apiErr.Code = scalarString(envelope.Error.Code)
		return apiErr
	}

	apiErr.Message = compactSnippet(body, maxErrorBodyRunes)
	return apiErr
}

func scalarString(v any) string {
	switch v := v.(type) {
	case string:
		return strings.TrimSpace(v)
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(v)
	default:
		return ""
	}
}

func compactSnippet(body []byte, limit int) string {
	text := strings.Join(strings.Fields(string(body)), " ")
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit]) + "..."
}

func retryableStatus(status int) bool {
	return status == http.StatusRequestTimeout ||
		status == http.StatusTooManyRequests ||
		status >= 500
}

func retryDelay(retryAfter string, attempt int, base time.Duration) time.Duration {
	if retryAfter != "" {
		if seconds, err := strconv.Atoi(strings.TrimSpace(retryAfter)); err == nil {
			if seconds <= 0 {
				return 0
			}
			if seconds >= int(maxRetryAfter/time.Second) {
				return maxRetryAfter
			}
			return time.Duration(seconds) * time.Second
		}
		if when, err := http.ParseTime(retryAfter); err == nil {
			delay := time.Until(when)
			if delay <= 0 {
				return 0
			}
			if delay > maxRetryAfter {
				return maxRetryAfter
			}
			return delay
		}
	}

	delay := base
	for i := 0; i < attempt; i++ {
		if delay >= maxRetryAfter/2 {
			return maxRetryAfter
		}
		delay *= 2
	}
	if delay > maxRetryAfter {
		return maxRetryAfter
	}
	return delay
}

func sleepContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
			return nil
		}
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

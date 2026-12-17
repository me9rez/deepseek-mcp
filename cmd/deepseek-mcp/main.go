// Command deepseek-mcp runs an MCP server over stdio that exposes the
// DeepSeek Search and Fetch APIs as tools.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/me9rez/deepseek-mcp/internal/deepseek"
	"github.com/me9rez/deepseek-mcp/internal/mcpserver"
)

// version can be overridden at build time with
// -ldflags "-X main.version=1.2.3".
var version = "0.1.1"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, os.Args[1:], os.Getenv, os.Stdout, os.Stderr); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		fmt.Fprintf(os.Stderr, "deepseek-mcp: %v\n", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("deepseek-mcp", flag.ContinueOnError)
	fs.SetOutput(stderr)
	showVersion := fs.Bool("version", false, "print the version and exit")
	fs.Usage = func() {
		fmt.Fprintf(stderr, "deepseek-mcp %s - MCP server for DeepSeek web search and web fetch\n\n", version)
		fmt.Fprintln(stderr, "Usage:")
		fmt.Fprintln(stderr, "  deepseek-mcp [--version]")
		fmt.Fprintln(stderr)
		fmt.Fprintln(stderr, "The server speaks MCP over stdin/stdout. Configure it with environment variables:")
		fmt.Fprintln(stderr, "  DEEPSEEK_API_KEY      required; DeepSeek API key")
		fmt.Fprintln(stderr, "  DEEPSEEK_BASE_URL     optional; API root, default https://api.deepseek.com")
		fmt.Fprintln(stderr, "  DEEPSEEK_TIMEOUT      optional; per-request timeout, default 60s")
		fmt.Fprintln(stderr, "  DEEPSEEK_MAX_RETRIES  optional; retries after HTTP 408, 429, or 5xx, 0-10, default 2")
		fmt.Fprintln(stderr)
		fmt.Fprintln(stderr, "Flags:")
		fs.PrintDefaults()
	}

	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	if *showVersion {
		fmt.Fprintf(stdout, "deepseek-mcp %s\n", version)
		return nil
	}

	cfg, err := configFromEnv(getenv)
	if err != nil {
		return err
	}
	client, err := deepseek.NewClient(cfg)
	if err != nil {
		return fmt.Errorf("invalid configuration: %w", err)
	}

	srv := mcpserver.New(client, version)
	if err := srv.Run(ctx, &mcp.StdioTransport{}); err != nil && !errors.Is(err, context.Canceled) {
		return fmt.Errorf("MCP server stopped: %w", err)
	}
	return nil
}

func configFromEnv(getenv func(string) string) (deepseek.Config, error) {
	apiKey := strings.TrimSpace(getenv("DEEPSEEK_API_KEY"))
	if apiKey == "" {
		return deepseek.Config{}, errors.New("DEEPSEEK_API_KEY is not set")
	}

	cfg := deepseek.Config{
		APIKey:     apiKey,
		BaseURL:    strings.TrimSpace(getenv("DEEPSEEK_BASE_URL")),
		MaxRetries: deepseek.DefaultMaxRetries,
		UserAgent:  "deepseek-mcp/" + version,
	}

	if raw := strings.TrimSpace(getenv("DEEPSEEK_TIMEOUT")); raw != "" {
		timeout, err := time.ParseDuration(raw)
		if err != nil || timeout <= 0 {
			return deepseek.Config{}, fmt.Errorf("invalid DEEPSEEK_TIMEOUT %q: use a positive Go duration such as 60s or 90s", raw)
		}
		cfg.Timeout = timeout
	}

	if raw := strings.TrimSpace(getenv("DEEPSEEK_MAX_RETRIES")); raw != "" {
		retries, err := strconv.Atoi(raw)
		if err != nil {
			return deepseek.Config{}, fmt.Errorf("invalid DEEPSEEK_MAX_RETRIES %q: must be an integer from 0 to 10", raw)
		}
		cfg.MaxRetries = retries
	}

	return cfg, nil
}

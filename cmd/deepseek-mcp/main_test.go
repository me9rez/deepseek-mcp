package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"strings"
	"testing"
	"time"

	"github.com/me9rez/deepseek-mcp/internal/deepseek"
)

func envFrom(values map[string]string) func(string) string {
	return func(key string) string { return values[key] }
}

func TestConfigFromEnvDefaults(t *testing.T) {
	cfg, err := configFromEnv(envFrom(map[string]string{
		"DEEPSEEK_API_KEY": "  sk-test-secret  ",
	}))
	if err != nil {
		t.Fatalf("configFromEnv() error = %v", err)
	}
	if cfg.APIKey != "sk-test-secret" {
		t.Errorf("APIKey = %q, want trimmed key", cfg.APIKey)
	}
	if cfg.BaseURL != "" {
		t.Errorf("BaseURL = %q, want empty (client default)", cfg.BaseURL)
	}
	if cfg.Timeout != 0 {
		t.Errorf("Timeout = %v, want 0 (client default)", cfg.Timeout)
	}
	if cfg.MaxRetries != deepseek.DefaultMaxRetries {
		t.Errorf("MaxRetries = %d, want %d", cfg.MaxRetries, deepseek.DefaultMaxRetries)
	}
	if cfg.UserAgent != "deepseek-mcp/"+version {
		t.Errorf("UserAgent = %q, want deepseek-mcp/%s", cfg.UserAgent, version)
	}
}

func TestConfigFromEnvAllOptions(t *testing.T) {
	cfg, err := configFromEnv(envFrom(map[string]string{
		"DEEPSEEK_API_KEY":     "sk-test-secret",
		"DEEPSEEK_BASE_URL":    "  https://proxy.example.com/deepseek/v1/  ",
		"DEEPSEEK_TIMEOUT":     " 90s ",
		"DEEPSEEK_MAX_RETRIES": " 0 ",
	}))
	if err != nil {
		t.Fatalf("configFromEnv() error = %v", err)
	}
	if cfg.BaseURL != "https://proxy.example.com/deepseek/v1/" {
		t.Errorf("BaseURL = %q", cfg.BaseURL)
	}
	if cfg.Timeout != 90*time.Second {
		t.Errorf("Timeout = %v, want 90s", cfg.Timeout)
	}
	if cfg.MaxRetries != 0 {
		t.Errorf("MaxRetries = %d, want 0", cfg.MaxRetries)
	}
}

func TestConfigFromEnvErrors(t *testing.T) {
	tests := []struct {
		name    string
		env     map[string]string
		wantErr string
	}{
		{name: "missing key", env: map[string]string{}, wantErr: "DEEPSEEK_API_KEY is not set"},
		{name: "blank key", env: map[string]string{"DEEPSEEK_API_KEY": "   "}, wantErr: "DEEPSEEK_API_KEY is not set"},
		{
			name:    "invalid timeout",
			env:     map[string]string{"DEEPSEEK_API_KEY": "sk-test", "DEEPSEEK_TIMEOUT": "soon"},
			wantErr: "DEEPSEEK_TIMEOUT",
		},
		{
			name:    "zero timeout",
			env:     map[string]string{"DEEPSEEK_API_KEY": "sk-test", "DEEPSEEK_TIMEOUT": "0s"},
			wantErr: "DEEPSEEK_TIMEOUT",
		},
		{
			name:    "negative timeout",
			env:     map[string]string{"DEEPSEEK_API_KEY": "sk-test", "DEEPSEEK_TIMEOUT": "-5s"},
			wantErr: "DEEPSEEK_TIMEOUT",
		},
		{
			name:    "non-integer retries",
			env:     map[string]string{"DEEPSEEK_API_KEY": "sk-test", "DEEPSEEK_MAX_RETRIES": "two"},
			wantErr: "DEEPSEEK_MAX_RETRIES",
		},
		{
			name:    "fractional retries",
			env:     map[string]string{"DEEPSEEK_API_KEY": "sk-test", "DEEPSEEK_MAX_RETRIES": "1.5"},
			wantErr: "DEEPSEEK_MAX_RETRIES",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := configFromEnv(envFrom(tt.env))
			if err == nil {
				t.Fatal("configFromEnv() succeeded, want error")
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error = %q, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}

func TestRunVersion(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := run(context.Background(), []string{"--version"}, envFrom(nil), &stdout, &stderr)
	if err != nil {
		t.Fatalf("run(--version) error = %v", err)
	}
	if want := "deepseek-mcp " + version + "\n"; stdout.String() != want {
		t.Errorf("stdout = %q, want %q", stdout.String(), want)
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr = %q, want empty", stderr.String())
	}
}

func TestRunHelp(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := run(context.Background(), []string{"-h"}, envFrom(nil), &stdout, &stderr)
	if !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("run(-h) error = %v, want flag.ErrHelp", err)
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout = %q, want empty on help", stdout.String())
	}
	for _, want := range []string{"DEEPSEEK_API_KEY", "DEEPSEEK_BASE_URL", "DEEPSEEK_TIMEOUT", "DEEPSEEK_MAX_RETRIES", "--version"} {
		if !strings.Contains(stderr.String(), want) {
			t.Errorf("help text missing %q\n%s", want, stderr.String())
		}
	}
}

func TestRunRejectsBadStartup(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		env     map[string]string
		wantErr string
	}{
		{
			name:    "unexpected argument",
			args:    []string{"serve"},
			env:     map[string]string{"DEEPSEEK_API_KEY": "sk-test"},
			wantErr: "unexpected arguments: serve",
		},
		{
			name:    "missing api key",
			env:     map[string]string{},
			wantErr: "DEEPSEEK_API_KEY is not set",
		},
		{
			name:    "retries out of range",
			env:     map[string]string{"DEEPSEEK_API_KEY": "sk-test", "DEEPSEEK_MAX_RETRIES": "11"},
			wantErr: "max retries must be between 0 and 10",
		},
		{
			name:    "negative retries",
			env:     map[string]string{"DEEPSEEK_API_KEY": "sk-test", "DEEPSEEK_MAX_RETRIES": "-1"},
			wantErr: "max retries must be between 0 and 10",
		},
		{
			name:    "invalid base url",
			env:     map[string]string{"DEEPSEEK_API_KEY": "sk-test", "DEEPSEEK_BASE_URL": "ftp://example.com"},
			wantErr: "DeepSeek base URL must use the http or https scheme",
		},
		{
			name:    "key with embedded space",
			env:     map[string]string{"DEEPSEEK_API_KEY": "sk test"},
			wantErr: "DeepSeek API key contains whitespace or control characters",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			err := run(context.Background(), tt.args, envFrom(tt.env), &stdout, &stderr)
			if err == nil {
				t.Fatal("run() succeeded, want error")
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error = %q, want it to contain %q", err, tt.wantErr)
			}
			if stdout.Len() != 0 {
				t.Errorf("stdout = %q, want empty; protocol output must not be polluted", stdout.String())
			}
		})
	}
}

package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestUsageErrors(t *testing.T) {
	const dsn = "user:hunter2@tcp(127.0.0.1:1)/db"
	tests := []struct {
		name string
		args []string
		code int
		want string
	}{
		{"no seed", nil, ExitUsage, "expected exactly one seed"},
		{"two seeds", []string{"a:1", "b:2"}, ExitUsage, "got 2"},
		{"bad seed", []string{"orders"}, ExitUsage, "bad seed"},
		{"bad flag after the seed", []string{"a:1", "--nope"}, ExitUsage, "nope"},
		{"negative depth", []string{"a:1", "--depth", "-1"}, ExitUsage, "--depth"},
		{"no children", []string{"a:1", "--max-children=0"}, ExitUsage, "--max-children"},
		{"dry run with a file", []string{"a:1", "--dry-run", "--out", "x"}, ExitUsage, "--dry-run"},
		{"no source", []string{"a:1"}, ExitUsage, "ROWPULL_DSN"},
		{"no policy", []string{"a:1", "--dsn", dsn}, ExitUsage, "rowpull policy init"},
		{"policy and no policy", []string{"a:1", "--dsn", dsn, "--policy", "x", "--unsafe-no-mask"}, ExitUsage, "exclude each other"},
		{"policy file missing", []string{"a:1", "--dsn", dsn, "--policy", "/no/such/file"}, ExitFailure, "read policy"},
		{"the key is not a flag", []string{"a:1", "--dsn", dsn, "--mask-key", "hunter2"}, ExitUsage, "mask-key"},
		{"policy without a verb", []string{"policy", "--policy", "x"}, ExitUsage, "policy init"},
		{"policy with a wrong verb", []string{"policy", "apply", "--policy", "x"}, ExitUsage, "policy init"},
		{"policy init without a file", []string{"policy", "init"}, ExitUsage, "--policy is required"},
		{"policy check without a source", []string{"policy", "check", "--policy", "x"}, ExitUsage, "ROWPULL_DSN"},
		{"no relations file", []string{"a:1", "--dsn", dsn, "--relations", "/no/such/file", "--unsafe-no-mask"}, ExitFailure, "relations file"},
		{"bad DSN", []string{"a:1", "--dsn", "user:hunter2@nowhere", "--unsafe-no-mask"}, ExitFailure, "invalid DSN"},
		{"no database", []string{"a:1", "--dsn", "user:hunter2@tcp(127.0.0.1:1)/", "--unsafe-no-mask"}, ExitFailure, "no database name"},
		{"connection refused", []string{"a:1", "--dsn", dsn, "--unsafe-no-mask"}, ExitFailure, "cannot connect to MySQL at 127.0.0.1:1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := Run(context.Background(), tt.args, func(string) string { return "" }, &stdout, &stderr)
			if code != tt.code || !strings.Contains(stderr.String(), tt.want) {
				t.Errorf("code %d, stderr %q", code, stderr.String())
			}
			if stdout.Len() != 0 || strings.Contains(stderr.String(), "hunter2") {
				t.Errorf("stdout %q, stderr %q", stdout.String(), stderr.String())
			}
		})
	}
}

func TestHelpTopics(t *testing.T) {
	help := func(args ...string) (int, string) {
		var stdout, stderr bytes.Buffer
		code := Run(context.Background(), args, func(string) string { return "" }, &stdout, &stderr)
		return code, stdout.String()
	}
	_, main := help("--help")
	lines := strings.Split(main, "\n")
	if len(lines) > 30 {
		t.Errorf("the help has %d lines, so it does not fit one screen", len(lines))
	}
	for _, line := range lines {
		if len(line) > 90 {
			t.Errorf("line of %d characters: %s", len(line), line)
		}
	}
	for topic, want := range map[string]string{"policy": "date_shift", "relations": "polymorphic", "safety": "server_uuid", "flags": "--max-children"} {
		if code, text := help("help", topic); code != ExitOK || !strings.Contains(text, want) {
			t.Errorf("help %s: code %d, no %q", topic, code, want)
		}
		if !strings.Contains(main, "rowpull help "+topic) {
			t.Errorf("the main help does not mention %s", topic)
		}
	}
	if code, text := help("policy", "--help"); code != ExitOK || text != helpPolicy {
		t.Error("policy --help is not the policy help")
	}
	if code, _ := help("help", "nope"); code != ExitUsage {
		t.Errorf("unknown topic: code %d", code)
	}
}

func TestHelp(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := Run(context.Background(), []string{"--help"}, func(string) string { return "user:hunter2@/x" }, &stdout, &stderr)
	if code != ExitOK || !strings.Contains(stdout.String(), "composite key") || strings.Contains(stdout.String(), "hunter2") {
		t.Errorf("code %d, stdout %q", code, stdout.String())
	}
}

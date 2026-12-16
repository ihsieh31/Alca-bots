package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ihsieh31/alca-bots/verify/internal/report"
)

func writeFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRunGeneratesValidReport(t *testing.T) {
	dir := t.TempDir()
	env := writeFile(t, dir, "meta.env", strings.Join([]string{
		"commit=e24f9fd30efb9d2db67d9f3a44ecb0e4bea5d9ba",
		"device=Mac14,2",
		"os=macOS 26.6.2 (arm64)",
		"programs=claude 2.1.9 (Claude Code)",
		"time=2026-12-16T15:00:00Z",
	}, "\n"))
	results := writeFile(t, dir, "results.log", strings.Join([]string{
		"RESULT\tM0-1\tPASS\t完成 /Users/alice/secret.txt",
		"MEASURE\tM0-1\tfirst_event_s\t1.234\ts",
		"RESULT\tM0-2\tINFO\t缺少測試帳號 alcaspike-a",
		"RESULT\tM0-3\tFAIL\t續接回覆不符",
		"RESULT\tM0-4\tSKIP\t沒有真 iPhone",
	}, "\n"))
	out := filepath.Join(dir, "reports", "report.md")

	var stdout bytes.Buffer
	if err := run([]string{"-env", env, "-results", results, "-out", out}, &stdout); err != nil {
		t.Fatalf("run() error: %v", err)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if problems := report.Check(string(data)); len(problems) != 0 {
		t.Fatalf("generated report failed Check: %v\n%s", problems, data)
	}
	text := string(data)
	for _, want := range []string{
		"- Commit: e24f9fd30efb9d2db67d9f3a44ecb0e4bea5d9ba",
		"- 狀態: PASS",
		"- 狀態: FAIL",
		"- 狀態: 未執行",
		"- 未執行原因: 缺少測試帳號 alcaspike-a",
		"- 量測: first_event_s=1.234 s",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("report missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "/Users/") {
		t.Errorf("report leaked private path:\n%s", text)
	}
}

func TestRunWritesToStdout(t *testing.T) {
	dir := t.TempDir()
	env := writeFile(t, dir, "meta.env", "commit=e24f9fd\ndevice=Mac14,2\nos=macOS 26.6.2 (arm64)\nprograms=claude 2.1.9\ntime=2026-12-16T15:00:00Z\n")
	results := writeFile(t, dir, "results.log", "RESULT\tM0-1\tPASS\tok\n")

	var stdout bytes.Buffer
	if err := run([]string{"-env", env, "-results", results}, &stdout); err != nil {
		t.Fatalf("run() error: %v", err)
	}
	if problems := report.Check(stdout.String()); len(problems) != 0 {
		t.Fatalf("stdout report failed Check: %v\n%s", problems, stdout.String())
	}
}

func TestRunRequiresEnv(t *testing.T) {
	var stdout bytes.Buffer
	if err := run(nil, &stdout); err == nil {
		t.Fatal("run() without -env should fail")
	}
}

func TestRunMissingResultsFileFails(t *testing.T) {
	dir := t.TempDir()
	env := writeFile(t, dir, "meta.env", "commit=e24f9fd\n")
	var stdout bytes.Buffer
	if err := run([]string{"-env", env, "-results", filepath.Join(dir, "missing.log")}, &stdout); err == nil {
		t.Fatal("run() with missing results file should fail")
	}
}

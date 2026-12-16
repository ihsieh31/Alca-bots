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

func TestRunGeneratesWhitelistedReport(t *testing.T) {
	dir := t.TempDir()
	env := writeFile(t, dir, "meta.env", strings.Join([]string{
		"commit=e24f9fd30efb9d2db67d9f3a44ecb0e4bea5d9ba",
		"device=Mac14,2",
		"os=macOS 26.6.2 (arm64)",
		"programs=engine 2.1.9 (Claude Code) sha256 0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef build OK",
		"time=2026-12-16T15:00:00Z",
	}, "\n"))
	results := writeFile(t, dir, "results.log", strings.Join([]string{
		"RESULT\tM0-1\tPASS\t完成 \"/Users/alice/Client Acme/payroll.csv\" alice@example.com",
		"MEASURE\tM0-1\tfirst_event_s\t1.234\ts",
		"MEASURE\tM0-1\tbad name\t12abc\ts",
		"RESULT\tM0-2\tINFO\t缺少測試帳號 alcaspike-a",
		"RESULT\tM0-3\tFAIL\t續接回覆不符",
		"RESULT\tM0-4\tSKIP\tm0_1_not_passed",
	}, "\n"))
	out := filepath.Join(dir, "reports", "2026-12-16T151611Z-e24f9fd.md")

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
		"- 原因: passed",
		"- 狀態: FAIL",
		"- 原因: check_failed",
		"- 狀態: 未執行",
		"- 原因: missing_test_account",
		"- 原因: m0_1_not_passed",
		"- 原因: pending_check",
		"- 量測: first_event_s=1.234 s",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("report missing %q:\n%s", want, text)
		}
	}
	for _, deny := range []string{
		"/Users/", "Client Acme", "payroll.csv", "alice@example.com",
		"alcaspike-a", "續接回覆", "bad name", "12abc",
	} {
		if strings.Contains(text, deny) {
			t.Errorf("report leaked free text %q:\n%s", deny, text)
		}
	}
}

func TestRunM05States(t *testing.T) {
	dir := t.TempDir()
	env := writeFile(t, dir, "meta.env", "commit=e24f9fd\ndevice=Mac14,2\nos=macOS 26.6.2 (arm64)\nprograms=engine 2.1.9 build OK\ntime=2026-12-16T15:00:00Z\n")
	results := writeFile(t, dir, "results.log", "RESULT\tM0-1\tPASS\tok\n")

	for _, tc := range []struct {
		flag string
		want string
	}{
		{"pending", "- 狀態: 未執行\n- 原因: pending_check"},
		{"pass", "- 狀態: PASS\n- 原因: passed"},
		{"fail", "- 狀態: FAIL\n- 原因: check_failed"},
	} {
		t.Run(tc.flag, func(t *testing.T) {
			var stdout bytes.Buffer
			if err := run([]string{"-env", env, "-results", results, "-m0-5", tc.flag}, &stdout); err != nil {
				t.Fatalf("run(-m0-5 %s) error: %v", tc.flag, err)
			}
			text := stdout.String()
			if problems := report.Check(text); len(problems) != 0 {
				t.Fatalf("run(-m0-5 %s) report failed Check: %v\n%s", tc.flag, problems, text)
			}
			if !strings.Contains(text, tc.want) {
				t.Errorf("run(-m0-5 %s) missing %q:\n%s", tc.flag, tc.want, text)
			}
		})
	}

	var stdout bytes.Buffer
	if err := run([]string{"-env", env, "-results", results, "-m0-5", "bogus"}, &stdout); err == nil {
		t.Fatal("run(-m0-5 bogus) should fail")
	}
}

func TestRunSanitizesMetaValues(t *testing.T) {
	dir := t.TempDir()
	env := writeFile(t, dir, "meta.env", strings.Join([]string{
		"commit=e24f9fd",
		"device=Mac14,2",
		"os=macOS 26.6.2 (arm64)",
		"programs=claude 2.1.9; /Users/alice/bin/claude; alice@example.com",
		"time=2026-12-16T15:00:00Z",
	}, "\n"))
	results := writeFile(t, dir, "results.log", "RESULT\tM0-1\tPASS\tok\n")

	var stdout bytes.Buffer
	if err := run([]string{"-env", env, "-results", results}, &stdout); err != nil {
		t.Fatalf("run() error: %v", err)
	}
	text := stdout.String()
	if problems := report.Check(text); len(problems) != 0 {
		t.Fatalf("generated report failed Check: %v\n%s", problems, text)
	}
	for _, deny := range []string{"/Users/", "alice@example.com"} {
		if strings.Contains(text, deny) {
			t.Errorf("report leaked %q:\n%s", deny, text)
		}
	}
}

func TestRunWritesToStdout(t *testing.T) {
	dir := t.TempDir()
	env := writeFile(t, dir, "meta.env", "commit=e24f9fd\ndevice=Mac14,2\nos=macOS 26.6.2 (arm64)\nprograms=engine 2.1.9 build OK\ntime=2026-12-16T15:00:00Z\n")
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

func TestRunM1StageUsesM1Schema(t *testing.T) {
	dir := t.TempDir()
	env := writeFile(t, dir, "meta.env", strings.Join([]string{
		"commit=e24f9fd",
		"device=Mac14,2",
		"os=macOS 26.6.2 (arm64)",
		"programs=engine 2.1.9 (Claude Code) build OK",
		"time=2026-12-17T12:00:00Z",
	}, "\n"))
	results := writeFile(t, dir, "results.log", strings.Join([]string{
		"RESULT\tR1\tINFO\tneeds-host: 缺少真 iPhone",
		"MEASURE\tR1\tack_ms\t180\tms",
		"RESULT\tR2\tPASS\tok",
	}, "\n"))

	var stdout bytes.Buffer
	if err := run([]string{"-env", env, "-results", results, "-stage", "M1"}, &stdout); err != nil {
		t.Fatalf("run(-stage M1) error: %v", err)
	}
	text := stdout.String()
	if !strings.Contains(text, "# M1 主機驗證報告") {
		t.Fatalf("M1 stage did not use M1 schema:\n%s", text)
	}
	for _, want := range []string{
		"## R1 連發兩則", "## U5 第二週仍使用",
		"- 狀態: 未執行", "- 原因: needs-host", "- 量測: ack_ms=180 ms",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("M1 report missing %q:\n%s", want, text)
		}
	}
	if problems := report.Check(text); len(problems) != 0 {
		t.Fatalf("generated M1 report failed Check: %v\n%s", problems, text)
	}
	if strings.Contains(text, "- 原因: pending_check") {
		t.Errorf("M1 report must not use M0 pending_check reason:\n%s", text)
	}
}

func TestRunDefaultStageStillM0(t *testing.T) {
	dir := t.TempDir()
	env := writeFile(t, dir, "meta.env", "commit=e24f9fd\ndevice=Mac14,2\nos=macOS 26.6.2 (arm64)\nprograms=engine 2.1.9 build OK\ntime=2026-12-17T12:00:00Z\n")
	results := writeFile(t, dir, "results.log", "RESULT\tM0-1\tPASS\tok\n")
	var stdout bytes.Buffer
	if err := run([]string{"-env", env, "-results", results}, &stdout); err != nil {
		t.Fatalf("run() error: %v", err)
	}
	if !strings.Contains(stdout.String(), "# M0 主機驗證報告") {
		t.Errorf("default stage should produce M0 report:\n%s", stdout.String())
	}
	var bogus bytes.Buffer
	if err := run([]string{"-env", env, "-results", results, "-stage", "M2"}, &bogus); err == nil {
		t.Fatal("run(-stage M2) should fail")
	}
}

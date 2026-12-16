package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const validName = "2026-12-16T151611Z-e24f9fd.md"

func copySample(t *testing.T, sample, dest string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "testdata", sample))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dest, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeReport(t *testing.T, dir, name, sample string) string {
	t.Helper()
	dest := filepath.Join(dir, name)
	copySample(t, sample, dest)
	return dest
}

func TestRunPassesValidReport(t *testing.T) {
	dir := t.TempDir()
	writeReport(t, dir, validName, "valid-report.md")
	var out bytes.Buffer
	if code := run([]string{dir}, &out); code != 0 {
		t.Fatalf("run() = %d, want 0; output:\n%s", code, out.String())
	}
	if !strings.Contains(out.String(), "PASS") {
		t.Errorf("output should report PASS: %s", out.String())
	}
}

func TestRunAllowsGitkeep(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".gitkeep"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if code := run([]string{dir}, &out); code != 0 {
		t.Fatalf("run() with .gitkeep = %d, want 0; output:\n%s", code, out.String())
	}
}

func TestRunFailsInvalidReport(t *testing.T) {
	for _, tc := range []struct {
		sample string
		want   string
	}{
		{"invalid-token.md", "token/key"},
		{"invalid-private-path-space.md", "私有路徑"},
		{"invalid-email.md", "電子郵件"},
	} {
		t.Run(tc.sample, func(t *testing.T) {
			dir := t.TempDir()
			writeReport(t, dir, validName, tc.sample)
			var out bytes.Buffer
			if code := run([]string{dir}, &out); code != 1 {
				t.Fatalf("run() = %d, want 1; output:\n%s", code, out.String())
			}
			if !strings.Contains(out.String(), tc.want) {
				t.Errorf("output should contain %q: %s", tc.want, out.String())
			}
		})
	}
}

func TestRunRejectsDisallowedFiles(t *testing.T) {
	for _, name := range []string{
		"valid.md",
		"raw.jsonl",
		"env.txt",
		"2026-12-16T151611Z-e24f9f.md",
		"2026-12-16T151611Z-E24F9FD.md",
		"2026-12-16T151611Z-e24f9fd.txt",
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeReport(t, dir, name, "valid-report.md")
			var out bytes.Buffer
			if code := run([]string{dir}, &out); code != 1 {
				t.Fatalf("run() = %d, want 1; output:\n%s", code, out.String())
			}
			if !strings.Contains(out.String(), "檔名必須為") {
				t.Errorf("output should mention filename rule: %s", out.String())
			}
		})
	}
}

func TestRunRejectsSubdirectory(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "nested")
	writeReport(t, sub, validName, "valid-report.md")
	var out bytes.Buffer
	if code := run([]string{dir}, &out); code != 1 {
		t.Fatalf("run() = %d, want 1; output:\n%s", code, out.String())
	}
	if !strings.Contains(out.String(), "不允許子目錄") {
		t.Errorf("output should mention subdirectory: %s", out.String())
	}
}

func TestRunRejectsSymlink(t *testing.T) {
	dir := t.TempDir()
	target := writeReport(t, t.TempDir(), validName, "valid-report.md")
	if err := os.Symlink(target, filepath.Join(dir, validName)); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	var out bytes.Buffer
	if code := run([]string{dir}, &out); code != 1 {
		t.Fatalf("run() = %d, want 1; output:\n%s", code, out.String())
	}
	if !strings.Contains(out.String(), "符號連結") {
		t.Errorf("output should mention symlink: %s", out.String())
	}
}

func TestRunRejectsDirectFileWithBadName(t *testing.T) {
	dir := t.TempDir()
	path := writeReport(t, dir, "valid.md", "valid-report.md")
	var out bytes.Buffer
	if code := run([]string{path}, &out); code != 1 {
		t.Fatalf("run() = %d, want 1; output:\n%s", code, out.String())
	}
	if !strings.Contains(out.String(), "檔名必須為") {
		t.Errorf("output should mention filename rule: %s", out.String())
	}
}

func TestRunEmptyOrMissingDirectoryPasses(t *testing.T) {
	dir := t.TempDir()
	var out bytes.Buffer
	if code := run([]string{dir}, &out); code != 0 {
		t.Fatalf("empty dir run() = %d, want 0; output:\n%s", code, out.String())
	}
	out.Reset()
	missing := filepath.Join(dir, "does-not-exist")
	if code := run([]string{missing}, &out); code != 0 {
		t.Fatalf("missing dir run() = %d, want 0; output:\n%s", code, out.String())
	}
	if !strings.Contains(out.String(), "INFO") {
		t.Errorf("missing dir should print INFO: %s", out.String())
	}
}

func TestRunResolvesRepoRelativePathFromVerifyDir(t *testing.T) {
	root := t.TempDir()
	verifyDir := filepath.Join(root, "verify")
	writeReport(t, filepath.Join(verifyDir, "reports"), validName, "valid-report.md")
	if err := os.MkdirAll(verifyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(verifyDir)

	var out bytes.Buffer
	if code := run([]string{"verify/reports"}, &out); code != 0 {
		t.Fatalf("run(verify/reports) from verify/ = %d, want 0; output:\n%s", code, out.String())
	}
	if !strings.Contains(out.String(), "PASS") {
		t.Errorf("expected PASS for resolved path: %s", out.String())
	}
}

func TestRunAcceptsValidM1Report(t *testing.T) {
	dir := t.TempDir()
	writeReport(t, dir, validName, "valid-m1-report.md")
	var out bytes.Buffer
	if code := run([]string{dir}, &out); code != 0 {
		t.Fatalf("run() = %d, want 0; output:\n%s", code, out.String())
	}
	if !strings.Contains(out.String(), "PASS") {
		t.Errorf("output should report PASS: %s", out.String())
	}
}

func TestRunRequirePassRejectsNotRun(t *testing.T) {
	dir := t.TempDir()
	source := t.TempDir()
	writeReport(t, source, validName, "valid-m1-report.md")
	content, err := os.ReadFile(filepath.Join(source, validName))
	if err != nil {
		t.Fatal(err)
	}
	injected := strings.Replace(string(content), "## U5 第二週仍使用\n- 步驟:", "## U5 第二週仍使用\n- 步驟:", 1)
	idx := strings.LastIndex(injected, "- 狀態: PASS")
	if idx < 0 {
		t.Fatal("no PASS status found")
	}
	injected = injected[:idx] + strings.Replace(injected[idx:], "- 狀態: PASS", "- 狀態: 未執行", 1)
	idx = strings.LastIndex(injected, "- 原因: passed")
	if idx < 0 {
		t.Fatal("no passed reason found")
	}
	injected = injected[:idx] + strings.Replace(injected[idx:], "- 原因: passed", "- 原因: needs-host", 1)
	if err := os.WriteFile(filepath.Join(dir, validName), []byte(injected), 0o644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if code := run([]string{dir, "-require-pass"}, &out); code != 1 {
		t.Fatalf("run(-require-pass) = %d, want 1; output:\n%s", code, out.String())
	}
	if !strings.Contains(out.String(), "案例未全 PASS") {
		t.Errorf("output should explain require-pass failure: %s", out.String())
	}
}

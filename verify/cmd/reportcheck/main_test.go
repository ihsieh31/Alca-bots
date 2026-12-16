package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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

func TestRunPassesValidReport(t *testing.T) {
	dir := t.TempDir()
	copySample(t, "valid-report.md", filepath.Join(dir, "valid.md"))
	var out bytes.Buffer
	if code := run([]string{dir}, &out); code != 0 {
		t.Fatalf("run() = %d, want 0; output:\n%s", code, out.String())
	}
	if !strings.Contains(out.String(), "PASS") {
		t.Errorf("output should report PASS: %s", out.String())
	}
}

func TestRunFailsInvalidReport(t *testing.T) {
	dir := t.TempDir()
	copySample(t, "invalid-token.md", filepath.Join(dir, "invalid.md"))
	var out bytes.Buffer
	if code := run([]string{dir}, &out); code != 1 {
		t.Fatalf("run() = %d, want 1; output:\n%s", code, out.String())
	}
	if !strings.Contains(out.String(), "token/key") {
		t.Errorf("output should list token reason: %s", out.String())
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
	copySample(t, "valid-report.md", filepath.Join(verifyDir, "reports", "valid.md"))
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

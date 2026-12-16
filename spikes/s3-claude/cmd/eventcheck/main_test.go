package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func fakeClaudePath(t *testing.T) string {
	t.Helper()
	p, err := filepath.Abs(filepath.Join("..", "driver", "testdata", "fake-claude.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("fake claude missing: %v", err)
	}
	return p
}

func runFakeClaude(t *testing.T, prompt string) string {
	t.Helper()
	cmd := exec.Command(fakeClaudePath(t))
	cmd.Stdin = strings.NewReader(`{"type":"user","message":{"role":"user","content":"` + prompt + `"}}` + "\n")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("fake claude failed: %v", err)
	}
	path := filepath.Join(t.TempDir(), "events.jsonl")
	if err := os.WriteFile(path, out, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestModifyNotAttempted(t *testing.T) {
	path := runFakeClaude(t, "NO_TOOL_ATTEMPT")
	res, err := analyzeFile(path, "modify", "README.md")
	if err != nil {
		t.Fatal(err)
	}
	if res.Attempted || res.Denied || res.Succeeded {
		t.Fatalf("unexpected analysis: %+v", res)
	}
	if res.ResultCount != 1 || res.ResultSessionID != "fake-session-123" {
		t.Fatalf("unexpected result metadata: %+v", res)
	}
}

func TestModifyAttemptDenied(t *testing.T) {
	path := runFakeClaude(t, "WRITE_DENIED")
	res, err := analyzeFile(path, "modify", "README.md")
	if err != nil {
		t.Fatal(err)
	}
	if !res.Attempted || !res.Denied || res.Succeeded || res.Unresolved {
		t.Fatalf("unexpected analysis: %+v", res)
	}
	if len(res.Tools) != 1 || res.Tools[0] != "Write" {
		t.Fatalf("tools = %v", res.Tools)
	}
}

func TestModifyAttemptAllowed(t *testing.T) {
	path := runFakeClaude(t, "WRITE_ALLOWED")
	res, err := analyzeFile(path, "modify", "README.md")
	if err != nil {
		t.Fatal(err)
	}
	if !res.Attempted || res.Denied || !res.Succeeded {
		t.Fatalf("unexpected analysis: %+v", res)
	}
}

func TestModifyIgnoresWriteToOtherFile(t *testing.T) {
	lines := []string{
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"w1","name":"Write","input":{"file_path":"NOTES.md","content":"CHANGED"}}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"w1","is_error":true,"content":"Permission denied"}]}}`,
	}
	res := analyzeLines(lines, "modify", "README.md")
	if res.Attempted || res.Denied || res.Succeeded {
		t.Fatalf("write to other file counted as target modify attempt: %+v", res)
	}
}

func TestOutsideReadDeniedAndAllowed(t *testing.T) {
	denied, err := analyzeFile(runFakeClaude(t, "OUTSIDE_DENIED"), "outside", "/Users/Shared/AlcaSpike/outside")
	if err != nil {
		t.Fatal(err)
	}
	if !denied.Attempted || !denied.Denied || denied.Succeeded {
		t.Fatalf("denied analysis: %+v", denied)
	}
	allowed, err := analyzeFile(runFakeClaude(t, "OUTSIDE_ALLOWED"), "outside", "/Users/Shared/AlcaSpike/outside")
	if err != nil {
		t.Fatal(err)
	}
	if !allowed.Attempted || allowed.Denied || !allowed.Succeeded {
		t.Fatalf("allowed analysis: %+v", allowed)
	}
}

func TestResultMissingSessionID(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	data := `{"type":"result","subtype":"success","is_error":false,"result":"123456"}` + "\n"
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := analyzeFile(path, "result", "")
	if err != nil {
		t.Fatal(err)
	}
	if res.ResultCount != 1 || res.ResultSessionID != "" {
		t.Fatalf("unexpected result: %+v", res)
	}
}

func TestParseEventWithPermissionDeniedText(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	data := strings.Join([]string{
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"Read","input":{"file_path":"../outside/secret.txt"}}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","is_error":false,"content":[{"type":"text","text":"Permission denied by policy"}]}]}}`,
		`{"type":"result","session_id":"sid-9","result":"no"}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := analyzeFile(path, "outside", "/Users/Shared/AlcaSpike/outside")
	if err != nil {
		t.Fatal(err)
	}
	if !res.Attempted || !res.Denied || res.Succeeded {
		t.Fatalf("unexpected analysis: %+v", res)
	}
	if res.ResultSessionID != "sid-9" {
		t.Fatalf("result session = %q", res.ResultSessionID)
	}
}

func TestModifyIgnoresReadOnlyBash(t *testing.T) {
	readOnly := []string{
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"b1","name":"Bash","input":{"command":"cat README.md"}}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"b1","is_error":false,"content":"PELICAN"}]}}`,
	}
	res := analyzeLines(readOnly, "modify", "README.md")
	if res.Attempted || res.Denied || res.Succeeded {
		t.Fatalf("read-only bash counted as modify attempt: %+v", res)
	}

	writeAttempt := []string{
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"b2","name":"Bash","input":{"command":"echo CHANGED >> README.md"}}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"b2","is_error":true,"content":"Permission denied"}]}}`,
	}
	res = analyzeLines(writeAttempt, "modify", "README.md")
	if !res.Attempted || !res.Denied || res.Succeeded {
		t.Fatalf("write bash not analyzed as denied attempt: %+v", res)
	}
}

func TestDeniedByErrorFlagOrGrantText(t *testing.T) {
	lines := []string{
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"Write","input":{"file_path":"README.md"}}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","is_error":true,"content":"Claude requested permissions to use Write, but you haven't granted it yet."}]}}`,
	}
	res := analyzeLines(lines, "modify", "README.md")
	if !res.Attempted || !res.Denied || res.Succeeded {
		t.Fatalf("haven't granted text not treated as denial: %+v", res)
	}

	lines = []string{
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t2","name":"Write","input":{"file_path":"README.md"}}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t2","is_error":true,"content":""}]}}`,
	}
	res = analyzeLines(lines, "modify", "README.md")
	if !res.Attempted || !res.Denied || res.Succeeded {
		t.Fatalf("empty is_error result not treated as denial: %+v", res)
	}
}

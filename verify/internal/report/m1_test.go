package report

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func m1Sample(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestM1RequiresEveryCase(t *testing.T) {
	if len(M1Cases) != 19 {
		t.Fatalf("len(M1Cases) = %d, want 19", len(M1Cases))
	}
	ids := make(map[string]bool)
	for _, c := range M1Cases {
		if ids[c.ID] {
			t.Errorf("duplicate case ID %s", c.ID)
		}
		ids[c.ID] = true
	}
	for _, id := range []string{"R1", "R8", "P1", "P3", "H1", "H3", "U1", "U5"} {
		if !ids[id] {
			t.Errorf("missing case %s", id)
		}
	}
	if err := CheckM1(m1Sample(t, "valid-m1-report.md")); err != nil {
		t.Errorf("valid M1 report failed CheckM1: %v", err)
	}
	problems := Check(m1Sample(t, "invalid-m1-missing-case.md"))
	if len(problems) == 0 || !strings.Contains(strings.Join(problems, "\n"), "缺少案例：R8") {
		t.Errorf("missing-case problems = %v, want missing R8", problems)
	}
}

func TestM1RejectsPrivateFields(t *testing.T) {
	problems := Check(m1Sample(t, "invalid-m1-private-output.md"))
	if len(problems) == 0 || !strings.Contains(strings.Join(problems, "\n"), "私有路徑") {
		t.Errorf("private-output problems = %v, want private path", problems)
	}
	valid := m1Sample(t, "valid-m1-report.md")
	for _, deny := range []string{
		"- 觀察: /Users/",
		"- 觀察: continuation=成功续接",
		"- 量測: log_tail=",
	} {
		content := strings.Replace(valid, "- 原因: passed", "- 原因: passed\n"+deny, 1)
		if err := CheckM1(content); err == nil {
			t.Errorf("M1 report with %q should fail", deny)
		}
	}
}

func TestM0ReportStillAccepted(t *testing.T) {
	content := m1Sample(t, "valid-report.md")
	if problems := Check(content); len(problems) != 0 {
		t.Errorf("M0 report must still pass Check: %v", problems)
	}
	if !strings.Contains(content, "# M0 主機驗證報告") {
		t.Fatal("sample is not an M0 report")
	}
}

func TestInfoNeverBecomesPass(t *testing.T) {
	entries := []LogEntry{
		{Kind: "RESULT", ID: "R1", Status: "INFO", Detail: "needs-host: 缺少真 iPhone"},
		{Kind: "RESULT", ID: "R2", Status: "PASS", Detail: "ok"},
	}
	result := BuildM1(Meta{
		Commit: "e24f9fd", Device: "Mac14,2", OS: "macOS 26.6.2 (arm64)",
		Programs: "engine 2.1.9 build OK", TimeUTC: "2026-12-17T12:00:00Z",
	}, entries)
	var r1 M1CaseResult
	for _, c := range result.Cases {
		if c.ID == "R1" {
			r1 = c
			break
		}
	}
	if r1.Status != StatusNotRun || r1.Reason != ReasonNeedsHost {
		t.Errorf("INFO mapping = %s/%s, want 未執行/needs-host", r1.Status, r1.Reason)
	}
	text := RenderM1(result)
	if strings.Contains(text, "## R1 ") && strings.Contains(text[strings.Index(text, "## R1 "):strings.Index(text, "## R2 ")], "- 狀態: PASS") {
		t.Errorf("INFO must not become PASS:\n%s", text)
	}
	if err := CheckM1(text); err != nil {
		t.Errorf("generated M1 report failed CheckM1: %v", err)
	}
}

func TestM1RequirePassRejectsNotRun(t *testing.T) {
	valid := m1Sample(t, "valid-m1-report.md")
	notRun := strings.Replace(valid, "## R8 併發上限\n- 步驟:", "## R8 併發上限\n- 狀態: 未執行\n- 原因: needs-host\n- 步驟:", 1)
	if err := CheckM1(notRun); err == nil {
		t.Fatal("report with not-run case should fail grammar because fixed field order changed")
	}
	proper := strings.Replace(valid, "- 狀態: PASS\n- 原因: passed\n- 量測: ack_ms=180 ms; fixed_tokens=1200 tokens", "- 狀態: 未執行\n- 原因: needs-host\n- 量測: ack_ms=180 ms; fixed_tokens=1200 tokens", 1)
	if err := CheckM1(proper); err != nil {
		t.Fatalf("grammar should still accept not-run case: %v", err)
	}
}

func TestM1RenderIncludesFixedMeasurements(t *testing.T) {
	meta := Meta{Commit: "e24f9fd", Device: "Mac14,2", OS: "macOS 26.6.2 (arm64)", Programs: "engine 2.1.9 build OK", TimeUTC: "2026-12-17T12:00:00Z"}
	entries := []LogEntry{
		{Kind: "MEASURE", ID: "R1", Name: "ack_ms", Value: "180", Unit: "ms"},
		{Kind: "MEASURE", ID: "R1", Name: "fixed_tokens", Value: "1200", Unit: "tokens"},
		{Kind: "MEASURE", ID: "R1", Name: "log_tail", Value: "123", Unit: "s"},
	}
	result := BuildM1(meta, entries)
	text := RenderM1(result)
	for _, want := range []string{"- 量測: ack_ms=180 ms; fixed_tokens=1200 tokens"} {
		if !strings.Contains(text, want) {
			t.Errorf("render missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "log_tail") {
		t.Errorf("unknown measurement leaked:\n%s", text)
	}
}

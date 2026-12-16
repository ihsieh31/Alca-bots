package report

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCleanTextRemovesPrivateDataAndTruncates(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want []string
		deny []string
	}{
		{
			name: "private paths",
			in:   "讀取 /Users/alice/secret.txt 與 /home/bob/work 以及 ~/notes，還有 /private/var/tmp/x",
			want: []string{"<private-path>", "<home>"},
			deny: []string{"/Users/", "/home/", "~/notes", "/private/"},
		},
		{
			name: "tokens and emails",
			in:   "sk-ant-api03-abcdefgh12345678 CLAUDE_CODE_OAUTH_TOKEN=abc123def456 eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0In0.sig alice@example.com 0123456789abcdef0123456789abcdef deadbeefdeadbeefdeadbeefdeadbeef",
			want: []string{"<redacted>"},
			deny: []string{"sk-ant", "abc123def456", "eyJhbGci", "alice@example.com", "0123456789abcdef0123456789abcdef", "deadbeefdeadbeefdeadbeefdeadbeef"},
		},
		{
			name: "whitespace and ansi",
			in:   "\x1b[31mred\x1b[0m\nline\ttwo",
			want: []string{"red line two"},
			deny: []string{"\x1b", "\n", "\t"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := CleanText(tc.in)
			for _, want := range tc.want {
				if !strings.Contains(got, want) {
					t.Errorf("CleanText() = %q, want substring %q", got, want)
				}
			}
			for _, deny := range tc.deny {
				if strings.Contains(got, deny) {
					t.Errorf("CleanText() = %q, must not contain %q", got, deny)
				}
			}
		})
	}

	long := CleanText(strings.Repeat("字", MaxTextRunes+50))
	if got := len([]rune(long)); got != MaxTextRunes {
		t.Errorf("truncated length = %d, want %d", got, MaxTextRunes)
	}
	if !strings.HasSuffix(long, "…") {
		t.Errorf("truncated text should end with ellipsis: %q", long)
	}
}

func TestParseLog(t *testing.T) {
	log := strings.Join([]string{
		"some raw output",
		"RESULT\tM0-1\tPASS\t回合完成",
		"RESULT\tS3-H2\tFAIL\t續接失敗",
		"RESULT\tM0-4\tINFO\tpage served",
		"MEASURE\tM0-1\tfirst_event_s\t1.234\ts",
		"RESULT\tbad",
	}, "\n")
	entries := ParseLog(log)
	if len(entries) != 4 {
		t.Fatalf("len(entries) = %d, want 4: %#v", len(entries), entries)
	}
	if entries[0].ID != "M0-1" || entries[0].Status != "PASS" || entries[0].Detail != "回合完成" {
		t.Errorf("unexpected first entry: %#v", entries[0])
	}
	if entries[1].ID != "M0-3" || entries[1].Status != "FAIL" {
		t.Errorf("S3-H2 should map to M0-3: %#v", entries[1])
	}
	if entries[2].Status != "INFO" || entries[2].Detail != "page served" {
		t.Errorf("unexpected info entry: %#v", entries[2])
	}
	if entries[3].Kind != "MEASURE" || entries[3].Name != "first_event_s" || entries[3].Value != "1.234" || entries[3].Unit != "s" {
		t.Errorf("unexpected measure entry: %#v", entries[3])
	}
}

func TestBuildAndRenderReportPassesCheck(t *testing.T) {
	meta := Meta{
		Commit:   "E24F9FD30EFB9D2DB67D9F3A44ECB0E4BEA5D9BA",
		Device:   "Mac14,2",
		OS:       "macOS 26.6.2 (arm64)",
		Programs: "claude 2.1.9 (Claude Code)",
		TimeUTC:  "2026-12-16T15:00:00Z",
	}
	entries := []LogEntry{
		{Kind: "RESULT", ID: "M0-1", Status: "PASS", Detail: "完成，路徑 /Users/alice/secret.txt"},
		{Kind: "MEASURE", ID: "M0-1", Name: "first_event_s", Value: "1.234", Unit: "s"},
		{Kind: "RESULT", ID: "M0-2", Status: "INFO", Detail: "缺少測試帳號 alcaspike-a"},
		{Kind: "RESULT", ID: "M0-3", Status: "FAIL", Detail: "續接回覆不含前一回合內容"},
		{Kind: "RESULT", ID: "M0-4", Status: "SKIP", Detail: "沒有真 iPhone"},
	}
	r := Build(meta, entries)
	if r.Meta.Commit != "e24f9fd30efb9d2db67d9f3a44ecb0e4bea5d9ba" {
		t.Errorf("commit = %q, want lowercase full hash", r.Meta.Commit)
	}
	byID := map[string]CaseResult{}
	for _, c := range r.Cases {
		byID[c.ID] = c
	}
	if byID["M0-1"].Status != StatusPass || strings.Contains(byID["M0-1"].Observation, "/Users/") {
		t.Errorf("M0-1 = %#v, want PASS with cleaned observation", byID["M0-1"])
	}
	if len(byID["M0-1"].Measures) != 1 {
		t.Errorf("M0-1 measures = %#v, want 1", byID["M0-1"].Measures)
	}
	if byID["M0-2"].Status != StatusNotRun || byID["M0-2"].NotRunReason != "缺少測試帳號 alcaspike-a" {
		t.Errorf("M0-2 = %#v, want 未執行 with INFO reason", byID["M0-2"])
	}
	if byID["M0-3"].Status != StatusFail {
		t.Errorf("M0-3 status = %q, want FAIL", byID["M0-3"].Status)
	}
	if byID["M0-4"].Status != StatusNotRun || byID["M0-4"].NotRunReason != "沒有真 iPhone" {
		t.Errorf("M0-4 = %#v, want 未執行 with SKIP reason", byID["M0-4"])
	}
	if byID["M0-5"].Status != StatusPass {
		t.Errorf("M0-5 status = %q, want PASS", byID["M0-5"].Status)
	}

	rendered := Render(r)
	if problems := Check(rendered); len(problems) != 0 {
		t.Fatalf("generated report failed Check: %v\n%s", problems, rendered)
	}
	if !strings.Contains(rendered, "- 量測: first_event_s=1.234 s") {
		t.Errorf("rendered report missing measure:\n%s", rendered)
	}
}

func TestCheckValidSample(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "testdata", "valid-report.md"))
	if err != nil {
		t.Fatal(err)
	}
	if problems := Check(string(data)); len(problems) != 0 {
		t.Errorf("valid sample failed Check: %v", problems)
	}
}

func TestCheckInvalidSamples(t *testing.T) {
	tests := []struct {
		file string
		want string
	}{
		{"invalid-missing-case.md", "缺少案例：M0-2"},
		{"invalid-status.md", "狀態值不合法"},
		{"invalid-private-path.md", "私有路徑"},
		{"invalid-token.md", "token/key"},
		{"invalid-code-block.md", "程式碼區塊"},
		{"invalid-terminal-output.md", "終端輸出"},
		{"invalid-extra-field.md", "不在固定清單"},
		{"invalid-missing-field.md", "缺少必要欄位：裝置"},
	}
	for _, tc := range tests {
		t.Run(tc.file, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join("..", "..", "testdata", tc.file))
			if err != nil {
				t.Fatal(err)
			}
			problems := Check(string(data))
			if len(problems) == 0 {
				t.Fatalf("invalid sample %s unexpectedly passed", tc.file)
			}
			joined := strings.Join(problems, "\n")
			if !strings.Contains(joined, tc.want) {
				t.Errorf("problems = %v, want substring %q", problems, tc.want)
			}
		})
	}
}

func TestCheckEmptyReport(t *testing.T) {
	problems := Check("")
	if len(problems) == 0 {
		t.Fatal("empty report should fail")
	}
}

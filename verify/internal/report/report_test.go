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
			in:   "讀取 /Users/alice/secret.txt 與 /home/bob/work，還有 /private/var/tmp/x",
			want: []string{"<private-path>"},
			deny: []string{"/Users/", "/home/", "/private/"},
		},
		{
			name: "tilde path",
			in:   "筆記在 ~/notes/todo.txt",
			want: []string{"<home>"},
			deny: []string{"~/notes", "todo.txt"},
		},
		{
			name: "private paths with spaces and quotes",
			in:   `alice@example.com 讀取 "/Users/alice/Client Acme/payroll.csv" 與 '/Users/bob/My Folder/secret.txt' 還有 /Users/carol/Client Files/report.pdf`,
			want: []string{"<private-path>", "<redacted>"},
			deny: []string{"/Users/", "Client Acme", "My Folder", "payroll.csv", "secret.txt", "report.pdf", "alice@example.com"},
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
		Programs: "engine 2.1.9 (Claude Code) sha256 0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef build OK",
		TimeUTC:  "2026-12-16T15:00:00Z",
	}
	entries := []LogEntry{
		{Kind: "RESULT", ID: "M0-1", Status: "PASS", Detail: "完成，路徑 /Users/alice/Client Acme/secret.txt"},
		{Kind: "MEASURE", ID: "M0-1", Name: "first_event_s", Value: "1.234", Unit: "s"},
		{Kind: "MEASURE", ID: "M0-1", Name: "bad value", Value: "12abc", Unit: "s"},
		{Kind: "RESULT", ID: "M0-2", Status: "INFO", Detail: "缺少測試帳號 alcaspike-a；請執行 sudo spikes/setup-users.sh"},
		{Kind: "RESULT", ID: "M0-3", Status: "FAIL", Detail: "續接回覆不含前一回合內容"},
		{Kind: "RESULT", ID: "M0-4", Status: "SKIP", Detail: "m0_1_not_passed"},
	}
	r := Build(meta, entries, M05Pass)
	if r.Meta.Commit != "e24f9fd30efb9d2db67d9f3a44ecb0e4bea5d9ba" {
		t.Errorf("commit = %q, want lowercase full hash", r.Meta.Commit)
	}
	byID := map[string]CaseResult{}
	for _, c := range r.Cases {
		byID[c.ID] = c
	}
	if byID["M0-1"].Status != StatusPass || byID["M0-1"].Reason != ReasonPassed {
		t.Errorf("M0-1 = %#v, want PASS/passed", byID["M0-1"])
	}
	if len(byID["M0-1"].Measures) != 1 {
		t.Errorf("M0-1 measures = %#v, want 1 numeric measure", byID["M0-1"].Measures)
	}
	if byID["M0-2"].Status != StatusNotRun || byID["M0-2"].Reason != ReasonMissingTestAccount {
		t.Errorf("M0-2 = %#v, want 未執行/missing_test_account", byID["M0-2"])
	}
	if byID["M0-3"].Status != StatusFail || byID["M0-3"].Reason != ReasonCheckFailed {
		t.Errorf("M0-3 = %#v, want FAIL/check_failed", byID["M0-3"])
	}
	if byID["M0-4"].Status != StatusNotRun || byID["M0-4"].Reason != ReasonM01NotPassed {
		t.Errorf("M0-4 = %#v, want 未執行/m0_1_not_passed", byID["M0-4"])
	}
	if byID["M0-5"].Status != StatusPass || byID["M0-5"].Reason != ReasonPassed {
		t.Errorf("M0-5 = %#v, want PASS/passed", byID["M0-5"])
	}

	rendered := Render(r)
	if problems := Check(rendered); len(problems) != 0 {
		t.Fatalf("generated report failed Check: %v\n%s", problems, rendered)
	}
	for _, want := range []string{
		"- 原因: missing_test_account",
		"- 原因: check_failed",
		"- 原因: m0_1_not_passed",
		"- 量測: first_event_s=1.234 s",
	} {
		if !strings.Contains(rendered, want) {
			t.Errorf("rendered report missing %q:\n%s", want, rendered)
		}
	}
	for _, deny := range []string{"/Users/", "Client Acme", "secret.txt", "alcaspike-a", "續接回覆", "12abc"} {
		if strings.Contains(rendered, deny) {
			t.Errorf("rendered report leaked free text %q:\n%s", deny, rendered)
		}
	}
}

func TestBuildM05States(t *testing.T) {
	meta := Meta{Commit: "e24f9fd", Device: "Mac14,2", OS: "macOS 26.6.2 (arm64)", Programs: "engine 2.1.9 build OK", TimeUTC: "2026-12-16T15:00:00Z"}
	for _, tc := range []struct {
		m05        string
		wantStatus string
		wantReason string
	}{
		{M05Pending, StatusNotRun, ReasonPendingCheck},
		{M05Pass, StatusPass, ReasonPassed},
		{M05Fail, StatusFail, ReasonCheckFailed},
	} {
		r := Build(meta, nil, tc.m05)
		var got CaseResult
		for _, c := range r.Cases {
			if c.ID == "M0-5" {
				got = c
			}
		}
		if got.Status != tc.wantStatus || got.Reason != tc.wantReason {
			t.Errorf("Build(m05=%s) M0-5 = %s/%s, want %s/%s", tc.m05, got.Status, got.Reason, tc.wantStatus, tc.wantReason)
		}
		if problems := Check(Render(r)); len(problems) != 0 {
			t.Errorf("Build(m05=%s) failed Check: %v", tc.m05, problems)
		}
	}
}

func TestBuildSanitizesMetaVersionString(t *testing.T) {
	r := Build(Meta{
		Commit:   "e24f9fd",
		Device:   "Mac14,2",
		OS:       "macOS 26.6.2 (arm64)",
		Programs: "claude 2.1.9; /Users/alice/bin/claude; sha256 abc:def alice@example.com",
		TimeUTC:  "2026-12-16T15:00:00Z",
	}, nil, M05Pass)
	if strings.ContainsAny(r.Meta.Programs, `;/:@`) {
		t.Errorf("programs contains disallowed characters: %q", r.Meta.Programs)
	}
	if problems := Check(Render(r)); len(problems) != 0 {
		t.Errorf("sanitized report failed Check: %v", problems)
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
		{"invalid-private-path-space.md", "私有路徑"},
		{"invalid-email.md", "電子郵件"},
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

func TestCheckWhitelistRejectsUnknownLines(t *testing.T) {
	valid, err := os.ReadFile(filepath.Join("..", "..", "testdata", "valid-report.md"))
	if err != nil {
		t.Fatal(err)
	}
	content := strings.Replace(string(valid), "- 原因: passed", "- 原因: passed\n- 觀察: 自由文字", 1)
	problems := Check(content)
	if len(problems) == 0 {
		t.Fatal("report with extra free-text line should fail whitelist")
	}
	if !strings.Contains(strings.Join(problems, "\n"), "不在固定清單") {
		t.Errorf("problems = %v, want fixed-list error", problems)
	}
}

func TestCheckEmptyReport(t *testing.T) {
	problems := Check("")
	if len(problems) == 0 {
		t.Fatal("empty report should fail")
	}
}

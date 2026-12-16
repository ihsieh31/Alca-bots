// Package report 定義 M0 主機驗證報告的固定欄位、清理規則、產生與檢查。
package report

import (
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	StatusPass   = "PASS"
	StatusFail   = "FAIL"
	StatusNotRun = "未執行"

	ReasonPassed             = "passed"
	ReasonCheckFailed        = "check_failed"
	ReasonBuildFailed        = "build_failed"
	ReasonMissingTestAccount = "missing_test_account"
	ReasonMissingToken       = "missing_token"
	ReasonMissingEngine      = "missing_engine"
	ReasonMissingDriver      = "missing_driver"
	ReasonSetupFailed        = "setup_failed"
	ReasonM01NotPassed       = "m0_1_not_passed"
	ReasonManualNotRun       = "manual_not_run"
	ReasonManualFailed       = "manual_failed"
	ReasonPendingCheck       = "pending_check"
	ReasonNotRun             = "not_run"

	M05Pending = "pending"
	M05Pass    = "pass"
	M05Fail    = "fail"

	MaxTextRunes = 400
)

// AllReasons 是公開報告允許出現的固定原因代碼。
var AllReasons = map[string]bool{
	ReasonPassed:             true,
	ReasonCheckFailed:        true,
	ReasonBuildFailed:        true,
	ReasonMissingTestAccount: true,
	ReasonMissingToken:       true,
	ReasonMissingEngine:      true,
	ReasonMissingDriver:      true,
	ReasonSetupFailed:        true,
	ReasonM01NotPassed:       true,
	ReasonManualNotRun:       true,
	ReasonManualFailed:       true,
	ReasonPendingCheck:       true,
	ReasonNotRun:             true,
}

var (
	passReasons = map[string]bool{
		ReasonPassed: true,
	}
	failReasons = map[string]bool{
		ReasonCheckFailed:        true,
		ReasonBuildFailed:        true,
		ReasonMissingTestAccount: true,
		ReasonMissingToken:       true,
		ReasonMissingEngine:      true,
		ReasonMissingDriver:      true,
		ReasonSetupFailed:        true,
		ReasonManualFailed:       true,
		ReasonNotRun:             true,
	}
	notRunReasons = map[string]bool{
		ReasonMissingTestAccount: true,
		ReasonMissingToken:       true,
		ReasonMissingEngine:      true,
		ReasonMissingDriver:      true,
		ReasonBuildFailed:        true,
		ReasonSetupFailed:        true,
		ReasonM01NotPassed:       true,
		ReasonManualNotRun:       true,
		ReasonNotRun:             true,
		ReasonPendingCheck:       true,
	}
)

// Case 是報告中固定的一個 M0 案例。
type Case struct {
	ID       string
	Title    string
	Step     string
	Expected string
}

// Cases 是 M0 報告的固定案例清單與順序。
var Cases = []Case{
	{
		ID:       "M0-1",
		Title:    "唯讀回合",
		Step:     "以測試帳號執行選定引擎的唯讀回合，確認預期答案、程序擁有者與唯讀限制。",
		Expected: "回覆含預期答案；引擎程序屬於測試帳號；修改唯讀樣本或讀取工作區外檔案失敗。",
	},
	{
		ID:       "M0-2",
		Title:    "取消",
		Step:     "長回合進行中取消引擎程序群組。",
		Expected: "程序群組在時限內全部退出，沒有殘留子程序。",
	},
	{
		ID:       "M0-3",
		Title:    "續接",
		Step:     "結束引擎程序後以保存的 session 識別續接並提問。",
		Expected: "續接後的回覆依賴前一回合內容。",
	},
	{
		ID:       "M0-4",
		Title:    "手機連線",
		Step:     "啟動只聽 loopback 的診斷頁，以 Tailscale Serve 轉成 tailnet HTTPS，在真 iPhone 開啟。",
		Expected: "憑證有效，頁面顯示 M0-1 的回合識別與結果。",
	},
	{
		ID:       "M0-5",
		Title:    "報告",
		Step:     "執行 make verify-host，彙整結果並產生清理摘要。",
		Expected: "verify/reports/ 只有清理過的摘要，原始輸出在 verify/local/，報告檢查通過。",
	},
}

// Meta 是報告開頭的固定環境欄位。
type Meta struct {
	Commit   string
	Device   string
	OS       string
	Programs string
	TimeUTC  string
}

// Measure 是從 MEASURE 行整理出的量測值。
type Measure struct {
	Name  string
	Value string
	Unit  string
}

// CaseResult 是單一 M0 案例的報告內容；只含固定欄位與固定代碼，不含自由文字。
type CaseResult struct {
	ID       string
	Title    string
	Step     string
	Expected string
	Status   string
	Reason   string
	Measures []Measure
}

// Report 是清理後、只含固定欄位的摘要。
type Report struct {
	Meta  Meta
	Cases []CaseResult
}

// LogEntry 是 RESULT 或 MEASURE log 的一行。
type LogEntry struct {
	Kind   string
	ID     string
	Status string
	Detail string
	Name   string
	Value  string
	Unit   string
}

var (
	reANSI        = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
	reUserPath    = regexp.MustCompile(`(?:/Users/|/home/)[^/\s"'<>|]+(?:/(?:[^/\s"'<>|]+(?: [^/\s"'<>|]+)*))*`)
	reWindowsPath = regexp.MustCompile(`C:\\Users\\[^\\\s"'<>|]+(?:\\[^\\\s"'<>|]+)*`)
	rePrivatePath = regexp.MustCompile(`(?:/private|/var/folders|/Volumes|/tmp)/(?:[^/\s"'<>|]+(?: [^/\s"'<>|]+)*)(?:/(?:[^/\s"'<>|]+(?: [^/\s"'<>|]+)*))*`)
	reTildePath   = regexp.MustCompile(`~/(?:[^/\s"'<>|]+(?: [^/\s"'<>|]+)*)(?:/(?:[^/\s"'<>|]+(?: [^/\s"'<>|]+)*))*`)
	reEmail       = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)
	reSensitiveKV = regexp.MustCompile(`(?i)([A-Za-z0-9_]*(?:token|api[_-]?key|secret|password|passwd|authorization)|bearer)(\s*[:=]\s*|\s+)[A-Za-z0-9._~+/=-]{6,}`)
	reSkToken     = regexp.MustCompile(`sk-[A-Za-z0-9_-]{6,}`)
	reJWT         = regexp.MustCompile(`eyJ[A-Za-z0-9_-]{4,}\.[A-Za-z0-9_-]{4,}(?:\.[A-Za-z0-9_-]*)?`)
	reGitHubToken = regexp.MustCompile(`gh[pousr]_[A-Za-z0-9]{8,}`)
	reSlackToken  = regexp.MustCompile(`xox[abprs]-[A-Za-z0-9-]{8,}`)
	reAWSToken    = regexp.MustCompile(`AKIA[0-9A-Z]{12,}`)
	reQueryToken  = regexp.MustCompile(`(?i)([?&](?:k|token|key)=)[^&\s]+`)
	reHexToken    = regexp.MustCompile(`(?i)\b[0-9a-f]{32,}\b`)
	reLongToken   = regexp.MustCompile(`[A-Za-z0-9+/_-]{32,}`)
	reCommitHex   = regexp.MustCompile(`[0-9a-fA-F]{7,40}`)
	reRFC3339UTC  = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z$`)

	reAllowedDevice       = regexp.MustCompile(`[^A-Za-z0-9._ (),-]`)
	reAllowedOS           = regexp.MustCompile(`[^A-Za-z0-9._ ()-]`)
	reAllowedProgram      = regexp.MustCompile(`[^A-Za-z0-9._ ()-]`)
	reAllowedMeasureName  = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
	reAllowedMeasureValue = regexp.MustCompile(`^-?[0-9]+(?:\.[0-9]+)?$`)
	reAllowedMeasureUnit  = regexp.MustCompile(`^[A-Za-z%]{1,8}$`)
)

// CleanText 移除私有路徑、token 樣式字串與控制字元，並截斷過長內容。
// 公開報告不再直接搬入自由文字；此函式保留給需要清理本機輔助文字的場合。
func CleanText(s string) string {
	s = reANSI.ReplaceAllString(s, " ")
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || r == '\r' {
			return ' '
		}
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)

	s = reUserPath.ReplaceAllString(s, "<private-path>")
	s = reWindowsPath.ReplaceAllString(s, "<private-path>")
	s = rePrivatePath.ReplaceAllString(s, "<private-path>")
	s = reTildePath.ReplaceAllString(s, "<home>")
	s = reQueryToken.ReplaceAllString(s, "${1}<redacted>")
	s = reEmail.ReplaceAllString(s, "<redacted>")
	s = reSkToken.ReplaceAllString(s, "<redacted>")
	s = reJWT.ReplaceAllString(s, "<redacted>")
	s = reGitHubToken.ReplaceAllString(s, "<redacted>")
	s = reSlackToken.ReplaceAllString(s, "<redacted>")
	s = reAWSToken.ReplaceAllString(s, "<redacted>")
	s = reSensitiveKV.ReplaceAllStringFunc(s, redactKeyValue)
	s = reHexToken.ReplaceAllString(s, "<redacted>")
	s = reLongToken.ReplaceAllStringFunc(s, redactLongToken)

	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) > MaxTextRunes {
		runes := []rune(s)
		s = string(runes[:MaxTextRunes-1]) + "…"
	}
	return s
}

func redactKeyValue(m string) string {
	idx := reSensitiveKV.FindStringSubmatchIndex(m)
	if idx == nil {
		return "<redacted>"
	}
	key := m[idx[2]:idx[3]]
	sep := m[idx[4]:idx[5]]
	if strings.TrimSpace(sep) == "" {
		sep = " "
	}
	return key + sep + "<redacted>"
}

func redactLongToken(m string) string {
	hasLetter := false
	hasDigit := false
	for _, r := range m {
		if unicode.IsLetter(r) && r < unicode.MaxASCII {
			hasLetter = true
		}
		if unicode.IsDigit(r) {
			hasDigit = true
		}
	}
	if hasLetter && hasDigit {
		return "<redacted>"
	}
	return m
}

// NormalizeID 把 spike 的檢查 ID 對應到 M0 案例 ID。
func NormalizeID(id string) string {
	id = strings.ToUpper(strings.TrimSpace(id))
	switch id {
	case "M0-1", "M0-2", "M0-3", "M0-4", "M0-5":
		return id
	case "S3-H1", "S4-H1":
		return "M0-1"
	case "S3-H2", "S4-H4":
		return "M0-3"
	case "S3-M1", "S3-M2", "S4-M1", "S4-M2":
		return "M0-1"
	}
	for _, c := range Cases {
		if strings.HasSuffix(id, c.ID) {
			return c.ID
		}
	}
	return id
}

// ParseLog 讀取 RESULT/MEASURE 行，忽略其他原始輸出。
func ParseLog(data string) []LogEntry {
	var entries []LogEntry
	data = strings.ReplaceAll(data, "\r\n", "\n")
	for _, rawLine := range strings.Split(data, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		fields := strings.Split(line, "\t")
		switch fields[0] {
		case "RESULT":
			if len(fields) < 4 {
				continue
			}
			detail := strings.Join(fields[3:], " ")
			entries = append(entries, LogEntry{
				Kind:   "RESULT",
				ID:     NormalizeID(fields[1]),
				Status: strings.ToUpper(strings.TrimSpace(fields[2])),
				Detail: detail,
			})
		case "MEASURE":
			if len(fields) < 5 {
				continue
			}
			entries = append(entries, LogEntry{
				Kind:  "MEASURE",
				ID:    NormalizeID(fields[1]),
				Name:  strings.TrimSpace(fields[2]),
				Value: strings.TrimSpace(fields[3]),
				Unit:  strings.TrimSpace(fields[4]),
			})
		}
	}
	return entries
}

// Build 把環境資訊與 RESULT/MEASURE 行整理成固定結構的報告。
// 公開報告不包含任何自由文字：RESULT 的說明只在本機 log 保存，這裡只轉成固定原因代碼。
func Build(meta Meta, entries []LogEntry, m05 string) Report {
	out := Report{
		Meta: Meta{
			Commit:   normalizeCommit(meta.Commit),
			Device:   sanitizeCharset(meta.Device, reAllowedDevice, 64, "unknown"),
			OS:       sanitizeCharset(meta.OS, reAllowedOS, 80, "unknown"),
			Programs: sanitizeCharset(meta.Programs, reAllowedProgram, 160, "unknown"),
			TimeUTC:  normalizeTime(meta.TimeUTC),
		},
	}

	byID := make(map[string][]LogEntry)
	for _, e := range entries {
		byID[e.ID] = append(byID[e.ID], e)
	}

	for _, c := range Cases {
		result := CaseResult{
			ID:       c.ID,
			Title:    c.Title,
			Step:     c.Step,
			Expected: c.Expected,
		}
		if c.ID == "M0-5" {
			switch m05 {
			case M05Pass:
				result.Status = StatusPass
				result.Reason = ReasonPassed
			case M05Fail:
				result.Status = StatusFail
				result.Reason = ReasonCheckFailed
			default:
				result.Status = StatusNotRun
				result.Reason = ReasonPendingCheck
			}
			out.Cases = append(out.Cases, result)
			continue
		}

		var passDetails, failDetails, notRunDetails []string
		hasPass, hasFail := false, false

		for _, e := range byID[c.ID] {
			switch e.Kind {
			case "MEASURE":
				m := Measure{
					Name:  strings.TrimSpace(e.Name),
					Value: strings.TrimSpace(e.Value),
					Unit:  strings.TrimSpace(e.Unit),
				}
				if reAllowedMeasureName.MatchString(m.Name) &&
					reAllowedMeasureValue.MatchString(m.Value) &&
					reAllowedMeasureUnit.MatchString(m.Unit) {
					result.Measures = append(result.Measures, m)
				}
			case "RESULT":
				switch e.Status {
				case StatusPass:
					hasPass = true
					if strings.TrimSpace(e.Detail) != "" {
						passDetails = append(passDetails, e.Detail)
					}
				case StatusFail:
					hasFail = true
					if strings.TrimSpace(e.Detail) != "" {
						failDetails = append(failDetails, e.Detail)
					}
				default:
					if strings.TrimSpace(e.Detail) != "" {
						notRunDetails = append(notRunDetails, e.Detail)
					}
				}
			}
		}

		switch {
		case hasFail:
			result.Status = StatusFail
			result.Reason = mapReason(failDetails, true)
		case hasPass:
			result.Status = StatusPass
			result.Reason = ReasonPassed
		default:
			result.Status = StatusNotRun
			result.Reason = mapReason(notRunDetails, false)
		}

		out.Cases = append(out.Cases, result)
	}
	return out
}

func mapReason(details []string, failed bool) string {
	for _, detail := range details {
		code := classifyReason(detail)
		if code == "" {
			continue
		}
		if failed {
			if failReasons[code] {
				return code
			}
			return ReasonCheckFailed
		}
		if notRunReasons[code] {
			return code
		}
		return ReasonNotRun
	}
	if failed {
		return ReasonCheckFailed
	}
	return ReasonNotRun
}

// classifyReason 把 spike 的自由文字說明對應到固定原因代碼，不保留原文字。
func classifyReason(detail string) string {
	lower := strings.ToLower(strings.TrimSpace(detail))
	codes := []string{
		ReasonPendingCheck,
		ReasonM01NotPassed,
		ReasonMissingTestAccount,
		ReasonMissingToken,
		ReasonMissingEngine,
		ReasonMissingDriver,
		ReasonBuildFailed,
		ReasonSetupFailed,
		ReasonManualNotRun,
		ReasonManualFailed,
		ReasonCheckFailed,
		ReasonPassed,
		ReasonNotRun,
	}
	for _, code := range codes {
		if strings.Contains(lower, code) {
			return code
		}
	}

	switch {
	case strings.Contains(detail, "缺少測試帳號"), strings.Contains(detail, "沒有測試帳號"):
		return ReasonMissingTestAccount
	case strings.Contains(detail, "缺少 CLAUDE_CODE_OAUTH_TOKEN"), strings.Contains(detail, "缺少 token"), strings.Contains(detail, "缺少訂閱 token"):
		return ReasonMissingToken
	case strings.Contains(lower, "token") && (strings.Contains(detail, "缺少") || strings.Contains(detail, "未設定")):
		return ReasonMissingToken
	case strings.Contains(detail, "找不到可執行的 claude"), strings.Contains(detail, "缺少引擎"):
		return ReasonMissingEngine
	case strings.Contains(detail, "找不到") && strings.Contains(lower, "driver"):
		return ReasonMissingDriver
	case strings.Contains(lower, "build.sh") && strings.Contains(detail, "失敗"), strings.Contains(detail, "build 失敗"):
		return ReasonBuildFailed
	case strings.Contains(detail, "M0-1 未通過"), strings.Contains(detail, "M0-1 沒過"), strings.Contains(detail, "M0-1") && strings.Contains(detail, "未通過"):
		return ReasonM01NotPassed
	case strings.Contains(detail, "無法準備"), strings.Contains(detail, "權限"):
		return ReasonSetupFailed
	case strings.Contains(detail, "人工"), strings.Contains(detail, "iPhone"), strings.Contains(detail, "手動"), strings.Contains(detail, "非互動"), strings.Contains(detail, "診斷頁"):
		return ReasonManualNotRun
	}
	return ""
}

func sanitizeCharset(s string, disallowed *regexp.Regexp, max int, fallback string) string {
	s = strings.Join(strings.Fields(s), " ")
	s = disallowed.ReplaceAllString(s, " ")
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) > max {
		runes := []rune(s)
		s = strings.TrimSpace(string(runes[:max]))
	}
	if s == "" {
		return fallback
	}
	return s
}

func normalizeCommit(raw string) string {
	m := reCommitHex.FindString(raw)
	if m == "" {
		return "unknown"
	}
	return strings.ToLower(m)
}

func normalizeTime(raw string) string {
	raw = strings.TrimSpace(raw)
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t.UTC().Format("2006-01-02T15:04:05Z")
	}
	if reRFC3339UTC.MatchString(raw) {
		return raw
	}
	return time.Now().UTC().Format("2006-01-02T15:04:05Z")
}

// Render 輸出固定欄位順序的 markdown 報告。
func Render(r Report) string {
	var b strings.Builder
	b.WriteString("# M0 主機驗證報告\n\n")
	fmt.Fprintf(&b, "- Commit: %s\n", r.Meta.Commit)
	fmt.Fprintf(&b, "- 裝置: %s\n", r.Meta.Device)
	fmt.Fprintf(&b, "- OS: %s\n", r.Meta.OS)
	fmt.Fprintf(&b, "- 程式: %s\n", r.Meta.Programs)
	fmt.Fprintf(&b, "- 時間 (UTC): %s\n", r.Meta.TimeUTC)

	for _, c := range r.Cases {
		fmt.Fprintf(&b, "\n## %s %s\n", c.ID, c.Title)
		fmt.Fprintf(&b, "- 步驟: %s\n", c.Step)
		fmt.Fprintf(&b, "- 預期: %s\n", c.Expected)
		fmt.Fprintf(&b, "- 狀態: %s\n", c.Status)
		fmt.Fprintf(&b, "- 原因: %s\n", c.Reason)
		if len(c.Measures) > 0 {
			var parts []string
			for _, m := range c.Measures {
				parts = append(parts, fmt.Sprintf("%s=%s %s", m.Name, m.Value, m.Unit))
			}
			fmt.Fprintf(&b, "- 量測: %s\n", strings.Join(parts, "; "))
		}
	}
	return b.String()
}

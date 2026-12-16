package report

import (
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	reHeadingCase  = regexp.MustCompile(`^## (M0-[1-5]) (.+)$`)
	reBullet       = regexp.MustCompile(`^- ([^:]+): (.*)$`)
	reCommitLine   = regexp.MustCompile(`^[0-9a-f]{7,40}$`)
	reTerminalLine = []*regexp.Regexp{
		regexp.MustCompile(`^(?:\$|%|>) `),
		regexp.MustCompile(`^(?:RESULT|MEASURE)(?:\s|\t)`),
		regexp.MustCompile(`^panic:`),
		regexp.MustCompile(`^goroutine \d+ \[`),
		regexp.MustCompile(`^Traceback \(most recent call last\)`),
		regexp.MustCompile(`^=== RUN`),
		regexp.MustCompile(`^--- (?:PASS|FAIL|SKIP):`),
		regexp.MustCompile(`^ok\s+\S+\s+[0-9.]+s$`),
		regexp.MustCompile(`^FAIL\s+\S+\s+[0-9.]+s$`),
		regexp.MustCompile(`^npm (?:ERR!|error)`),
		regexp.MustCompile(`exit status \d+`),
	}
	reKnownToken = []*regexp.Regexp{
		reSkToken,
		reJWT,
		reGitHubToken,
		reSlackToken,
		reAWSToken,
		reSensitiveKV,
		regexp.MustCompile(`(?i)\bBearer\s+[A-Za-z0-9._~+/=-]{8,}`),
	}
)

var metadataKeys = []string{"Commit", "裝置", "OS", "程式", "時間 (UTC)"}

var caseFieldKeys = map[string]bool{
	"步驟":    true,
	"預期":    true,
	"狀態":    true,
	"量測":    true,
	"觀察":    true,
	"未執行原因": true,
}

type parsedSection struct {
	id     string
	line   int
	fields map[string]string
	order  []string
}

// Check 檢查報告是否只含固定欄位清單內的內容。回傳空 slice 表示通過。
func Check(content string) []string {
	content = strings.ReplaceAll(content, "\r\n", "\n")
	content = strings.ReplaceAll(content, "\r", "\n")

	var problems []string
	add := func(format string, args ...any) {
		problems = append(problems, fmt.Sprintf(format, args...))
	}

	lines := strings.Split(content, "\n")
	for i, line := range lines {
		for _, r := range line {
			if r == '\t' || (r < 0x20 && r != '\n') || r == 0x7f {
				add("第 %d 行包含控制字元或 tab（可能是終端輸出）", i+1)
				break
			}
		}
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			add("第 %d 行包含程式碼區塊標記", i+1)
		}
	}

	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "# M0 主機驗證報告" {
		add("第一行必須是「# M0 主機驗證報告」")
	}

	meta := make(map[string]string)
	var sections []*parsedSection
	var current *parsedSection
	seenTitle := false

	for i := 0; i < len(lines); i++ {
		lineNo := i + 1
		line := lines[i]
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if i == 0 {
			seenTitle = true
			continue
		}
		if !seenTitle {
			add("第 %d 行出現在報告標題之前", lineNo)
			continue
		}

		if strings.HasPrefix(trimmed, "## ") {
			m := reHeadingCase.FindStringSubmatch(trimmed)
			if m == nil {
				add("第 %d 行的案例標題不在固定清單內：%s", lineNo, excerpt(trimmed))
				current = nil
				continue
			}
			id, title := m[1], m[2]
			expectedTitle := ""
			for _, c := range Cases {
				if c.ID == id {
					expectedTitle = c.Title
					break
				}
			}
			if title != expectedTitle {
				add("第 %d 行的案例標題不符：%s（應為 %s %s）", lineNo, excerpt(trimmed), id, expectedTitle)
			}
			expectedIndex := len(sections)
			if expectedIndex >= len(Cases) || Cases[expectedIndex].ID != id {
				add("第 %d 行的案例 ID 重複或順序不符：%s", lineNo, id)
			}
			for _, s := range sections {
				if s.id == id {
					add("第 %d 行的案例 ID 重複：%s", lineNo, id)
				}
			}
			current = &parsedSection{id: id, line: lineNo, fields: make(map[string]string)}
			sections = append(sections, current)
			continue
		}
		if strings.HasPrefix(trimmed, "#") {
			add("第 %d 行是不允許的標題：%s", lineNo, excerpt(trimmed))
			continue
		}
		if strings.HasPrefix(trimmed, "- ") {
			m := reBullet.FindStringSubmatch(trimmed)
			if m == nil {
				add("第 %d 行的欄位格式不符（應為「- 欄位: 值」）：%s", lineNo, excerpt(trimmed))
				continue
			}
			key := strings.TrimSpace(m[1])
			value := strings.TrimSpace(m[2])
			if value == "" {
				add("第 %d 行的欄位值為空：%s", lineNo, key)
				continue
			}
			if current == nil {
				if !contains(metadataKeys, key) {
					add("第 %d 行的欄位不在固定清單內：%s", lineNo, key)
					continue
				}
				if _, dup := meta[key]; dup {
					add("第 %d 行的欄位重複：%s", lineNo, key)
					continue
				}
				meta[key] = value
				continue
			}
			if !caseFieldKeys[key] {
				add("第 %d 行的欄位不在固定清單內：%s", lineNo, key)
				continue
			}
			if _, dup := current.fields[key]; dup {
				add("第 %d 行的欄位重複：%s", lineNo, key)
				continue
			}
			current.fields[key] = value
			current.order = append(current.order, key)
			continue
		}
		add("第 %d 行不在固定欄位清單內：%s", lineNo, excerpt(trimmed))
	}

	for _, key := range metadataKeys {
		if _, ok := meta[key]; !ok {
			add("缺少必要欄位：%s", key)
		}
	}
	if commit, ok := meta["Commit"]; ok && !reCommitLine.MatchString(commit) {
		add("Commit 欄位格式不合法（需為 7–40 位小寫十六進位）：%s", excerpt(commit))
	}
	if ts, ok := meta["時間 (UTC)"]; ok {
		if !reRFC3339UTC.MatchString(ts) {
			add("時間 (UTC) 欄位格式不合法（需為 RFC3339 UTC）：%s", excerpt(ts))
		} else if _, err := time.Parse(time.RFC3339, ts); err != nil {
			add("時間 (UTC) 欄位無法解析：%s", excerpt(ts))
		}
	}

	for _, c := range Cases {
		found := false
		for _, s := range sections {
			if s.id == c.ID {
				found = true
				break
			}
		}
		if !found {
			add("缺少案例：%s %s", c.ID, c.Title)
		}
	}

	for _, s := range sections {
		for _, key := range []string{"步驟", "預期", "狀態"} {
			if _, ok := s.fields[key]; !ok {
				add("%s（第 %d 行）缺少必要欄位：%s", s.id, s.line, key)
			}
		}
		status := s.fields["狀態"]
		switch status {
		case StatusPass, StatusFail:
			if _, ok := s.fields["觀察"]; !ok {
				add("%s 狀態為 %s 時必須有「觀察」欄位", s.id, status)
			}
			if _, ok := s.fields["未執行原因"]; ok {
				add("%s 狀態為 %s 時不可有「未執行原因」欄位", s.id, status)
			}
		case StatusNotRun:
			if _, ok := s.fields["未執行原因"]; !ok {
				add("%s 狀態為未執行時必須有「未執行原因」欄位", s.id)
			}
			if _, ok := s.fields["觀察"]; ok {
				add("%s 狀態為未執行時不可有「觀察」欄位", s.id)
			}
		case "":
			// 缺少狀態已在上方回報。
		default:
			add("%s 的狀態值不合法：%s（只允許 PASS、FAIL、未執行）", s.id, excerpt(status))
		}
	}

	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		checkForbiddenContent(trimmed, i+1, add)
	}

	return problems
}

func checkForbiddenContent(line string, lineNo int, add func(string, ...any)) {
	if reUserPath.MatchString(line) || reWindowsPath.MatchString(line) || rePrivatePath.MatchString(line) || reTildePath.MatchString(line) {
		add("第 %d 行包含私有路徑：%s", lineNo, excerpt(line))
	}
	if reEmail.MatchString(line) {
		add("第 %d 行包含疑似電子郵件或個資：%s", lineNo, excerpt(line))
	}
	for _, re := range reKnownToken {
		if re.MatchString(line) {
			add("第 %d 行包含疑似 token/key 字串：%s", lineNo, excerpt(line))
			break
		}
	}
	if !strings.HasPrefix(line, "- Commit:") {
		if reHexToken.MatchString(line) {
			add("第 %d 行包含疑似 token/key 字串：%s", lineNo, excerpt(line))
		} else if m := reLongToken.FindString(line); m != "" && looksRandomToken(m) {
			add("第 %d 行包含疑似 token/key 字串：%s", lineNo, excerpt(line))
		}
	}
	if looksLikeTerminalOutput(line) {
		add("第 %d 行看起來像程式碼區塊或終端輸出尾段：%s", lineNo, excerpt(line))
	}
	if strings.HasPrefix(line, "- ") {
		if _, value, ok := strings.Cut(line, ": "); ok && looksLikeTerminalOutput(strings.TrimSpace(value)) {
			add("第 %d 行看起來像程式碼區塊或終端輸出尾段：%s", lineNo, excerpt(line))
		}
	}
}

func looksRandomToken(s string) bool {
	hasLetter, hasDigit := false, false
	for _, r := range s {
		if r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' {
			hasLetter = true
		}
		if r >= '0' && r <= '9' {
			hasDigit = true
		}
	}
	return hasLetter && hasDigit
}

func looksLikeTerminalOutput(line string) bool {
	if strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~") {
		return true
	}
	for _, re := range reTerminalLine {
		if re.MatchString(line) {
			return true
		}
	}
	return false
}

func contains(items []string, target string) bool {
	for _, item := range items {
		if item == target {
			return true
		}
	}
	return false
}

func excerpt(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) > 80 {
		r := []rune(s)
		return string(r[:79]) + "…"
	}
	return s
}

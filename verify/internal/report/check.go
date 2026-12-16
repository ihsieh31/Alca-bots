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
	reMetaCommit   = regexp.MustCompile(`^[0-9a-f]{7,40}$`)
	reMetaDevice   = regexp.MustCompile(`^[A-Za-z0-9._ (),-]{1,64}$`)
	reMetaOS       = regexp.MustCompile(`^[A-Za-z0-9._ ()-]{1,80}$`)
	reMetaProgram  = regexp.MustCompile(`^[A-Za-z0-9._ ()-]{1,160}$`)
	reMetaTime     = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z$`)
	reStateValue   = regexp.MustCompile(`^(PASS|FAIL|未執行)$`)
	reReasonValue  = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
	reMeasureValue = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}=-?[0-9]+(?:\.[0-9]+)? [A-Za-z%]{1,8}(?:; [a-z][a-z0-9_]{0,31}=-?[0-9]+(?:\.[0-9]+)? [A-Za-z%]{1,8})*$`)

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

var fieldOrder = []string{"步驟", "預期", "狀態", "原因", "量測"}

type parsedSection struct {
	id     string
	line   int
	fields map[string]string
	order  []string
}

// Check 以白名單驗證報告：每一行都必須符合允許的行樣式，否則失敗。
// 它會依標題選擇 M0 或 M1 schema，不把舊報告強制套用 M1 案例。
func Check(content string) []string {
	content = strings.ReplaceAll(content, "\r\n", "\n")
	content = strings.ReplaceAll(content, "\r", "\n")

	var problems []string
	add := func(format string, args ...any) {
		problems = append(problems, fmt.Sprintf(format, args...))
	}

	lines := strings.Split(content, "\n")
	if len(lines) == 0 || lines[0] == M1Title {
		return checkM1Problems(content)
	}
	if lines[0] != "# M0 主機驗證報告" {
		add("第一行必須是「# M0 主機驗證報告」或「%s」", M1Title)
		return problems
	}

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
		if line != trimmed {
			add("第 %d 行不符合允許的行樣式（不可有前後空白）：%s", i+1, excerpt(line))
		}
	}

	meta := make(map[string]string)
	var metaOrder []string
	var sections []*parsedSection
	var current *parsedSection
	lastFieldIdx := -1

	for i := 1; i < len(lines); i++ {
		lineNo := i + 1
		line := lines[i]
		if line == "" {
			continue
		}

		if strings.HasPrefix(line, "## ") {
			m := reHeadingCase.FindStringSubmatch(line)
			if m == nil {
				add("第 %d 行的案例標題不在固定清單內：%s", lineNo, excerpt(line))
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
				add("第 %d 行的案例標題不符：%s（應為 %s %s）", lineNo, excerpt(line), id, expectedTitle)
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
			lastFieldIdx = -1
			continue
		}

		if strings.HasPrefix(line, "#") {
			add("第 %d 行是不允許的標題：%s", lineNo, excerpt(line))
			continue
		}

		if !strings.HasPrefix(line, "- ") {
			add("第 %d 行不符合允許的行樣式：%s", lineNo, excerpt(line))
			continue
		}

		body := strings.TrimPrefix(line, "- ")
		key, value, ok := strings.Cut(body, ": ")
		if !ok || key == "" || value == "" {
			add("第 %d 行不符合允許的行樣式（應為「- 欄位: 值」）：%s", lineNo, excerpt(line))
			continue
		}

		if current == nil {
			idx := indexOf(metadataKeys, key)
			if idx < 0 {
				add("第 %d 行的欄位不在固定清單內：%s", lineNo, key)
				continue
			}
			if _, dup := meta[key]; dup {
				add("第 %d 行的欄位重複：%s", lineNo, key)
				continue
			}
			if len(metaOrder) == 0 {
				if idx != 0 {
					add("第 %d 行的欄位順序不符：%s", lineNo, key)
				}
			} else {
				prev := indexOf(metadataKeys, metaOrder[len(metaOrder)-1])
				if idx != prev+1 {
					add("第 %d 行的欄位順序不符：%s", lineNo, key)
				}
			}
			switch key {
			case "Commit":
				if !reMetaCommit.MatchString(value) {
					add("Commit 欄位格式不合法（需為 7–40 位小寫十六進位）：%s", excerpt(value))
				}
			case "裝置":
				if !reMetaDevice.MatchString(value) {
					add("裝置 欄位格式不合法（只允許 [A-Za-z0-9._ (),-]）：%s", excerpt(value))
				}
			case "OS":
				if !reMetaOS.MatchString(value) {
					add("OS 欄位格式不合法（只允許 [A-Za-z0-9._ ()-]）：%s", excerpt(value))
				}
			case "程式":
				if !reMetaProgram.MatchString(value) {
					add("程式 欄位格式不合法（只允許 [A-Za-z0-9._ ()-]）：%s", excerpt(value))
				}
			case "時間 (UTC)":
				if !reMetaTime.MatchString(value) {
					add("時間 (UTC) 欄位格式不合法（需為 RFC3339 UTC）：%s", excerpt(value))
				} else if _, err := time.Parse(time.RFC3339, value); err != nil {
					add("時間 (UTC) 欄位無法解析：%s", excerpt(value))
				}
			}
			meta[key] = value
			metaOrder = append(metaOrder, key)
			continue
		}

		idx := indexOf(fieldOrder, key)
		if idx < 0 {
			add("第 %d 行的欄位不在固定清單內：%s", lineNo, key)
			continue
		}
		if _, dup := current.fields[key]; dup {
			add("第 %d 行的欄位重複：%s", lineNo, key)
			continue
		}
		if idx < lastFieldIdx {
			add("第 %d 行的欄位順序不符：%s", lineNo, key)
		}
		lastFieldIdx = idx

		switch key {
		case "步驟":
			if value != expectedCaseText(current.id, true) {
				add("%s 的步驟不符固定文字：%s", current.id, excerpt(value))
			}
		case "預期":
			if value != expectedCaseText(current.id, false) {
				add("%s 的預期不符固定文字：%s", current.id, excerpt(value))
			}
		case "狀態":
			if !reStateValue.MatchString(value) {
				add("%s 的狀態值不合法：%s（只允許 PASS、FAIL、未執行）", current.id, excerpt(value))
			}
		case "原因":
			if !reReasonValue.MatchString(value) || !AllReasons[value] {
				add("%s 的原因代碼不合法：%s", current.id, excerpt(value))
			}
		case "量測":
			if !reMeasureValue.MatchString(value) {
				add("%s 的量測格式不合法（只允許數值與固定單位）：%s", current.id, excerpt(value))
			}
		}
		current.fields[key] = value
		current.order = append(current.order, key)
	}

	for _, key := range metadataKeys {
		if _, ok := meta[key]; !ok {
			add("缺少必要欄位：%s", key)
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
		for _, key := range []string{"步驟", "預期", "狀態", "原因"} {
			if _, ok := s.fields[key]; !ok {
				add("%s（第 %d 行）缺少必要欄位：%s", s.id, s.line, key)
			}
		}
		status := s.fields["狀態"]
		reason := s.fields["原因"]
		if status == "" || reason == "" {
			continue
		}
		switch status {
		case StatusPass:
			if reason != ReasonPassed {
				add("%s 狀態為 PASS 時原因必須為 passed", s.id)
			}
		case StatusFail:
			if !failReasons[reason] {
				add("%s 狀態為 FAIL 時原因代碼不適用：%s", s.id, excerpt(reason))
			}
		case StatusNotRun:
			if !notRunReasons[reason] {
				add("%s 狀態為未執行時原因代碼不適用：%s", s.id, excerpt(reason))
			}
			if reason == ReasonPendingCheck && s.id != "M0-5" {
				add("%s 不可使用 pending_check 原因代碼", s.id)
			}
		}
	}

	for i, line := range lines {
		if line == "" {
			continue
		}
		checkForbiddenContent(line, i+1, add)
	}

	return problems
}

func expectedCaseText(id string, step bool) string {
	for _, c := range Cases {
		if c.ID == id {
			if step {
				return c.Step
			}
			return c.Expected
		}
	}
	return ""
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
	if !strings.HasPrefix(line, "- Commit:") && !strings.HasPrefix(line, "- 程式:") {
		if reHexToken.MatchString(line) {
			add("第 %d 行包含疑似 token/key 字串：%s", lineNo, excerpt(line))
		} else if m := reLongToken.FindString(line); m != "" && looksRandomToken(m) {
			add("第 %d 行包含疑似 token/key 字串：%s", lineNo, excerpt(line))
		}
	}
	if looksLikeTerminalOutput(line) {
		add("第 %d 行看起來像程式碼區塊或終端輸出尾段：%s", lineNo, excerpt(line))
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

func indexOf(items []string, target string) int {
	for i, item := range items {
		if item == target {
			return i
		}
	}
	return -1
}

func excerpt(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) > 80 {
		r := []rune(s)
		return string(r[:79]) + "…"
	}
	return s
}

package report

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

const (
	M1Title         = "# M1 主機驗證報告"
	ReasonNeedsHost = "needs-host"
	ReasonTimeout   = "timeout"
	ReasonConflict  = "conflict"
)

var (
	m1CaseIDs = []string{
		"R1", "R2", "R3", "R4", "R5", "R6", "R7", "R8",
		"P1", "P2", "P3",
		"H1", "H2", "H3",
		"U1", "U2", "U3", "U4", "U5",
	}

	m1ObservationKeys = []string{
		"exclude", "snapshot", "version", "stale_worker", "interrupted",
		"same_message", "conflict", "cursor", "final_reused", "winner",
		"reconnected", "revoked", "queue", "policy", "single_terminal",
		"delivery", "receipts", "isolated", "owner", "provisioned",
		"idle", "disabled", "mobile", "compared", "handoff", "reused",
	}

	m1CountKeys = []string{
		"runs", "messages", "members", "tasks_total", "tasks_mobile",
		"computer_returns_before", "computer_returns_after",
	}

	m1MeasureSpecs = []struct {
		key  string
		unit string
	}{
		{"ack_ms", "ms"},
		{"cold_ms", "ms"},
		{"hot_ms", "ms"},
		{"reconnect_ms", "ms"},
		{"restart_ms", "ms"},
		{"idle_rss_mb", "MB"},
		{"idle_cpu_pct", "%"},
		{"worker_idle_s", "s"},
		{"fixed_tokens", "tokens"},
		{"manual_minutes_before", "min"},
		{"manual_minutes_after", "min"},
		{"tasks_total", "count"},
		{"tasks_mobile", "count"},
		{"computer_returns_before", "count"},
		{"computer_returns_after", "count"},
	}

	reM1CaseHeading = regexp.MustCompile(`^## (R[1-8]|P[1-3]|H[1-3]|U[1-5]) (.+)$`)
	reM1ReasonValue = regexp.MustCompile(`^[a-z][a-z0-9_]{0,15}(?:-[a-z][a-z0-9_]{0,15})?$`)
	reM1Observation = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}:[a-z][a-z0-9_]{0,31}(; [a-z][a-z0-9_]{0,31}:[a-z][a-z0-9_]{0,31})*$`)
	reM1Count       = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}=[0-9]+(; [a-z][a-z0-9_]{0,31}=[0-9]+)*$`)
)

// M1Cases 是 M1 報告的固定案例清單與順序。
// R/P/H 對應 TESTING 的必測案例，U 對應 GOALS 的每位成員使用判準；成員只記匿名代號。
var M1Cases = []Case{
	{ID: "R1", Title: "連發兩則", Step: "同一房間緊接著送 A、B，確認兩個 run 都排隊。", Expected: "A 的輸入快照不含 B；B 的含 B。兩個 run 各自的 trigger_seq 與可讀範圍正確。"},
	{ID: "R2", Title: "排隊時換 diff", Step: "A 排隊中，把房間登記的工作區換成新版本，再送 B。", Expected: "A 讀送出時的版本；B 讀新版本。"},
	{ID: "R3", Title: "重啟再續跑", Step: "run 執行中強制結束 coordinator 與 worker，重開後按「續跑」。", Expected: "舊程序確認已停才標 interrupted；續跑用原輸入快照開新 attempt_id，兩次嘗試的指令檔在各自的 attempt 目錄，共用工作區沒有被改。"},
	{ID: "R4", Title: "重送與重啟", Step: "訊息提交後、通知前重啟；網路逾時後重送同一則。", Expected: "只有一筆訊息、每個目標 bot 一個 run；同 client_id 換內容回衝突；游標不跳過訊息。"},
	{ID: "R5", Title: "最終回覆後重啟", Step: "最終訊息提交後、run 標完成前重啟。", Expected: "補標完成，顯示同一最終訊息，引擎不再啟動。"},
	{ID: "R6", Title: "取消撞上完成", Step: "取消與最終回覆同時發生。", Expected: "按先成立者收尾；沒有最終訊息時明示中斷。"},
	{ID: "R7", Title: "手機重連與撤銷", Step: "手機關頁、切網路、串流斷線；撤銷裝置後帶舊 cookie 重連。", Expected: "重連後讀到持久狀態，片段缺失不影響最終回覆；撤銷後 API 與串流都 401。"},
	{ID: "R8", Title: "併發上限", Step: "兩位成員各自同時送 3 則；再給其中一人個人覆寫。", Expected: "依 governance 的每人上限與 alca.toml 的全域上限排隊，成員之間輪流；個人覆寫只影響那位成員，改政策不用重啟。"},
	{ID: "P1", Title: "交付重送與重啟", Step: "核准後、通知前重啟；核准提交後、交付公開前重啟；重送核准；撤回與核准相撞。", Expected: "同一請求只有一個終態、一個交付 ID、一組收據；還沒公開的交付在重啟後補做，沒核准的暫存區被清掉；收件匣重連後按持久狀態補回；收據都匯入 audit 且 Verify 通過。"},
	{ID: "P2", Title: "成員隔離", Step: "A 或 B 的 worker 嘗試讀對方的合成檔與登入資料；其他帳號查交付、房間或 run。", Expected: "OS 層與應用層各自擋住，應用層回「不存在」；引擎程序的擁有者是該成員帳號；只有原請求者能下載，改來源檔不影響已核准副本。"},
	{ID: "P3", Title: "worker 身分", Step: "停掉 B 的 worker，或讓 socket 對端 uid 不符。", Expected: "coordinator 不派 B 的工作，回 worker_unavailable，不會改用別的帳號啟動。"},
	{ID: "H1", Title: "帳號佈建", Step: "擁有者在 Web 新增成員；在 helper 建完帳號、identity 標 active 之前重啟；同一請求重送；送不合法的名稱。", Expected: "只有一個 alca-<name>（隱藏、不可登入、家目錄 0700、_alca 有 ACL）、一筆使用者，uid 與 users 一致；重啟後補完佈建；不合法名稱被 helper 拒絕；稽核有新增成員的紀錄。"},
	{ID: "H2", Title: "worker 用到才開", Step: "主機閒置；接著兩位成員同時送工作；再閒置。", Expected: "閒置時沒有成員 worker 程序；送工作後 helper 以各自的 uid 啟動 worker；閒置 120 秒後 worker 退出；整個過程 _alca 沒有以別的身分開過程序。"},
	{ID: "H3", Title: "停用成員", Step: "停用一位執行中的成員。", Expected: "該成員的裝置 session 與串流都 401；執行中的 run 被取消、收尾後 worker 停止；新工作回 user_disabled；OS 帳號鎖定、資料保留；稽核有紀錄。"},
	{ID: "U1", Title: "原本做法", Step: "每位匿名參與成員開工前各自選 5 件原本就會做的實際工作，記下現在怎麼做。", Expected: "至少兩位匿名參與成員各有 5 件由本人挑選的工作，並記錄原本回到電腦的次數與人工時間。"},
	{ID: "U2", Title: "手機完成", Step: "每位匿名參與成員用 M1 做同樣的 5 件工作。", Expected: "每位成員至少 4 件能從手機完成，不用回電腦終端補操作。"},
	{ID: "U3", Title: "改善比較", Step: "比較每位匿名參與成員使用 M1 前後回到電腦的次數與人工時間。", Expected: "每位成員回到電腦的次數與人工時間都比原本少。"},
	{ID: "U4", Title: "真實交接", Step: "至少一組匿名成員用「人請、人批、人下載」完成一次真實取檔。", Expected: "完成一次真實取檔，不靠管理者介入。"},
	{ID: "U5", Title: "第二週仍使用", Step: "試完後一週，觀察每位匿名參與成員是否自己主動派工。", Expected: "每位參與成員在沒有人提醒的情況下，自己仍有拿它派工。"},
}

var (
	m1AllReasons = func() map[string]bool {
		out := make(map[string]bool, len(AllReasons)+3)
		for key, value := range AllReasons {
			out[key] = value
		}
		out[ReasonNeedsHost] = true
		out[ReasonTimeout] = true
		out[ReasonConflict] = true
		return out
	}()
	m1FailReasons   = withReasons(failReasons, ReasonNeedsHost, ReasonTimeout, ReasonConflict)
	m1NotRunReasons = withReasons(notRunReasons, ReasonNeedsHost)
)

func withReasons(base map[string]bool, extra ...string) map[string]bool {
	out := make(map[string]bool, len(base)+len(extra))
	for key, value := range base {
		out[key] = value
	}
	for _, key := range extra {
		out[key] = true
	}
	return out
}

func m1Case(id string) (Case, bool) {
	for _, item := range M1Cases {
		if item.ID == id {
			return item, true
		}
	}
	return Case{}, false
}

func m1MeasureUnit(key string) (string, bool) {
	for _, spec := range m1MeasureSpecs {
		if spec.key == key {
			return spec.unit, true
		}
	}
	return "", false
}

// M1Report 是 M1 固定欄位的清除後摘要；與 M0 的 Report 分開，避免改變既有呼叫端。
type M1Report struct {
	Meta  Meta
	Cases []M1CaseResult
}

// M1CaseResult 是 M1 單一案例；觀察／計次／量測只含固定欄位。
type M1CaseResult struct {
	ID          string
	Title       string
	Step        string
	Expected    string
	Status      string
	Reason      string
	Observation []M1Pair
	Counts      []M1Count
	Measures    []Measure
}

// M1Pair 是 M1 觀察代碼的固定鍵值對，不接受自由文字。
type M1Pair struct {
	Key   string
	Value string
}

// M1Count 是 M1 報告的固定整數計次。
type M1Count struct {
	Key   string
	Value int64
}

// RenderM1 輸出 M1 固定欄位報告；不包含自由文字或終端輸出尾段。
func RenderM1(r M1Report) string {
	var b strings.Builder
	b.WriteString(M1Title + "\n\n")
	fmt.Fprintf(&b, "- Commit: %s\n", r.Meta.Commit)
	fmt.Fprintf(&b, "- 裝置: %s\n", r.Meta.Device)
	fmt.Fprintf(&b, "- OS: %s\n", r.Meta.OS)
	fmt.Fprintf(&b, "- 程式: %s\n", r.Meta.Programs)
	fmt.Fprintf(&b, "- 時間 (UTC): %s\n", r.Meta.TimeUTC)

	for _, c := range r.Cases {
		if _, ok := m1Case(c.ID); !ok {
			continue
		}
		fmt.Fprintf(&b, "\n## %s %s\n", c.ID, c.Title)
		fmt.Fprintf(&b, "- 步驟: %s\n", c.Step)
		fmt.Fprintf(&b, "- 預期: %s\n", c.Expected)
		fmt.Fprintf(&b, "- 狀態: %s\n", c.Status)
		fmt.Fprintf(&b, "- 原因: %s\n", c.Reason)
		if len(c.Observation) > 0 {
			var parts []string
			for _, item := range c.Observation {
				parts = append(parts, fmt.Sprintf("%s:%s", item.Key, item.Value))
			}
			fmt.Fprintf(&b, "- 觀察: %s\n", strings.Join(parts, "; "))
		}
		if len(c.Counts) > 0 {
			var parts []string
			for _, item := range c.Counts {
				parts = append(parts, fmt.Sprintf("%s=%d", item.Key, item.Value))
			}
			fmt.Fprintf(&b, "- 計次: %s\n", strings.Join(parts, "; "))
		}
		if len(c.Measures) > 0 {
			var parts []string
			for _, item := range c.Measures {
				parts = append(parts, fmt.Sprintf("%s=%s %s", item.Name, item.Value, item.Unit))
			}
			fmt.Fprintf(&b, "- 量測: %s\n", strings.Join(parts, "; "))
		}
	}
	return b.String()
}

// BuildM1 把 RESULT/MEASURE 行整理成 M1 報告；INFO 只會映射成未執行，不會映射成 PASS。
func BuildM1(meta Meta, entries []LogEntry) M1Report {
	out := M1Report{Meta: normalizeMeta(meta)}
	byID := make(map[string][]LogEntry)
	for _, entry := range entries {
		byID[NormalizeID(entry.ID)] = append(byID[NormalizeID(entry.ID)], entry)
	}

	for _, definition := range M1Cases {
		result := M1CaseResult{ID: definition.ID, Title: definition.Title, Step: definition.Step, Expected: definition.Expected}
		var passDetails, failDetails, notRunDetails []string
		hasPass, hasFail := false, false
		for _, entry := range byID[definition.ID] {
			switch entry.Kind {
			case "MEASURE":
				unit, ok := m1MeasureUnit(entry.Name)
				if ok && reAllowedMeasureValue.MatchString(entry.Value) {
					result.Measures = append(result.Measures, Measure{Name: entry.Name, Value: entry.Value, Unit: unit})
				}
			case "RESULT":
				switch entry.Status {
				case StatusPass:
					hasPass = true
					passDetails = append(passDetails, entry.Detail)
				case StatusFail:
					hasFail = true
					failDetails = append(failDetails, entry.Detail)
				default:
					notRunDetails = append(notRunDetails, entry.Detail)
				}
			}
		}
		switch {
		case hasFail:
			result.Status = StatusFail
			result.Reason = m1MapReason(failDetails, true)
		case hasPass:
			result.Status = StatusPass
			result.Reason = ReasonPassed
		default:
			result.Status = StatusNotRun
			result.Reason = m1MapReason(notRunDetails, false)
		}
		out.Cases = append(out.Cases, result)
	}
	return out
}

func m1MapReason(details []string, failed bool) string {
	for _, detail := range details {
		code := classifyReason(detail)
		switch code {
		case "":
			continue
		}
		if strings.Contains(strings.ToLower(detail), "needs-host") {
			return ReasonNeedsHost
		}
		switch code {
		case ReasonTimeout, ReasonConflict:
			return code
		}
		if failed && m1FailReasons[code] {
			return code
		}
		if !failed && m1NotRunReasons[code] {
			return code
		}
	}
	if failed {
		return ReasonCheckFailed
	}
	return ReasonNotRun
}

func normalizeMeta(meta Meta) Meta {
	return Meta{
		Commit:   normalizeCommit(meta.Commit),
		Device:   sanitizeCharset(meta.Device, reAllowedDevice, 64, "unknown"),
		OS:       sanitizeCharset(meta.OS, reAllowedOS, 80, "unknown"),
		Programs: sanitizeCharset(meta.Programs, reAllowedProgram, 160, "unknown"),
		TimeUTC:  normalizeTime(meta.TimeUTC),
	}
}

type m1ParsedSection struct {
	id     string
	line   int
	fields map[string]string
}

// CheckM1 驗證 M1 報告；nil 表示通過。文法檢查與案例是否全 PASS 分開。
func CheckM1(text string) error {
	problems := checkM1Problems(text)
	if len(problems) == 0 {
		return nil
	}
	return errors.New(strings.Join(problems, "; "))
}

func checkM1Problems(text string) []string {
	lines := strings.Split(strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n"), "\n")
	var problems []string
	add := func(format string, args ...any) {
		problems = append(problems, fmt.Sprintf(format, args...))
	}
	if len(lines) == 0 || lines[0] != M1Title {
		add("第一行必須是「%s」", M1Title)
	}

	checkLines(lines, add)

	meta := make(map[string]string)
	var metaOrder []string
	var sections []*m1ParsedSection
	var current *m1ParsedSection
	lastFieldIdx := -1
	for i := 1; i < len(lines); i++ {
		lineNo := i + 1
		line := lines[i]
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "## ") {
			match := reM1CaseHeading.FindStringSubmatch(line)
			if match == nil {
				add("第 %d 行的案例標題不在固定清單內：%s", lineNo, excerpt(line))
				current = nil
				continue
			}
			id, title := match[1], match[2]
			definition, ok := m1Case(id)
			if !ok {
				add("第 %d 行的案例標題不在固定清單內：%s", lineNo, excerpt(line))
				current = nil
				continue
			}
			if title != definition.Title {
				add("第 %d 行的案例標題不符：%s（應為 %s %s）", lineNo, excerpt(line), id, definition.Title)
			}
			expectedIndex := len(sections)
			if expectedIndex >= len(M1Cases) || M1Cases[expectedIndex].ID != id {
				add("第 %d 行的案例 ID 重複或順序不符：%s", lineNo, id)
			}
			for _, section := range sections {
				if section.id == id {
					add("第 %d 行的案例 ID 重複：%s", lineNo, id)
				}
			}
			current = &m1ParsedSection{id: id, line: lineNo, fields: make(map[string]string)}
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
		key, value, ok := strings.Cut(strings.TrimPrefix(line, "- "), ": ")
		if !ok || key == "" || value == "" {
			add("第 %d 行不符合允許的行樣式（應為「- 欄位: 值」）：%s", lineNo, excerpt(line))
			continue
		}
		if current == nil {
			fields := []string{"Commit", "裝置", "OS", "程式", "時間 (UTC)"}
			idx := indexOf(fields, key)
			if idx < 0 {
				add("第 %d 行的欄位不在固定清單內：%s", lineNo, key)
				continue
			}
			if _, duplicate := meta[key]; duplicate {
				add("第 %d 行的欄位重複：%s", lineNo, key)
				continue
			}
			if len(metaOrder) == 0 && idx != 0 || len(metaOrder) > 0 && idx != indexOf(fields, metaOrder[len(metaOrder)-1])+1 {
				add("第 %d 行的欄位順序不符：%s", lineNo, key)
			}
			switch key {
			case "Commit":
				if !reMetaCommit.MatchString(value) {
					add("Commit 欄位格式不合法（需為 7–40 位小寫十六進位）：%s", excerpt(value))
				}
			case "裝置":
				if !reMetaDevice.MatchString(value) {
					add("裝置 欄位格式不合法：%s", excerpt(value))
				}
			case "OS":
				if !reMetaOS.MatchString(value) {
					add("OS 欄位格式不合法：%s", excerpt(value))
				}
			case "程式":
				if !reMetaProgram.MatchString(value) {
					add("程式 欄位格式不合法：%s", excerpt(value))
				}
			case "時間 (UTC)":
				if !reMetaTime.MatchString(value) {
					add("時間 (UTC) 欄位格式不合法：%s", excerpt(value))
				} else if _, err := parseUTCTime(value); err != nil {
					add("時間 (UTC) 欄位無法解析：%s", excerpt(value))
				}
			}
			meta[key] = value
			metaOrder = append(metaOrder, key)
			continue
		}

		fields := []string{"步驟", "預期", "狀態", "原因", "觀察", "計次", "量測"}
		idx := indexOf(fields, key)
		if idx < 0 {
			add("第 %d 行的欄位不在固定清單內：%s", lineNo, key)
			continue
		}
		if _, duplicate := current.fields[key]; duplicate {
			add("第 %d 行的欄位重複：%s", lineNo, key)
			continue
		}
		if idx < lastFieldIdx {
			add("第 %d 行的欄位順序不符：%s", lineNo, key)
		}
		lastFieldIdx = idx
		current.fields[key] = value
		switch key {
		case "步驟", "預期":
			definition, _ := m1Case(current.id)
			want := definition.Step
			if key == "預期" {
				want = definition.Expected
			}
			if value != want {
				add("%s 的%s不符固定文字", current.id, key)
			}
		case "狀態":
			if !reStateValue.MatchString(value) {
				add("%s 的狀態值不合法：%s（只允許 PASS、FAIL、未執行）", current.id, excerpt(value))
			}
		case "原因":
			if !reM1ReasonValue.MatchString(value) || !m1AllReasons[value] {
				add("%s 的原因代碼不合法：%s", current.id, excerpt(value))
			}
		case "觀察":
			if !reM1Observation.MatchString(value) {
				add("%s 的觀察格式不合法（只允許固定鍵值對）：%s", current.id, excerpt(value))
				continue
			}
			for _, pair := range strings.Split(value, "; ") {
				key, item, _ := strings.Cut(pair, ":")
				if !containsString(m1ObservationKeys, key) || !containsString(m1ObservationKeys, item) {
					add("%s 的觀察含未知固定值：%s", current.id, excerpt(value))
				}
			}
		case "計次":
			if !reM1Count.MatchString(value) {
				add("%s 的計次格式不合法（只允許固定整數）：%s", current.id, excerpt(value))
				continue
			}
			for _, pair := range strings.Split(value, "; ") {
				key, _, _ := strings.Cut(pair, "=")
				if !containsString(m1CountKeys, key) {
					add("%s 的計次含未知固定鍵：%s", current.id, excerpt(value))
				}
			}
		case "量測":
			if !reMeasureValue.MatchString(value) {
				add("%s 的量測格式不合法（只允許固定欄位與數值）：%s", current.id, excerpt(value))
				continue
			}
			for _, pair := range strings.Split(value, "; ") {
				key, rest, _ := strings.Cut(pair, "=")
				_, unit, _ := strings.Cut(rest, " ")
				if want, ok := m1MeasureUnit(key); !ok || unit != want {
					add("%s 的量測含未知欄位或單位：%s", current.id, excerpt(value))
				}
			}
		}
	}

	for _, key := range []string{"Commit", "裝置", "OS", "程式", "時間 (UTC)"} {
		if _, ok := meta[key]; !ok {
			add("缺少必要欄位：%s", key)
		}
	}
	for _, definition := range M1Cases {
		found := false
		for _, section := range sections {
			if section.id == definition.ID {
				found = true
				break
			}
		}
		if !found {
			add("缺少案例：%s %s", definition.ID, definition.Title)
		}
	}
	for _, section := range sections {
		for _, key := range []string{"步驟", "預期", "狀態", "原因"} {
			if _, ok := section.fields[key]; !ok {
				add("%s（第 %d 行）缺少必要欄位：%s", section.id, section.line, key)
			}
		}
		status, reason := section.fields["狀態"], section.fields["原因"]
		if status == "" || reason == "" {
			continue
		}
		switch status {
		case StatusPass:
			if reason != ReasonPassed {
				add("%s 狀態為 PASS 時原因必須為 passed", section.id)
			}
		case StatusFail:
			if !m1FailReasons[reason] {
				add("%s 狀態為 FAIL 時原因代碼不適用：%s", section.id, excerpt(reason))
			}
		case StatusNotRun:
			if !m1NotRunReasons[reason] {
				add("%s 狀態為未執行時原因代碼不適用：%s", section.id, excerpt(reason))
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

func checkLines(lines []string, add func(string, ...any)) {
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
}

func containsString(items []string, target string) bool {
	return indexOf(items, target) >= 0
}

func parseUTCTime(value string) (time.Time, error) {
	return time.Parse(time.RFC3339, value)
}
